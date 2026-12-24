use super::{Replica, ReplicaError, Transport};
use crate::{
    service::{ApiError, Operation},
    CancellationToken, Error,
};
use rusqlite::{params, OptionalExtension};
use serde::Deserialize;
use serde_json::{json, Value};
use std::{
    collections::{BTreeMap, BTreeSet},
    sync::Arc,
    time::{SystemTime, UNIX_EPOCH},
};

const FRESH: i64 = 300;
const OFFLINE: i64 = 86_400;
pub(super) const SCHEMA: &str = "
    CREATE TABLE IF NOT EXISTS _pebble_profiles (
        id TEXT PRIMARY KEY, data TEXT NOT NULL, checked INTEGER NOT NULL
    ) WITHOUT ROWID;
    CREATE TABLE IF NOT EXISTS _pebble_avatars (
        id TEXT PRIMARY KEY, version TEXT NOT NULL, data BLOB NOT NULL, checked INTEGER NOT NULL
    ) WITHOUT ROWID;";

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum ProfilePolicy {
    LocalOnly,
    RemoteOnly,
    RemoteAndStore,
    CacheFirst,
}

#[derive(Deserialize)]
struct Lookup {
    users: Vec<Entry>,
}

#[derive(Deserialize)]
struct Entry {
    id: String,
    status: String,
    profile: Option<Value>,
}

type Profiles = BTreeMap<String, Value>;

pub struct ProfileObservation {
    replica: Arc<Replica>,
    transport: Transport,
    ids: Vec<String>,
    state: tokio::sync::Mutex<ProfileObservationState>,
    stop: CancellationToken,
}

struct ProfileObservationState {
    changes: tokio::sync::watch::Receiver<()>,
    last: Option<Profiles>,
}

impl ProfileObservation {
    pub async fn next(&self) -> Result<Option<Profiles>, ReplicaError> {
        tokio::select! {
            biased;
            _ = self.stop.cancelled() => Ok(None),
            _ = self.replica.account.cancelled() => Ok(None),
            result = self.next_snapshot() => result,
        }
    }

    async fn next_snapshot(&self) -> Result<Option<Profiles>, ReplicaError> {
        let mut state = self.state.lock().await;
        loop {
            if state.changes.changed().await.is_err() {
                return Ok(None);
            }
            let next = self
                .replica
                .profiles(&self.transport, self.ids.clone(), ProfilePolicy::LocalOnly)
                .await?;
            if state.last.as_ref() != Some(&next) {
                state.last = Some(next.clone());
                return Ok(Some(next));
            }
        }
    }

    pub fn cancel(&self) {
        self.stop.cancel();
    }
}

impl Replica {
    pub fn watch_profiles(
        self: &Arc<Self>,
        transport: Transport,
        ids: Vec<String>,
    ) -> Result<ProfileObservation, ReplicaError> {
        self.ensure_transport(&transport)?;
        let ids = checked_ids(ids)?.into_iter().collect();
        let mut changes = self.profile_changes.subscribe();
        changes.mark_changed();
        Ok(ProfileObservation {
            replica: self.clone(),
            transport,
            ids,
            state: tokio::sync::Mutex::new(ProfileObservationState {
                changes,
                last: None,
            }),
            stop: CancellationToken::new(),
        })
    }

    pub async fn profiles(
        &self,
        transport: &Transport,
        ids: Vec<String>,
        policy: ProfilePolicy,
    ) -> Result<BTreeMap<String, Value>, ReplicaError> {
        self.ensure_transport(transport)?;
        let ids = checked_ids(ids)?;
        let _request = if matches!(policy, ProfilePolicy::LocalOnly) {
            None
        } else {
            Some(self.profile_requests.lock().await)
        };
        self.ensure_account()?;
        let store = !matches!(policy, ProfilePolicy::RemoteOnly);
        let now = timestamp();
        let cached = if store {
            let requested = ids.clone();
            self.db
                .sync_read(move |db| {
                    let mut query =
                        db.prepare_cached("SELECT data,checked FROM _pebble_profiles WHERE id=?")?;
                    let mut values = BTreeMap::new();
                    for id in requested {
                        let row = query
                            .query_row([&id], |row| {
                                Ok((row.get::<_, String>(0)?, row.get::<_, i64>(1)?))
                            })
                            .optional()?;
                        if let Some((data, checked)) = row {
                            let profile: Value = serde_json::from_str(&data).map_err(json_error)?;
                            values.insert(id, (profile, checked));
                        }
                    }
                    Ok(values)
                })
                .await?
        } else {
            BTreeMap::new()
        };
        let available = |age| -> BTreeMap<String, Value> {
            cached
                .iter()
                .filter(|(_, (_, checked))| now - checked < age)
                .map(|(id, (profile, _))| (id.clone(), profile.clone()))
                .collect()
        };
        if matches!(policy, ProfilePolicy::LocalOnly) {
            self.ensure_account()?;
            return Ok(available(OFFLINE));
        }
        let mut result = if matches!(policy, ProfilePolicy::CacheFirst) {
            available(FRESH)
        } else {
            BTreeMap::new()
        };
        let mut missing: BTreeSet<_> = ids
            .into_iter()
            .filter(|id| !result.contains_key(id))
            .collect();
        if missing.is_empty() {
            self.ensure_account()?;
            return Ok(result);
        }
        let users = missing
            .iter()
            .map(|id| {
                if let Some((value, _)) = cached.get(id) {
                    json!({"id": id, "version": value["version"]})
                } else {
                    json!({"id": id})
                }
            })
            .collect::<Vec<_>>();
        let input = serde_json::to_vec(&json!({"users": users})).map_err(json_error)?;
        let raw = match transport.client.call(Operation::Users, &input).await {
            Ok(raw) => raw,
            Err(error) => {
                self.ensure_account()?;
                let usable = available(OFFLINE);
                let transient = matches!(
                    error,
                    ApiError::Network
                        | ApiError::Timeout
                        | ApiError::Http {
                            status: 408 | 429 | 500..=599,
                            ..
                        }
                );
                if matches!(policy, ProfilePolicy::CacheFirst) && transient && !usable.is_empty() {
                    return Ok(usable);
                }
                return Err(error.into());
            }
        };
        let reply: Lookup = serde_json::from_slice(&raw).map_err(|_| ApiError::Protocol)?;
        let mut updates = BTreeMap::new();
        let mut removed = Vec::new();
        for entry in reply.users {
            if !missing.remove(&entry.id) {
                return Err(ApiError::Protocol.into());
            }
            match entry.status.as_str() {
                "updated" => {
                    let profile = entry
                        .profile
                        .filter(|value| value["id"].as_str() == Some(&entry.id))
                        .ok_or(ApiError::Protocol)?;
                    updates.insert(entry.id, profile);
                }
                "unchanged" => {
                    let (profile, _) = cached.get(&entry.id).ok_or(ApiError::Protocol)?;
                    updates.insert(entry.id, profile.clone());
                }
                "unavailable" => removed.push(entry.id),
                _ => return Err(ApiError::Protocol.into()),
            }
        }
        if !missing.is_empty() {
            return Err(ApiError::Protocol.into());
        }
        result.extend(updates.clone());
        let changed = !removed.is_empty() || (store && !updates.is_empty());
        let account = self.account.clone();
        self.db
            .sync_transaction(move |tx| {
                if account.is_cancelled() {
                    return Err(Error::AccountMismatch);
                }
                for id in removed {
                    tx.execute("DELETE FROM _pebble_profiles WHERE id=?", [&id])?;
                    tx.execute("DELETE FROM _pebble_avatars WHERE id=?", [&id])?;
                }
                if store {
                    let mut save = tx.prepare_cached(
                        "INSERT INTO _pebble_profiles VALUES (?,?,?)
                    ON CONFLICT(id) DO UPDATE SET data=excluded.data,checked=excluded.checked",
                    )?;
                    for (id, profile) in updates {
                        save.execute(params![id, profile.to_string(), now])?;
                    }
                }
                Ok(())
            })
            .await?;
        if changed {
            self.profile_changes.send_replace(());
        }
        self.ensure_account()?;
        Ok(result)
    }

    pub async fn profile_avatar(
        &self,
        transport: &Transport,
        id: String,
        version: String,
        policy: ProfilePolicy,
    ) -> Result<Option<Vec<u8>>, ReplicaError> {
        self.ensure_transport(transport)?;
        if !valid_id(&id)
            || version.len() != 64
            || !version
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        {
            return Err(ApiError::InvalidArgument("Invalid avatar identity".into()).into());
        }
        let now = timestamp();
        if matches!(policy, ProfilePolicy::LocalOnly | ProfilePolicy::CacheFirst) {
            let query = (id.clone(), version.clone());
            let cached = self.db.sync_read(move |db| {
                Ok(db.query_row("SELECT data FROM _pebble_avatars WHERE id=? AND version=? AND checked>?",
                    params![query.0, query.1, now-OFFLINE], |row| row.get(0)).optional()?)
            }).await?;
            self.ensure_account()?;
            if cached.is_some() || matches!(policy, ProfilePolicy::LocalOnly) {
                return Ok(cached);
            }
        }
        let input =
            serde_json::to_vec(&json!({"id": id, "version": version})).map_err(json_error)?;
        let avatar = match transport.client.call(Operation::UserAvatar, &input).await {
            Ok(bytes) => bytes,
            Err(ApiError::Http { code, .. }) if code == "AVATAR_NOT_FOUND" => return Ok(None),
            Err(error) => return Err(error.into()),
        };
        if !matches!(policy, ProfilePolicy::RemoteOnly) && avatar.len() <= 1 << 20 {
            let stored = avatar.clone();
            let account = self.account.clone();
            self.db
                .sync_transaction(move |tx| {
                    if account.is_cancelled() {
                        return Err(Error::AccountMismatch);
                    }
                    tx.execute(
                        "INSERT OR REPLACE INTO _pebble_avatars VALUES (?,?,?,?)",
                        params![id, version, stored, now],
                    )?;
                    Ok(())
                })
                .await?;
        }
        self.ensure_account()?;
        Ok(Some(avatar))
    }

    fn ensure_transport(&self, transport: &Transport) -> Result<(), ReplicaError> {
        self.ensure_account()?;
        if transport.owner != self.owner {
            return Err(ApiError::AccountMismatch.into());
        }
        Ok(())
    }
}

fn checked_ids(ids: Vec<String>) -> Result<BTreeSet<String>, ReplicaError> {
    let ids: BTreeSet<String> = ids.into_iter().collect();
    if ids.len() > 50 || ids.iter().any(|id| !valid_id(id)) {
        return Err(ApiError::InvalidArgument("Expected up to 50 valid user IDs".into()).into());
    }
    Ok(ids)
}

fn valid_id(id: &str) -> bool {
    !id.is_empty()
        && id.len() <= 64
        && id
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
}

fn timestamp() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64
}

fn json_error(error: serde_json::Error) -> Error {
    Error::Database(error.to_string())
}

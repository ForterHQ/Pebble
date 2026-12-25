use super::{
    Change, Changes, Counter, Frame, Offset, Partition, Stream, StreamRequest, Target, Transport,
};
use crate::{service::ApiError, CancellationToken, Database, Error};
use rusqlite::{params, OptionalExtension, Transaction};
use serde_json::value::RawValue;
use std::{collections::BTreeMap, path::PathBuf, sync::Arc};
use tokio::sync::OwnedSemaphorePermit;

#[derive(Debug, thiserror::Error)]
pub enum ReplicaError {
    #[error(transparent)]
    Store(#[from] Error),
    #[error(transparent)]
    Service(#[from] ApiError),
    #[error("A sync connection is already active for this database")]
    Busy,
    #[error("Partition checksum failed. Reconnect to download the affected partitions again")]
    Checksum,
    #[error("The sync stream ended")]
    Disconnected,
}

type Result<T> = std::result::Result<T, ReplicaError>;

#[derive(Clone, Debug)]
pub struct ReplicatedRow {
    pub id: String,
    pub values_json: String,
}

#[derive(Clone, Copy, Debug)]
pub struct Publication {
    pub revision: Counter,
    pub accepted_write: Option<Counter>,
}

pub struct Replica {
    pub(super) db: Arc<Database>,
    pub(super) owner: String,
    pub(super) client_id: String,
    account_id: String,
    pub(super) account: CancellationToken,
    pub(super) asset_tickets: tokio::sync::Mutex<super::assets::Tickets>,
    pub(super) profile_requests: tokio::sync::Mutex<()>,
    pub(super) profile_changes: tokio::sync::watch::Sender<()>,
}

pub struct ReplicaConnection {
    db: Arc<Database>,
    stream: Stream,
    target: Option<Target>,
    partitions: BTreeMap<String, Partition>,
    _slot: OwnedSemaphorePermit,
}

const SCHEMA: &str = "
    CREATE TABLE IF NOT EXISTS _pebble_replica_state (
        only_row INTEGER PRIMARY KEY CHECK (only_row = 1), client_id TEXT NOT NULL,
        revision INTEGER, accepted_write INTEGER
    );
    CREATE TABLE IF NOT EXISTS _pebble_replica_options (
        key TEXT PRIMARY KEY, value INTEGER NOT NULL
    ) WITHOUT ROWID;
    CREATE TABLE IF NOT EXISTS _pebble_replica_offsets (
        name TEXT PRIMARY KEY, cursor INTEGER NOT NULL, checksum INTEGER NOT NULL
    ) WITHOUT ROWID;
    CREATE TABLE IF NOT EXISTS _pebble_replica_candidates (
        partition TEXT NOT NULL, name TEXT NOT NULL, id TEXT NOT NULL,
        source TEXT NOT NULL, sequence INTEGER NOT NULL, data TEXT NOT NULL,
        PRIMARY KEY (partition, name, id, source)
    ) WITHOUT ROWID;
    CREATE INDEX IF NOT EXISTS _pebble_candidates_lookup
        ON _pebble_replica_candidates(name, id, sequence DESC, partition, source);
    CREATE TABLE IF NOT EXISTS _pebble_replica_dirty (
        name TEXT NOT NULL, id TEXT NOT NULL, PRIMARY KEY (name, id)
    ) WITHOUT ROWID;
    CREATE TABLE IF NOT EXISTS _pebble_replica_visible (
        name TEXT NOT NULL, id TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY (name, id)
    ) WITHOUT ROWID;";

impl Replica {
    /// Open a dedicated SQLite replica for the authenticated endpoint, environment and account.
    pub async fn open(path: PathBuf, transport: &Transport) -> Result<Self> {
        Self::open_importing(path, None, transport).await
    }

    pub async fn open_importing(
        path: PathBuf,
        source: Option<PathBuf>,
        transport: &Transport,
    ) -> Result<Self> {
        let owner = transport.owner.clone();
        if transport.epoch.cancellation.is_cancelled() {
            return Err(ApiError::AccountMismatch.into());
        }
        let db = Arc::new(Database::open(path, owner.clone()).await?);
        let import_owner = owner.clone();
        let client_id = db
            .sync_transaction(move |tx| {
                tx.execute_batch(SCHEMA)?;
                tx.execute_batch(super::outbox::SCHEMA)?;
                super::projection::install_read_projection(tx)?;
                tx.execute_batch(super::assets::SCHEMA)?;
                super::assets::sweep(tx,true)?;
                tx.execute_batch(super::profiles::SCHEMA)?;
                tx.execute_batch(super::projection::SCHEMA)?;
                let id: Option<String> = tx
                    .query_row(
                        "SELECT client_id FROM _pebble_replica_state WHERE only_row=1",
                        [],
                        |row| row.get(0),
                    )
                    .optional()?;
                match id {
                    Some(id) => Ok(id),
                    None => {
                        if let Some(source) = source {
                            if let Some(id) = super::import::import(tx, &source, &import_owner)? {
                                tx.execute("INSERT INTO _pebble_replica_state(only_row,client_id) VALUES(1,?)", [&id])?;
                                return Ok(id);
                            }
                        }
                        let id: String = tx.query_row(
                            "INSERT INTO _pebble_replica_state(only_row, client_id)
                         VALUES(1, lower(hex(randomblob(16)))) RETURNING client_id",
                            [],
                            |row| row.get(0),
                        )?;
                        Ok(id)
                    }
                }
            })
            .await?;
        Ok(Self {
            db,
            owner,
            client_id,
            account_id: transport
                .principal
                .split_once(':')
                .map_or("", |(_, id)| id)
                .into(),
            account: transport.epoch.cancellation.clone(),
            asset_tickets: Default::default(),
            profile_requests: tokio::sync::Mutex::new(()),
            profile_changes: tokio::sync::watch::channel(()).0,
        })
    }

    pub async fn sync_enabled(&self) -> Result<bool> {
        self.ensure_account()?;
        Ok(self
            .db
            .sync_read(|db| {
                Ok(db
                    .query_row(
                        "SELECT value FROM _pebble_replica_options WHERE key='sync_enabled'",
                        [],
                        |row| row.get(0),
                    )
                    .optional()?
                    .unwrap_or(false))
            })
            .await?)
    }

    pub async fn initialize_sync_enabled(&self, enabled: bool) -> Result<()> {
        self.ensure_account()?;
        self.db
            .sync_transaction(move |tx| {
                tx.execute(
                    "INSERT OR IGNORE INTO _pebble_replica_options VALUES('sync_enabled',?)",
                    [enabled],
                )?;
                Ok(())
            })
            .await?;
        Ok(())
    }

    pub async fn set_sync_enabled(&self, enabled: bool) -> Result<()> {
        self.ensure_account()?;
        Ok(self.db.tracked_sync_transaction(&["_pebble_replica_options"], move |tx| {
            tx.execute("INSERT INTO _pebble_replica_options VALUES('sync_enabled',?)
                        ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE value IS NOT excluded.value", [enabled])?;
            Ok(())
        }).await?)
    }

    pub async fn mutate(
        &self,
        action: super::Action,
        collection: String,
        id: Option<String>,
        values: Option<serde_json::Map<String, serde_json::Value>>,
    ) -> Result<String> {
        let id = match id {
            Some(id) if !id.is_empty() => id,
            _ if matches!(action, super::Action::Put) => Self::new_record_id()?,
            _ => return Err(ApiError::InvalidArgument("该操作需要记录 ID".into()).into()),
        };
        self.write(vec![super::Mutation {
            action,
            collection,
            row_id: id.clone(),
            values,
            previous: None,
            preconditions: Default::default(),
            merge_relations: Vec::new(),
            metadata: None,
        }])
        .await?;
        Ok(id)
    }

    pub fn new_record_id() -> Result<String> {
        Ok(pebble_database::new_record_id()?)
    }

    pub fn account_cancellation(&self) -> CancellationToken {
        self.account.clone()
    }

    pub fn account_id(&self) -> &str {
        &self.account_id
    }

    pub fn client_id(&self) -> &str {
        &self.client_id
    }

    /// Each connection resumes from the durably staged partition cursors.
    pub async fn connect(
        &self,
        transport: &Transport,
        mut request: StreamRequest,
    ) -> Result<ReplicaConnection> {
        self.ensure_account()?;
        if self.owner != transport.owner {
            return Err(ApiError::AccountMismatch.into());
        }
        let slot = self
            .db
            .sync_slot()?
            .try_acquire_owned()
            .map_err(|_| ReplicaError::Busy)?;
        request.client_id.clone_from(&self.client_id);
        request.partitions = self
            .db
            .sync_transaction(|db| {
                let mut query =
                    db.prepare("SELECT name,cursor FROM _pebble_replica_offsets ORDER BY name")?;
                let rows = query.query_map([], |row| {
                    Ok(Offset {
                        partition: row.get(0)?,
                        cursor: Counter(row.get(1)?),
                    })
                })?;
                Ok(rows.collect::<rusqlite::Result<_>>()?)
            })
            .await?;
        let stream = transport.connect(&request).await?;
        Ok(ReplicaConnection {
            db: self.db.clone(),
            stream,
            target: None,
            partitions: BTreeMap::new(),
            _slot: slot,
        })
    }

    /// Upload pending writes and wait for a verified checkpoint covering them.
    pub async fn synchronize(
        &self,
        transport: &Transport,
        streams: super::Streams,
    ) -> Result<Publication> {
        let mut connection = self
            .connect(
                transport,
                StreamRequest {
                    streams,
                    ..Default::default()
                },
            )
            .await?;
        let barrier = self.flush(transport).await?;
        let pending = self
            .db
            .sync_read(|db| {
                Ok(db.query_row(
                    "SELECT MAX(barrier) FROM _pebble_replica_outbox",
                    [],
                    |row| row.get::<_, Option<i64>>(0),
                )?)
            })
            .await?
            .map(Counter);
        let barrier = barrier.max(pending);
        loop {
            let published = connection.update().await?;
            if barrier.is_none_or(|expected| {
                published
                    .accepted_write
                    .is_some_and(|seen| seen >= expected)
            }) {
                return Ok(published);
            }
        }
    }

    pub async fn rows(
        &self,
        collection: String,
        after_id: Option<String>,
        limit: u32,
    ) -> Result<Vec<ReplicatedRow>> {
        if limit == 0 || limit > 10_000 {
            return Err(ApiError::InvalidArgument(
                "Expected a replica page size from 1 to 10000".into(),
            )
            .into());
        }
        self.ensure_account()?;
        let rows = self.db.sync_read(move |db| {
            let mut query = db.prepare(
                "SELECT id,data FROM _pebble_replica_local WHERE name=?1 AND id>?2 AND data IS NOT NULL
                 UNION ALL
                 SELECT base.id,base.data FROM _pebble_replica_visible base WHERE base.name=?1 AND base.id>?2
                 AND NOT EXISTS(SELECT 1 FROM _pebble_replica_local local WHERE local.name=base.name AND local.id=base.id)
                 ORDER BY id LIMIT ?3"
            )?;
            let rows = query.query_map(params![collection, after_id.unwrap_or_default(), limit], |row| {
                Ok(ReplicatedRow { id: row.get(0)?, values_json: row.get(1)? })
            })?;
            Ok(rows.collect::<rusqlite::Result<_>>()?)
        }).await?;
        self.ensure_account()?;
        Ok(rows)
    }

    pub async fn publication(&self) -> Result<Option<Publication>> {
        self.ensure_account()?;
        let publication = self
            .db
            .sync_read(|db| {
                db.query_row(
                    "SELECT revision,accepted_write FROM _pebble_replica_state WHERE only_row=1",
                    [],
                    |row| {
                        let revision: Option<i64> = row.get(0)?;
                        let accepted: Option<i64> = row.get(1)?;
                        Ok(revision.map(|revision| Publication {
                            revision: Counter(revision),
                            accepted_write: accepted.map(Counter),
                        }))
                    },
                )
                .map_err(Error::from)
            })
            .await?;
        self.ensure_account()?;
        Ok(publication)
    }

    pub(super) fn ensure_account(&self) -> Result<()> {
        if self.account.is_cancelled() {
            return Err(ApiError::AccountMismatch.into());
        }
        Ok(())
    }
}

impl ReplicaConnection {
    /// Wait until the next complete, verified publication. Partial publications stay staged.
    pub async fn update(&mut self) -> Result<Publication> {
        loop {
            let frame = self
                .stream
                .next_frame()
                .await?
                .ok_or(ReplicaError::Disconnected)?;
            match frame {
                Frame::Snapshot(snapshot) => {
                    let active = snapshot
                        .partitions
                        .into_iter()
                        .map(|part| (part.partition.clone(), part))
                        .collect::<BTreeMap<_, _>>();
                    let partitions = active.keys().cloned().collect::<Vec<_>>();
                    self.db
                        .sync_transaction(move |tx| {
                            let inactive = {
                                let mut query = tx.prepare(
                                    "SELECT name FROM _pebble_replica_offsets ORDER BY name",
                                )?;
                                let names = query.query_map([], |r| r.get::<_, String>(0))?;
                                names.collect::<rusqlite::Result<Vec<_>>>()?
                            };
                            for name in inactive {
                                if partitions.binary_search(&name).is_err() {
                                    drop_partition(tx, &name)?;
                                }
                            }
                            Ok(())
                        })
                        .await?;
                    self.target = Some(snapshot.target);
                    self.partitions = active;
                }
                Frame::Delta(delta) => {
                    self.target.ok_or(ApiError::Protocol)?;
                    let removed = delta.drop_partitions.clone();
                    self.db
                        .sync_transaction(move |tx| {
                            for name in removed {
                                drop_partition(tx, &name)?;
                            }
                            Ok(())
                        })
                        .await?;
                    self.target = Some(delta.target);
                    for name in delta.drop_partitions {
                        self.partitions.remove(&name);
                    }
                    for part in delta.set_partitions {
                        self.partitions.insert(part.partition.clone(), part);
                    }
                }
                Frame::Changes(page) => {
                    if !self.partitions.contains_key(&page.partition) {
                        return Err(ApiError::Protocol.into());
                    }
                    self.db
                        .sync_transaction(move |tx| store_page(tx, page))
                        .await?;
                }
                Frame::Publish(target) => {
                    let checkpoint = self
                        .target
                        .filter(|next| next.revision == target.revision)
                        .ok_or(ApiError::Protocol)?;
                    let checksums = self
                        .partitions
                        .iter()
                        .map(|(name, p)| (name.clone(), p.checksum as u32))
                        .collect::<Vec<_>>();
                    let verified = self
                        .db
                        .tracked_sync_transaction(super::outbox::VISIBLE_CHANGES, move |tx| {
                            publish(tx, checkpoint, checksums)
                        })
                        .await?;
                    if !verified {
                        return Err(ReplicaError::Checksum);
                    }
                    self.db
                        .sync_transaction(|tx| super::assets::sweep(tx, false))
                        .await?;
                    return Ok(Publication {
                        revision: checkpoint.revision,
                        accepted_write: checkpoint.accepted_write,
                    });
                }
                Frame::PublishPriority(partial) => {
                    self.target
                        .filter(|next| next.revision == partial.target.revision)
                        .ok_or(ApiError::Protocol)?;
                }
                Frame::Session(session) if session.seconds <= 0 => {
                    return Err(ReplicaError::Disconnected)
                }
                Frame::Session(_) => {}
            }
        }
    }
}

fn drop_partition(tx: &Transaction<'_>, name: &str) -> crate::Result<()> {
    clear_candidates(tx, name)?;
    tx.execute("DELETE FROM _pebble_replica_offsets WHERE name=?", [name])?;
    Ok(())
}

fn clear_candidates(tx: &Transaction<'_>, name: &str) -> crate::Result<()> {
    tx.execute("INSERT OR IGNORE INTO _pebble_replica_dirty SELECT name,id FROM _pebble_replica_candidates WHERE partition=?", [name])?;
    tx.execute(
        "DELETE FROM _pebble_replica_candidates WHERE partition=?",
        [name],
    )?;
    Ok(())
}

fn store_page(tx: &Transaction<'_>, page: Changes) -> crate::Result<()> {
    let (cursor, mut checksum): (i64, u32) = tx
        .query_row(
            "SELECT cursor,checksum FROM _pebble_replica_offsets WHERE name=?",
            [&page.partition],
            |row| Ok((row.get(0)?, row.get(1)?)),
        )
        .optional()?
        .unwrap_or_default();
    if page.cursor.0 != cursor {
        return Err(Error::InvalidArgument(
            "Unexpected sync partition cursor".to_owned(),
        ));
    }
    let mut mark = tx.prepare_cached("INSERT OR IGNORE INTO _pebble_replica_dirty VALUES (?,?)")?;
    let mut put = tx.prepare_cached(
        "INSERT INTO _pebble_replica_candidates VALUES (?,?,?,?,?,?)
         ON CONFLICT(partition,name,id,source) DO UPDATE SET sequence=excluded.sequence,data=excluded.data"
    )?;
    let mut remove = tx.prepare_cached(
        "DELETE FROM _pebble_replica_candidates WHERE partition=? AND name=? AND id=? AND source=?",
    )?;
    for change in page.operations {
        match change.change {
            Change::Put => {
                let values = serde_json::from_str::<&RawValue>(&change.values)
                    .map_err(|_| Error::InvalidArgument("Invalid sync row".into()))?;
                if !values.get().starts_with('{') {
                    return Err(Error::InvalidArgument("Invalid sync row".into()));
                }
                put.execute(params![
                    page.partition,
                    change.table,
                    change.row,
                    change.source,
                    change.sequence.0,
                    change.values
                ])?;
                mark.execute(params![change.table, change.row])?;
            }
            Change::Remove => {
                remove.execute(params![
                    page.partition,
                    change.table,
                    change.row,
                    change.source
                ])?;
                mark.execute(params![change.table, change.row])?;
            }
            Change::Clear => clear_candidates(tx, &page.partition)?,
            Change::Move => {}
        }
        checksum = if change.change == Change::Clear {
            change.checksum
        } else {
            checksum.wrapping_add(change.checksum)
        };
    }
    tx.execute(
        "INSERT INTO _pebble_replica_offsets VALUES (?,?,?) ON CONFLICT(name)
         DO UPDATE SET cursor=excluded.cursor,checksum=excluded.checksum",
        params![page.partition, page.next_cursor.0, checksum],
    )?;
    Ok(())
}

fn publish(
    tx: &Transaction<'_>,
    target: Target,
    checksums: Vec<(String, u32)>,
) -> crate::Result<bool> {
    let mut valid = true;
    let mut read =
        tx.prepare_cached("SELECT checksum FROM _pebble_replica_offsets WHERE name=?")?;
    for (partition, expected) in &checksums {
        let current: u32 = read
            .query_row([partition], |row| row.get(0))
            .optional()?
            .unwrap_or_default();
        if current != *expected {
            drop_partition(tx, partition)?;
            valid = false;
        }
    }
    if !valid {
        return Ok(false);
    }
    tx.execute_batch(
        "DELETE FROM _pebble_replica_visible AS row
            WHERE (row.name,row.id) IN (SELECT name,id FROM _pebble_replica_dirty)
            AND NOT EXISTS (SELECT 1 FROM _pebble_replica_candidates candidate WHERE candidate.name=row.name AND candidate.id=row.id);
         WITH rows AS (
            SELECT dirty.name,dirty.id,(
                SELECT data FROM _pebble_replica_candidates candidate WHERE candidate.name=dirty.name AND candidate.id=dirty.id
                ORDER BY sequence DESC,partition,source LIMIT 1
            ) AS data FROM _pebble_replica_dirty dirty
         )
         INSERT INTO _pebble_replica_visible SELECT name,id,data FROM rows WHERE data IS NOT NULL
         ON CONFLICT(name,id) DO UPDATE SET data=excluded.data WHERE excluded.data IS NOT _pebble_replica_visible.data;"
    )?;
    tx.execute(
        "UPDATE _pebble_replica_state SET revision=?1,accepted_write=COALESCE(?2,accepted_write) WHERE only_row=1",
        params![target.revision.0, target.accepted_write.map(|value| value.0)],
    )?;
    super::outbox::reconcile_published(tx)?;
    tx.execute("DELETE FROM _pebble_replica_dirty", [])?;
    Ok(true)
}

use super::{Action, Counter, Mutation, Replica, ReplicaError, Transport, Upload};
use crate::{service::ApiError, Error};
use rusqlite::{params, OptionalExtension, Transaction};
use serde_json::{Map, Value};
use std::collections::BTreeSet;

const MAX_UPLOAD: usize = 2 << 20;

pub(super) const SCHEMA: &str = "
    CREATE TABLE IF NOT EXISTS _pebble_replica_outbox (
        id INTEGER PRIMARY KEY AUTOINCREMENT, payload BLOB NOT NULL,
        uploaded INTEGER NOT NULL DEFAULT 0, barrier INTEGER
    );
    CREATE TABLE IF NOT EXISTS _pebble_dependencies(
        tx INTEGER NOT NULL REFERENCES _pebble_replica_outbox(id) ON DELETE CASCADE,
        parent INTEGER NOT NULL, PRIMARY KEY(tx,parent)
    ) WITHOUT ROWID;
    CREATE TABLE IF NOT EXISTS _pebble_model_receipts(
        tx INTEGER PRIMARY KEY, state TEXT NOT NULL
    );
    CREATE INDEX IF NOT EXISTS _pebble_outbox_waiting ON _pebble_replica_outbox(uploaded,id);
    CREATE INDEX IF NOT EXISTS _pebble_outbox_barrier ON _pebble_replica_outbox(barrier);
    CREATE TABLE IF NOT EXISTS _pebble_replica_edits (
        tx INTEGER NOT NULL REFERENCES _pebble_replica_outbox(id) ON DELETE CASCADE,
        position INTEGER NOT NULL, name TEXT NOT NULL, id TEXT NOT NULL, action TEXT NOT NULL,
        data TEXT NOT NULL, PRIMARY KEY (tx,position)
    ) WITHOUT ROWID;
    CREATE INDEX IF NOT EXISTS _pebble_edits_lookup ON _pebble_replica_edits(name,id,tx,position);
    CREATE TABLE IF NOT EXISTS _pebble_replica_local (
        name TEXT NOT NULL, id TEXT NOT NULL, data TEXT, PRIMARY KEY (name,id)
    ) WITHOUT ROWID;
    CREATE TABLE IF NOT EXISTS _pebble_replica_upload_failures (
        tx INTEGER PRIMARY KEY, code TEXT NOT NULL, message TEXT NOT NULL, payload BLOB NOT NULL
    );
    CREATE TABLE IF NOT EXISTS _pebble_replica_failure_fields(
        tx INTEGER PRIMARY KEY REFERENCES _pebble_replica_upload_failures(tx) ON DELETE CASCADE,
        fields TEXT NOT NULL
    );";

#[derive(Clone, Debug)]
pub struct UploadFailure {
    pub transaction: Counter,
    pub code: String,
    pub message: String,
    pub request_json: Vec<u8>,
    pub fields_json: String,
}

type Result<T> = std::result::Result<T, ReplicaError>;
type RowKey = (String, String);

impl Replica {
    /// Store the upload request and update the local read view in one SQLite transaction.
    pub async fn write(&self, mutations: Vec<Mutation>) -> Result<Counter> {
        self.ensure_account()?;
        let client_id = self.client_id.clone();
        let account = self.account.clone();
        Ok(self
            .db
            .tracked_sync_transaction(LOCAL_CHANGES, move |tx| {
                if account.is_cancelled() {
                    return Err(Error::AccountMismatch);
                }
                enqueue(tx, client_id, mutations)
            })
            .await?)
    }

    /// Remove a value from an array field and delete the referenced record atomically.
    pub async fn delete_with_array_cleanup(
        &self,
        collection: String,
        id: String,
        referring_collection: String,
        field: String,
    ) -> Result<Counter> {
        self.ensure_account()?;
        let client_id = self.client_id.clone();
        let account = self.account.clone();
        Ok(self
            .db
            .tracked_sync_transaction(LOCAL_CHANGES, move |tx| {
                if account.is_cancelled() {
                    return Err(Error::AccountMismatch);
                }
                let path = super::projection::json_path(&field)?;
                let sql = format!(
                    "SELECT row.id,json_extract(row.data,?2) FROM ({}) row
                 WHERE CASE WHEN json_valid(json_extract(row.data,?2)) THEN
                       json_type(json_extract(row.data,?2))='array' AND EXISTS
                       (SELECT 1 FROM json_each(json_extract(row.data,?2)) WHERE type='text' AND value=?3)
                     ELSE 0 END",
                    super::projection::visible_rows("?1")
                );
                let mut query = tx.prepare(&sql)?;
                let mut matching = query.query(params![referring_collection, path, id])?;
                let mut mutations = Vec::new();
                while let Some(row) = matching.next()? {
                    let values: String = row.get(1)?;
                    let mut values: Vec<Value> =
                        serde_json::from_str(&values).map_err(data_error)?;
                    values.retain(|value| value.as_str() != Some(&id));
                    mutations.push(Mutation {
                        action: Action::Patch,
                        collection: referring_collection.clone(),
                        row_id: row.get(0)?,
                        values: Some(Map::from_iter([(field.clone(), Value::Array(values))])),
                        previous: None,
                        preconditions: Default::default(),
            merge_relations: Vec::new(),
                        metadata: None,
                    });
                }
                mutations.push(Mutation {
                    action: Action::Delete,
                    collection,
                    row_id: id,
                    values: None,
                    previous: None,
                    preconditions: Default::default(),
            merge_relations: Vec::new(),
                    metadata: None,
                });
                enqueue(tx, client_id, mutations)
            })
            .await?)
    }

    /// Send queued transactions in order, then request a checkpoint for uploaded edits.
    /// Network errors leave the request and its transaction ID available for retry.
    pub async fn flush(&self, transport: &Transport) -> Result<Option<Counter>> {
        self.ensure_account()?;
        if self.owner != transport.owner {
            return Err(ApiError::AccountMismatch.into());
        }
        let _gate = self
            .db
            .upload_slot()?
            .acquire_owned()
            .await
            .map_err(|_| ReplicaError::Busy)?;
        self.flush_locked(transport).await
    }

    async fn flush_locked(&self, transport: &Transport) -> Result<Option<Counter>> {
        // A temporarily unavailable object store must not stall unrelated rows.
        use super::assets::AssetUpload;
        let mut deferred = None;
        let mut after = 0;
        while let Some((id, payload)) = self.next_upload(after).await? {
            after = id;
            let uploaded = match self.upload_assets(transport, id).await {
                Ok(AssetUpload::Cancelled) => continue,
                Ok(AssetUpload::Unreadable(error)) => {
                    self.reject(
                        id,
                        "ASSET_LOCAL_IO".into(),
                        format!("本地附件无法读取：{error}"),
                        "[]".into(),
                    )
                    .await?;
                    continue;
                }
                Ok(AssetUpload::Ready) => {
                    // The write may have been cancelled while staging a file.
                    let exists = self
                        .db
                        .sync_transaction(move |tx| {
                            tx.execute(
                                "UPDATE _pebble_asset_local SET state='submitting' WHERE tx=?",
                                [id],
                            )?;
                            Ok(tx.query_row(
                                "SELECT EXISTS(SELECT 1 FROM _pebble_replica_outbox WHERE id=?)",
                                [id],
                                |r| r.get::<_, bool>(0),
                            )?)
                        })
                        .await?;
                    if !exists {
                        continue;
                    }
                    transport.upload_bytes(payload).await
                }
                Err(ReplicaError::Service(
                    error @ (ApiError::Network
                    | ApiError::Timeout
                    | ApiError::Http {
                        status: 408 | 429 | 500..=599,
                        ..
                    }),
                )) => {
                    let message = error.to_string();
                    self.db.sync_transaction(move|tx|{
                        tx.execute("UPDATE _pebble_asset_local SET attempts=attempts+1,last_error=? WHERE tx=?",params![message,id])?;
                        Ok(())
                    }).await?;
                    deferred = Some(error);
                    continue;
                }
                Err(ReplicaError::Service(error)) => Err(error),
                Err(error) => return Err(error),
            };
            match uploaded {
                Ok(()) => {
                    self.db
                        .sync_transaction(move |tx| {
                            tx.execute(
                                "UPDATE _pebble_replica_outbox SET uploaded=1 WHERE id=?",
                                [id],
                            )?;
                            tx.execute(
                                "UPDATE _pebble_asset_local SET state='committed' WHERE tx=?",
                                [id],
                            )?;
                            Ok(())
                        })
                        .await?;
                }
                Err(ApiError::Http {
                    status: 413 | 422,
                    code,
                    message,
                    fields_json,
                    ..
                }) if code != "HTTP_ERROR" => {
                    self.reject(id, code, message, fields_json).await?;
                }
                Err(error) => return Err(error.into()),
            }
        }
        let maximum: Option<i64> = self.db.sync_read(|db| {
            Ok(db.query_row("SELECT MAX(id) FROM _pebble_replica_outbox WHERE uploaded=1 AND barrier IS NULL", [], |row| row.get(0))?)
        }).await?;
        let Some(maximum) = maximum else {
            if let Some(error) = deferred {
                return Err(error.into());
            }
            return Ok(None);
        };

        let request = self.reserve_checkpoint(maximum).await?;
        let accepted = transport
            .request_checkpoint(&self.client_id, request)
            .await?;
        if accepted != request {
            self.db.sync_transaction(move |tx| {
                tx.execute("UPDATE _pebble_replica_options SET value=MAX(value,?) WHERE key='checkpoint_request'", [accepted.0])?;
                Ok(())
            }).await?;
            return Err(ReplicaError::Disconnected);
        }
        self.db.tracked_sync_transaction(VISIBLE_CHANGES, move |tx| {
            tx.execute(
                "UPDATE _pebble_replica_outbox SET barrier=?2 WHERE uploaded=1 AND barrier IS NULL AND id<=?1",
                params![maximum, accepted.0],
            )?;
            retire_confirmed(tx, BTreeSet::new())
        }).await?;
        if let Some(error) = deferred {
            return Err(error.into());
        }
        Ok(Some(accepted))
    }

    pub(super) async fn request_read_checkpoint(&self, transport: &Transport) -> Result<Counter> {
        let _gate = self
            .db
            .upload_slot()?
            .acquire_owned()
            .await
            .map_err(|_| ReplicaError::Busy)?;
        let request = self.reserve_checkpoint(0).await?;
        Ok(transport
            .request_checkpoint(&self.client_id, request)
            .await?)
    }

    async fn reserve_checkpoint(&self, minimum: i64) -> Result<Counter> {
        let request = self
            .db
            .sync_transaction(move |tx| {
                let last: Option<i64> = tx
                    .query_row(
                        "SELECT value FROM _pebble_replica_options WHERE key='checkpoint_request'",
                        [],
                        |row| row.get(0),
                    )
                    .optional()?;
                let published: Option<i64> = tx.query_row(
                    "SELECT accepted_write FROM _pebble_replica_state WHERE only_row=1",
                    [],
                    |row| row.get(0),
                )?;
                let next = last
                    .max(published)
                    .unwrap_or_default()
                    .max(minimum)
                    .checked_add(1)
                    .ok_or_else(|| Error::Database("Sync checkpoint counter exhausted".into()))?;
                tx.execute(
                    "INSERT OR REPLACE INTO _pebble_replica_options VALUES('checkpoint_request',?)",
                    [next],
                )?;
                Ok(next)
            })
            .await?;
        Ok(Counter(request))
    }

    pub async fn upload_failures(&self, limit: u32) -> Result<Vec<UploadFailure>> {
        self.ensure_account()?;
        let failures = self.db.sync_read(move |db| {
            let mut query = db.prepare("SELECT f.tx,f.code,f.message,f.payload,COALESCE(d.fields,'[]') FROM _pebble_replica_upload_failures f
                LEFT JOIN _pebble_replica_failure_fields d USING(tx) ORDER BY f.tx LIMIT ?")?;
            let rows = query.query_map([limit.min(1000)], |row| {
                Ok(UploadFailure {
                    transaction: Counter(row.get(0)?),
                    code: row.get(1)?,
                    message: row.get(2)?,
                    request_json: row.get(3)?,
                    fields_json: row.get(4)?,
                })
            })?;
            Ok(rows.collect::<rusqlite::Result<_>>()?)
        }).await?;
        self.ensure_account()?;
        Ok(failures)
    }

    /// 批量获取待同步和失败的记录，精确查询单笔事务时还包含完成回执。
    pub async fn model_status(&self, transaction: Option<i64>) -> Result<Vec<u8>> {
        self.ensure_account()?;
        let bytes = self.db.sync_read(move |db| {
            let mut query = db.prepare("SELECT o.id,e.name,e.id,CASE
                 WHEN o.uploaded THEN 'awaitingConfirmation'
                 WHEN EXISTS(SELECT 1 FROM _pebble_dependencies d JOIN _pebble_replica_outbox p ON p.id=d.parent WHERE d.tx=o.id AND p.uploaded=0) THEN 'blocked'
                 WHEN EXISTS(SELECT 1 FROM _pebble_asset_local a WHERE a.tx=o.id AND (sent>0 OR state='submitting')) THEN 'uploading'
                 ELSE 'pending' END FROM _pebble_replica_outbox o JOIN _pebble_replica_edits e ON e.tx=o.id WHERE ?1 IS NULL OR o.id=?1
                 UNION ALL SELECT f.tx,json_extract(m.value,'$.collection'),json_extract(m.value,'$.row_id'),
                 CASE f.code WHEN 'FIELD_CONFLICT' THEN 'conflict' WHEN 'ASSET_CONFLICT' THEN 'conflict' WHEN 'DEPENDENCY_FAILED' THEN 'blocked' ELSE 'rejected' END
                 FROM _pebble_replica_upload_failures f,json_each(CAST(f.payload AS TEXT),'$.mutations') m WHERE ?1 IS NULL OR f.tx=?1
                 UNION ALL SELECT tx,'','',state FROM _pebble_model_receipts WHERE tx=?1 ORDER BY 1")?;
            let rows = query.query_map([transaction], |r| Ok(serde_json::json!({
                "transaction": r.get::<_,i64>(0)?, "table":r.get::<_,String>(1)?, "id":r.get::<_,String>(2)?, "state":r.get::<_,String>(3)?
            })))?.collect::<rusqlite::Result<Vec<_>>>()?;
            serde_json::to_vec(&rows).map_err(data_error)
        }).await?;
        self.ensure_account()?;
        Ok(bytes)
    }

    pub async fn pending_transactions(&self) -> Result<Vec<i64>> {
        self.ensure_account()?;
        Ok(self
            .db
            .sync_read(|db| {
                let mut query = db.prepare("SELECT id FROM _pebble_replica_outbox ORDER BY id")?;
                let rows = query.query_map([], |row| row.get(0))?;
                Ok(rows.collect::<rusqlite::Result<Vec<_>>>()?)
            })
            .await?)
    }

    pub async fn confirmed_transactions(&self, pending: Vec<i64>) -> Result<(Vec<i64>, Vec<i64>)> {
        self.ensure_account()?;
        let result = self
            .db
            .sync_read(move |db| {
                let mut confirmed = Vec::new();
                let mut rejected = Vec::new();
                let mut query = db.prepare(
                    "SELECT EXISTS(SELECT 1 FROM _pebble_replica_upload_failures WHERE tx=?1),
                        EXISTS(SELECT 1 FROM _pebble_replica_outbox WHERE id=?1)",
                )?;
                for id in pending {
                    let (failed, waiting) = query.query_row([id], |row| {
                        Ok((row.get::<_, bool>(0)?, row.get::<_, bool>(1)?))
                    })?;
                    if failed {
                        rejected.push(id);
                    } else if !waiting {
                        confirmed.push(id);
                    }
                }
                Ok((confirmed, rejected))
            })
            .await?;
        self.ensure_account()?;
        Ok(result)
    }

    async fn next_upload(&self, after: i64) -> crate::Result<Option<(i64, Vec<u8>)>> {
        self.db.sync_read(move |db| {
            Ok(db.query_row(
                "SELECT o.id,o.payload FROM _pebble_replica_outbox o
                 WHERE o.uploaded=0 AND o.id>? AND NOT EXISTS (
                    SELECT 1 FROM _pebble_dependencies d
                    JOIN _pebble_replica_outbox parent ON parent.id=d.parent
                    WHERE d.tx=o.id AND parent.uploaded=0)
                 AND NOT EXISTS (
                    SELECT 1 FROM _pebble_replica_edits e
                    JOIN _pebble_replica_edits prior ON prior.name=e.name AND prior.id=e.id AND prior.tx<e.tx
                    JOIN _pebble_replica_outbox pending ON pending.id=prior.tx AND pending.uploaded=0
                    WHERE e.tx=o.id)
                 ORDER BY o.id LIMIT 1",
                [after], |row| Ok((row.get(0)?, row.get(1)?)),
            ).optional()?)
        }).await
    }

    async fn reject(
        &self,
        id: i64,
        code: String,
        message: String,
        fields: String,
    ) -> crate::Result<()> {
        self.db.tracked_sync_transaction(VISIBLE_CHANGES, move |tx| {
            let mut touched = keys(tx, "SELECT name,id FROM _pebble_replica_edits WHERE tx=?", [id])?;
            if touched.is_empty() { return Ok(()); }
            tx.execute(
                "INSERT OR IGNORE INTO _pebble_replica_upload_failures SELECT id,?2,?3,payload FROM _pebble_replica_outbox WHERE id=?1",
                params![id,code,message],
            )?;
            tx.execute("INSERT OR REPLACE INTO _pebble_replica_failure_fields VALUES(?,?)", params![id,fields])?;
            tx.execute("UPDATE _pebble_asset_local SET state='failed',last_error=? WHERE tx=?",params![message,id])?;
            let children = tx.prepare("WITH RECURSIVE descendants(id) AS (
                SELECT ?1 UNION SELECT d.tx FROM _pebble_dependencies d JOIN descendants ON d.parent=descendants.id)
                SELECT id FROM descendants WHERE id!=?1")?.query_map([id], |r| r.get::<_,i64>(0))?
                .collect::<rusqlite::Result<Vec<_>>>()?;
            for child in children {
                touched.extend(keys(tx, "SELECT name,id FROM _pebble_replica_edits WHERE tx=?", [child])?);
                let message = format!("依赖事务 {id} 未提交，请先解决该事务");
                tx.execute("INSERT OR IGNORE INTO _pebble_replica_upload_failures SELECT id,'DEPENDENCY_FAILED',?2,payload FROM _pebble_replica_outbox WHERE id=?1",params![child,message])?;
                tx.execute("UPDATE _pebble_asset_local SET state='failed',last_error=? WHERE tx=?",params![message,child])?;
                tx.execute("DELETE FROM _pebble_replica_outbox WHERE id=?", [child])?;
            }
            tx.execute("DELETE FROM _pebble_replica_outbox WHERE id=?", [id])?;
            update_overlay(tx, touched)
        }).await
    }
}

pub(super) const LOCAL_CHANGES: &[&str] = &[
    "_pebble_replica_read",
    "_pebble_replica_local",
    "_pebble_replica_outbox",
];
pub(super) const VISIBLE_CHANGES: &[&str] = &[
    "_pebble_replica_read",
    "_pebble_replica_visible",
    "_pebble_replica_local",
    "_pebble_replica_outbox",
];

pub(super) fn enqueue(
    tx: &Transaction<'_>,
    client_id: String,
    mutations: Vec<Mutation>,
) -> crate::Result<Counter> {
    if mutations.is_empty()
        || mutations.iter().any(|m| {
            m.collection.is_empty()
                || m.row_id.is_empty()
                || m.row_id.len() > 255
                || matches!(m.action, Action::Delete)
                    && m.values.as_ref().is_some_and(|fields| !fields.is_empty())
        })
    {
        return Err(Error::InvalidArgument("Invalid sync mutations".into()));
    }
    if let [edit] = mutations.as_slice() {
        if matches!(edit.action, Action::Delete)
            && super::assets::cancel_unsubmitted_insert(tx, &edit.collection, &edit.row_id)?
        {
            update_overlay(
                tx,
                BTreeSet::from([(edit.collection.clone(), edit.row_id.clone())]),
            )?;
            return Ok(Counter(0));
        }
    }
    let id: i64 = tx.query_row(
        "INSERT INTO _pebble_replica_outbox(payload) VALUES (x'') RETURNING id",
        [],
        |row| row.get(0),
    )?;
    let mut wire = mutations.clone();
    for mutation in &mut wire {
        if let Some(values) = &mut mutation.values {
            super::projection::wire_values(tx, &mutation.collection, values, mutation.action)?;
        }
    }
    let upload = Upload {
        client_id,
        transaction: Counter(id),
        mutations: wire,
    };
    let payload = serde_json::to_vec(&upload).map_err(data_error)?;
    if payload.len() > MAX_UPLOAD {
        return Err(Error::InvalidArgument(
            "Sync transaction exceeded 2 MiB".into(),
        ));
    }
    store_batch(tx, id, &payload, mutations)?;
    Ok(Counter(id))
}

pub(super) fn store_batch(
    tx: &Transaction<'_>,
    id: i64,
    payload: &[u8],
    mutations: Vec<Mutation>,
) -> crate::Result<()> {
    tx.execute(
        "INSERT INTO _pebble_replica_outbox(payload,id) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET payload=excluded.payload",
        params![payload, id],
    )?;
    let mut edit = tx.prepare_cached("INSERT INTO _pebble_replica_edits VALUES (?,?,?,?,?,?)")?;
    let mut touched = BTreeSet::new();
    for (position, mutation) in mutations.into_iter().enumerate() {
        let action = match mutation.action {
            Action::Put | Action::Insert | Action::Upsert => "PUT",
            Action::Patch | Action::Update => "PATCH",
            Action::Delete => "DELETE",
        };
        let data =
            serde_json::to_string(&mutation.values.unwrap_or_default()).map_err(data_error)?;
        edit.execute(params![
            id,
            position as i64,
            mutation.collection,
            mutation.row_id,
            action,
            data
        ])?;
        touched.insert((mutation.collection, mutation.row_id));
    }
    tx.execute(
        "INSERT OR IGNORE INTO _pebble_dependencies
        SELECT ?1, prior.tx FROM _pebble_replica_edits e
        JOIN _pebble_replica_edits prior ON prior.name=e.name AND prior.id=e.id AND prior.tx<e.tx
        JOIN _pebble_replica_outbox o ON o.id=prior.tx WHERE e.tx=?1 AND o.uploaded=0",
        [id],
    )?;
    update_overlay(tx, touched)?;
    Ok(())
}

pub(super) fn reconcile_published(tx: &Transaction<'_>) -> crate::Result<()> {
    let affected = keys(
        tx,
        "SELECT dirty.name,dirty.id FROM _pebble_replica_dirty dirty
         JOIN _pebble_replica_local local USING (name,id)",
        [],
    )?;
    retire_confirmed(tx, affected)
}

const PUBLISHED: &str =
    "barrier <= (SELECT accepted_write FROM _pebble_replica_state WHERE only_row=1)";

fn retire_confirmed(tx: &Transaction<'_>, mut affected: BTreeSet<RowKey>) -> crate::Result<()> {
    affected.extend(keys(tx, &format!(
        "SELECT edit.name,edit.id FROM _pebble_replica_edits edit JOIN _pebble_replica_outbox upload ON edit.tx=upload.id WHERE {PUBLISHED}"
    ), [])?);
    tx.execute(&format!("UPDATE _pebble_asset_local SET state='confirmed' WHERE tx IN (SELECT id FROM _pebble_replica_outbox WHERE {PUBLISHED})"),[])?;
    tx.execute(&format!("INSERT OR REPLACE INTO _pebble_model_receipts SELECT id,'synced' FROM _pebble_replica_outbox WHERE {PUBLISHED}"),[])?;
    tx.execute(
        &format!("DELETE FROM _pebble_replica_outbox WHERE {PUBLISHED}"),
        [],
    )?;
    update_overlay(tx, affected)
}

fn keys(
    tx: &Transaction<'_>,
    sql: &str,
    arguments: impl rusqlite::Params,
) -> crate::Result<BTreeSet<RowKey>> {
    let mut query = tx.prepare_cached(sql)?;
    let rows = query.query_map(arguments, |row| Ok((row.get(0)?, row.get(1)?)))?;
    Ok(rows.collect::<rusqlite::Result<_>>()?)
}

fn update_overlay(tx: &Transaction<'_>, touched: BTreeSet<RowKey>) -> crate::Result<()> {
    if touched.is_empty() {
        return Ok(());
    }
    let mut pending = tx.prepare_cached(
        "SELECT action,data FROM _pebble_replica_edits WHERE name=? AND id=? ORDER BY tx,position",
    )?;
    let mut read_base =
        tx.prepare_cached("SELECT data FROM _pebble_replica_visible WHERE name=? AND id=?")?;
    let mut update = tx.prepare_cached(
        "INSERT INTO _pebble_replica_local VALUES (?,?,?) ON CONFLICT(name,id) DO UPDATE SET data=excluded.data"
    )?;
    let mut remove =
        tx.prepare_cached("DELETE FROM _pebble_replica_local WHERE name=? AND id=?")?;
    for (name, id) in touched {
        let mut edits = pending.query(params![name, id])?;
        let Some(mut edit) = edits.next()? else {
            remove.execute(params![name, id])?;
            continue;
        };
        let base: Option<String> = read_base
            .query_row(params![name, id], |row| row.get(0))
            .optional()?;
        let mut row = base
            .as_deref()
            .map(serde_json::from_str::<Map<String, Value>>)
            .transpose()
            .map_err(data_error)?;
        loop {
            match edit
                .get_ref(0)?
                .as_str()
                .map_err(|_| Error::Database("Invalid queued mutation".into()))?
            {
                "PUT" => row.get_or_insert_with(Map::new).extend(parse_fields(edit)?),
                "PATCH" => {
                    if let Some(row) = &mut row {
                        row.extend(parse_fields(edit)?);
                    }
                }
                "DELETE" => row = None,
                _ => return Err(Error::Database("Invalid queued mutation".into())),
            }
            if let Some(next) = edits.next()? {
                edit = next;
            } else {
                break;
            }
        }
        let data = row
            .map(|value| serde_json::to_string(&value))
            .transpose()
            .map_err(data_error)?;
        update.execute(params![name, id, data])?;
    }
    Ok(())
}

fn parse_fields(row: &rusqlite::Row<'_>) -> crate::Result<Map<String, Value>> {
    let value = row.get_ref(1)?;
    let data = value
        .as_str()
        .map_err(|_| Error::Database("Invalid queued mutation".into()))?;
    serde_json::from_str(data).map_err(data_error)
}

fn data_error(error: serde_json::Error) -> Error {
    Error::Database(error.to_string())
}

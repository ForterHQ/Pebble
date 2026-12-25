use super::{Mutation, Replica, ReplicaError, Transport};
use crate::{
    service::{scoped_reply, ApiError},
    Error,
};
use ring::digest::{Context, SHA256};
use rusqlite::{params, Connection, OptionalExtension, Transaction};
use serde::{Deserialize, Serialize};
use serde_json::{json, Map, Value};
use std::{
    collections::HashMap,
    fs::{self, File},
    io::{Read, Seek, SeekFrom, Write},
    path::PathBuf,
};

pub(super) const SCHEMA: &str = "
CREATE VIEW IF NOT EXISTS _pebble_assets AS
 SELECT id,data FROM _pebble_replica_visible WHERE name='_pebble_assets';
CREATE TABLE IF NOT EXISTS _pebble_asset_local(
 id TEXT PRIMARY KEY, tx INTEGER NOT NULL, header TEXT NOT NULL, sent INTEGER NOT NULL DEFAULT 0,
 attempts INTEGER NOT NULL DEFAULT 0, last_error TEXT, state TEXT NOT NULL DEFAULT 'pending'
);
CREATE INDEX IF NOT EXISTS _pebble_asset_tx ON _pebble_asset_local(tx);
";

pub(super) type Tickets = HashMap<String, (std::time::Instant, String)>;

pub struct AssetInput {
    pub name: String,
    pub data: Option<Vec<u8>>,
    pub path: Option<String>,
}

#[derive(Serialize, Deserialize)]
struct Header {
    id: String,
    name: String,
    collection: String,
    record: String,
    field: String,
    size: u64,
    checksum: String,
    offset: u64,
}

fn directory(db: &Connection) -> crate::Result<PathBuf> {
    let path = db
        .path()
        .filter(|v| !v.is_empty())
        .ok_or_else(|| Error::Database("附件需要持久化的数据库".into()))?;
    Ok(PathBuf::from(format!("{path}.assets")))
}

fn io_error(e: std::io::Error) -> Error {
    Error::Database(format!("附件读写失败：{e}"))
}
fn invalid() -> Error {
    Error::InvalidArgument("附件参数无效".into())
}

fn is_id(id: &str) -> bool {
    id.len() == 35 && id.starts_with("pa_") && id[3..].bytes().all(|b| b.is_ascii_hexdigit())
}

// Only explicit native inputs can supply local paths. JSON rows and downloaded
// values can refer to an input index but can never open an arbitrary file.
pub(super) struct PreparedAsset {
    path: PathBuf,
    name: String,
    size: u64,
    checksum: String,
}

impl Drop for PreparedAsset {
    fn drop(&mut self) {
        let _ = fs::remove_file(&self.path);
    }
}

impl Replica {
    pub(super) async fn prepare_files(
        &self,
        inputs: Vec<AssetInput>,
        cancel: crate::CancellationToken,
    ) -> crate::Result<Vec<PreparedAsset>> {
        if inputs.is_empty() {
            return Ok(Vec::new());
        }
        let dir = self.db.sync_read(directory).await?;
        let account = self.account.clone();
        crate::runtime()
            .spawn_blocking(move || {
                fs::create_dir_all(&dir).map_err(io_error)?;
                inputs
                    .into_iter()
                    .map(|input| {
                        if input.name.is_empty()
                            || input.name.len() > 255
                            || input.name.contains(['/', '\\', '\r', '\n', '\0'])
                        {
                            return Err(invalid());
                        }
                        let mut source: Box<dyn Read + '_> = match (&input.data, &input.path) {
                            (Some(bytes), None) => Box::new(bytes.as_slice()),
                            (None, Some(path)) => Box::new(File::open(path).map_err(io_error)?),
                            _ => return Err(invalid()),
                        };
                        let path = dir.join(format!(".stage-{}", crate::new_record_id()?));
                        let mut file = File::create_new(&path).map_err(io_error)?;
                        let mut item = PreparedAsset {
                            path,
                            name: input.name,
                            size: 0,
                            checksum: String::new(),
                        };
                        let mut hasher = Context::new(&SHA256);
                        let mut size = 0;
                        let mut buffer = vec![0; 64 * 1024];
                        loop {
                            if account.is_cancelled() {
                                return Err(Error::AccountMismatch);
                            }
                            if cancel.is_cancelled() {
                                return Err(Error::Cancelled);
                            }
                            let n = source.read(&mut buffer).map_err(io_error)?;
                            if n == 0 {
                                break;
                            }
                            file.write_all(&buffer[..n]).map_err(io_error)?;
                            hasher.update(&buffer[..n]);
                            size += n as u64;
                        }
                        if size == 0 {
                            return Err(invalid());
                        }
                        file.sync_all().map_err(io_error)?;
                        let checksum = hasher
                            .finish()
                            .as_ref()
                            .iter()
                            .map(|b| format!("{b:02x}"))
                            .collect();
                        item.size = size;
                        item.checksum = checksum;
                        Ok(item)
                    })
                    .collect()
            })
            .await
            .map_err(|error| Error::Database(error.to_string()))?
    }
}

fn stage(
    tx: &Transaction<'_>,
    input: &PreparedAsset,
    collection: &str,
    record: &str,
    field: &str,
) -> crate::Result<String> {
    let id: String = tx.query_row("SELECT 'pa_'||lower(hex(randomblob(16)))", [], |r| r.get(0))?;
    fs::hard_link(&input.path, directory(tx)?.join(&id)).map_err(io_error)?;
    let header = Header {
        id: id.clone(),
        name: input.name.clone(),
        collection: collection.into(),
        record: record.into(),
        field: field.into(),
        size: input.size,
        checksum: input.checksum.clone(),
        offset: 0,
    };
    tx.execute(
        "INSERT INTO _pebble_asset_local(id,tx,header) VALUES(?,0,?)",
        params![id, serde_json::to_string(&header).map_err(|_| invalid())?],
    )?;
    Ok(id)
}

fn references(value: Option<&Value>, multiple: bool) -> crate::Result<Vec<String>> {
    match value {
        None | Some(Value::Null) => Ok(vec![]),
        Some(Value::String(s)) if s.is_empty() => Ok(vec![]),
        Some(Value::String(s)) if multiple => serde_json::from_str(s).map_err(|_| invalid()),
        Some(Value::String(s)) => Ok(vec![s.clone()]),
        Some(Value::Array(items)) if multiple => items
            .iter()
            .map(|v| v.as_str().map(String::from).ok_or_else(invalid))
            .collect(),
        _ => Err(invalid()),
    }
}

pub(super) fn resolve(
    tx: &Transaction<'_>,
    table: &super::Table,
    record: &str,
    previous: Option<&Map<String, Value>>,
    fields: &mut Map<String, Value>,
    inputs: &[PreparedAsset],
) -> crate::Result<Option<Box<serde_json::value::RawValue>>> {
    let mut edits = Map::new();
    for column in &table.columns {
        let multiple = match column.logical_type.as_deref() {
            Some("file") => false,
            Some("file_array") => true,
            _ => continue,
        };
        let Some(value) = fields.get_mut(&column.name) else {
            continue;
        };
        let old = references(previous.and_then(|row| row.get(&column.name)), multiple)?;
        let mut action = "replace";
        let mut ids = Vec::new();
        if value.is_object() {
            action = value["$file"].as_str().ok_or_else(invalid)?;
            if !multiple && action != "replace" {
                return Err(invalid());
            }
            if let Some(indexes) = value["inputs"].as_array() {
                for i in indexes {
                    let input = inputs
                        .get(i.as_u64().ok_or_else(invalid)? as usize)
                        .ok_or_else(invalid)?;
                    ids.push(stage(tx, input, &table.name, record, &column.name)?);
                }
            }
            if let Some(existing) = value["ids"].as_array() {
                for v in existing {
                    let id = v.as_str().ok_or_else(invalid)?;
                    if !old.iter().any(|x| x == id) {
                        return Err(invalid());
                    }
                    ids.push(id.to_owned());
                }
            }
        } else {
            ids = references(Some(value), multiple)?;
            if ids.iter().any(|id| !old.contains(id)) {
                return Err(invalid());
            }
        }
        let result = match action {
            "append" => old.iter().chain(&ids).cloned().collect(),
            "remove" => old.iter().filter(|id| !ids.contains(id)).cloned().collect(),
            "replace" => ids.clone(),
            _ => return Err(invalid()),
        };
        if (!multiple && result.len() > 1) || (result.is_empty() && column.required == Some(true)) {
            return Err(invalid());
        }
        edits.insert(
            column.name.clone(),
            json!({"action":action,"base":old,"ids":ids}),
        );
        *value = if multiple {
            json!(result)
        } else {
            json!(result.first())
        };
    }
    if edits.is_empty() {
        return Ok(None);
    }
    Ok(Some(
        serde_json::value::to_raw_value(&edits).map_err(|_| invalid())?,
    ))
}

// Run under the serialized SQLite writer after publication. A file that
// belongs to a pending or rejected transaction must survive account restarts.
pub(super) fn sweep(tx: &Transaction<'_>, orphans: bool) -> crate::Result<()> {
    let Some(path) = tx.path().filter(|p| !p.is_empty()) else {
        return Ok(());
    };
    let dir = PathBuf::from(format!("{path}.assets"));
    if !dir.is_dir() {
        return Ok(());
    }
    let mut query = tx.prepare(
        "SELECT id FROM _pebble_asset_local a WHERE state='confirmed'
        AND NOT EXISTS(SELECT 1 FROM _pebble_replica_outbox o WHERE o.id=a.tx)
        AND NOT EXISTS(SELECT 1 FROM _pebble_assets m WHERE m.id=a.id)",
    )?;
    for id in query.query_map([], |r| r.get::<_, String>(0))? {
        let id = id?;
        if !is_id(&id) {
            continue;
        }
        if fs::remove_file(dir.join(&id)).is_ok() || !dir.join(&id).exists() {
            tx.execute("DELETE FROM _pebble_asset_local WHERE id=?", [id])?;
        }
    }
    if orphans {
        for file in fs::read_dir(&dir).map_err(io_error)?.flatten() {
            let id = file.file_name().to_string_lossy().into_owned();
            if id.starts_with(".stage-")
                && file
                    .metadata()
                    .ok()
                    .and_then(|m| m.modified().ok())
                    .and_then(|t| t.elapsed().ok())
                    .is_some_and(|age| age.as_secs() > 86400)
            {
                let _ = fs::remove_file(file.path());
            }
            if is_id(&id)
                && !tx.query_row(
                    "SELECT EXISTS(SELECT 1 FROM _pebble_asset_local WHERE id=?)",
                    [id],
                    |r| r.get::<_, bool>(0),
                )?
            {
                let _ = fs::remove_file(file.path());
            }
        }
    }
    Ok(())
}

pub(super) enum AssetUpload {
    Ready,
    Cancelled,
    Unreadable(std::io::Error),
}

fn read_chunk(path: &std::path::Path, header: &Header, body: &mut Vec<u8>) -> std::io::Result<()> {
    let mut file = File::open(path)?;
    let count = (header.size - header.offset).min(1 << 20) as usize;
    file.seek(SeekFrom::Start(header.offset))?;
    let start = body.len();
    body.resize(start + count, 0);
    file.read_exact(&mut body[start..])
}

impl Replica {
    pub(super) async fn upload_assets(
        &self,
        transport: &Transport,
        tx_id: i64,
    ) -> Result<AssetUpload, ReplicaError> {
        let pending = self
            .db
            .sync_read(move |db| {
                let mut query = db.prepare(
                    "SELECT header FROM _pebble_asset_local
                 WHERE tx=? AND state IN ('pending','submitting') ORDER BY rowid",
                )?;
                let rows = query.query_map([tx_id], |r| r.get::<_, String>(0))?;
                Ok(rows.collect::<rusqlite::Result<Vec<_>>>()?)
            })
            .await?;
        for raw in pending {
            let mut header: Header = serde_json::from_str(&raw).map_err(|_| invalid())?;
            let path = self.db.sync_read(directory).await?.join(&header.id);
            let mut probe = true;
            while header.offset < header.size {
                self.ensure_account()?;
                let queued = self
                    .db
                    .sync_read(move |db| {
                        Ok(db.query_row(
                            "SELECT EXISTS(SELECT 1 FROM _pebble_replica_outbox WHERE id=?)",
                            [tx_id],
                            |r| r.get::<_, bool>(0),
                        )?)
                    })
                    .await?;
                if !queued {
                    return Ok(AssetUpload::Cancelled);
                }
                let mut body = serde_json::to_vec(&header).map_err(|_| invalid())?;
                body.push(b'\n');
                if !probe {
                    if let Err(error) = read_chunk(&path, &header, &mut body) {
                        return Ok(AssetUpload::Unreadable(error));
                    }
                }
                let (response, cancel) = transport
                    .client
                    .sync_request(&transport.epoch, "asset", body, None)
                    .await?;
                let raw = scoped_reply(response, &cancel).await?;
                #[derive(Deserialize)]
                struct Ack {
                    offset: u64,
                }
                let ack: Ack = serde_json::from_slice(&raw).map_err(|_| ApiError::Protocol)?;
                if ack.offset > header.size || (!probe && ack.offset == header.offset) {
                    return Err(ApiError::Protocol.into());
                }
                header.offset = ack.offset;
                probe = false;
                let id = header.id.clone();
                self.db
                    .sync_transaction(move |tx| {
                        tx.execute(
                            "UPDATE _pebble_asset_local SET sent=?,last_error=NULL WHERE id=?",
                            params![ack.offset as i64, id],
                        )?;
                        Ok(())
                    })
                    .await?;
            }
        }
        Ok(AssetUpload::Ready)
    }

    pub async fn asset_info(
        &self,
        transport: &Transport,
        ids: Vec<String>,
    ) -> Result<Vec<u8>, ReplicaError> {
        self.ensure_account()?;
        if self.owner != transport.owner || ids.iter().any(|id| !is_id(id)) {
            return Err(invalid().into());
        }
        let mut result = self
            .db
            .sync_read(move |db| {
                let mut items = Vec::new();
                for id in ids {
                    let remote: Option<String> = db
                        .query_row("SELECT data FROM _pebble_assets WHERE id=?", [&id], |r| {
                            r.get(0)
                        })
                        .optional()?;
                    let local: Option<(String, String)> = db
                        .query_row(
                            "SELECT header,state FROM _pebble_asset_local WHERE id=?",
                            [&id],
                            |r| Ok((r.get(0)?, r.get(1)?)),
                        )
                        .optional()?;
                    let mut item: Value = if let Some(data) = remote {
                        serde_json::from_str(&data).map_err(|_| invalid())?
                    } else if let Some((raw, state)) = local {
                        if state == "confirmed" || state == "failed" {
                            return Err(invalid());
                        }
                        let mut value: Value = serde_json::from_str(&raw).map_err(|_| invalid())?;
                        let file = directory(db)?.join(&id);
                        if !file.is_file() {
                            return Err(invalid());
                        }
                        value["url"] = json!(url::Url::from_file_path(file)
                            .map_err(|_| invalid())?
                            .as_str());
                        value
                    } else {
                        return Err(Error::InvalidArgument("附件已移除或不可用".into()));
                    };
                    item["id"] = json!(id);
                    items.push(item);
                }
                Ok(items)
            })
            .await?;
        let mut tickets = self.asset_tickets.lock().await;
        let now = std::time::Instant::now();
        tickets.retain(|_, (until, _)| *until > now);
        let private: Vec<&str> = result
            .iter()
            .filter(|v| v["protected"] == true)
            .filter_map(|v| v["id"].as_str())
            .filter(|id| !tickets.contains_key(*id))
            .collect();
        for batch in private.chunks(100) {
            let body = serde_json::to_vec(batch).map_err(|_| invalid())?;
            let (response, cancel) = transport
                .client
                .sync_request(&transport.epoch, "asset-urls", body, None)
                .await?;
            let bytes = scoped_reply(response, &cancel).await?;
            for (id, ticket) in serde_json::from_slice::<HashMap<String, String>>(&bytes)
                .map_err(|_| ApiError::Protocol)?
            {
                tickets.insert(id, (now + std::time::Duration::from_secs(90), ticket));
            }
        }
        for item in &mut result {
            if item["url"].is_null() {
                let id = item["id"].as_str().ok_or_else(invalid)?;
                let query = if item["protected"] == true {
                    tickets
                        .get(id)
                        .map(|(_, ticket)| ticket.as_str())
                        .ok_or(ApiError::Protocol)?
                } else {
                    ""
                };
                item["url"] = json!(transport.client.asset_url(id, query)?);
            }
        }
        self.ensure_account()?;
        serde_json::to_vec(&result).map_err(|_| ApiError::Protocol.into())
    }
}

// Collapse an unpublished insert followed by a delete. A transaction touching
// other rows, or one whose server response might be lost, must remain intact.
pub(super) fn cancel_unsubmitted_insert(
    tx: &Transaction<'_>,
    table: &str,
    row: &str,
) -> crate::Result<bool> {
    let mut query = tx.prepare(
        "SELECT o.id,o.payload,o.uploaded FROM _pebble_replica_outbox o
         JOIN _pebble_replica_edits e ON e.tx=o.id
         WHERE e.name=? AND e.id=? ORDER BY o.id",
    )?;
    let mut rows = query.query(params![table, row])?;
    let mut ids = Vec::new();
    while let Some(entry) = rows.next()? {
        let id: i64 = entry.get(0)?;
        let raw: Vec<u8> = entry.get(1)?;
        let upload: Value = serde_json::from_slice(&raw).map_err(|_| invalid())?;
        if tx.query_row("SELECT EXISTS(SELECT 1 FROM _pebble_dependencies WHERE parent=? AND tx NOT IN (SELECT tx FROM _pebble_replica_edits WHERE name=? AND id=?))",params![id,table,row],|r|r.get::<_,bool>(0))? {return Ok(false)}
        if entry.get::<_, bool>(2)? || upload["mutations"].as_array().is_none_or(|v| v.len() != 1) {
            return Ok(false);
        }
        let action = upload["mutations"][0]["action"].as_str();
        if ids.is_empty() {
            // Only cancel when the first upload is provably still local. All
            // following edits are blocked behind it by the outbox ordering.
            if action != Some("INSERT") || !tx.query_row(
                "SELECT EXISTS(SELECT 1 FROM _pebble_asset_local WHERE tx=? AND state='pending')",
                [id], |r| r.get::<_, bool>(0),
            )? {
                return Ok(false);
            }
        } else if !matches!(action, Some("UPDATE" | "PATCH" | "UPSERT")) {
            return Ok(false);
        }
        ids.push(id);
    }
    if ids.is_empty() {
        return Ok(false);
    }
    for id in ids {
        tx.execute(
            "INSERT OR REPLACE INTO _pebble_model_receipts VALUES(?,'cancelled')",
            [id],
        )?;
        tx.execute("DELETE FROM _pebble_asset_local WHERE tx=?", [id])?;
        tx.execute("DELETE FROM _pebble_replica_outbox WHERE id=?", [id])?;
    }
    Ok(true)
}

impl Replica {
    /// Returns local recovery paths only to the owning account.
    pub async fn asset_transfers(&self) -> Result<Vec<u8>, ReplicaError> {
        self.ensure_account()?;
        let result = self
            .db
            .sync_read(|db| {
                let mut query = db.prepare(
                    "SELECT tx,header,sent,state,attempts,last_error FROM _pebble_asset_local
                 WHERE state!='confirmed' ORDER BY tx,id",
                )?;
                let mut rows = query.query([])?;
                let mut transfers = Vec::new();
                while let Some(row) = rows.next()? {
                    let header: Header =
                        serde_json::from_str(&row.get::<_, String>(1)?).map_err(|_| invalid())?;
                    if !is_id(&header.id) {
                        return Err(invalid());
                    }
                    let path = directory(db)?.join(&header.id);
                    transfers.push(json!({
                        "transactionID": row.get::<_, i64>(0)?,
                        "assetID": header.id, "field": header.field,
                        "recordID": header.record, "collection": header.collection,
                        "name": header.name, "size": header.size,
                        "bytesSent": row.get::<_, i64>(2)?,
                        "state": row.get::<_, String>(3)?,
                        "attempts": row.get::<_, i64>(4)?,
                        "lastError": row.get::<_, Option<String>>(5)?,
                        "localURL": url::Url::from_file_path(path).map_err(|_| invalid())?.as_str()
                    }));
                }
                serde_json::to_vec(&transfers).map_err(|_| invalid())
            })
            .await?;
        self.ensure_account()?;
        Ok(result)
    }

    pub async fn resolve_failed_assets(&self, id: i64, retry: bool) -> Result<i64, ReplicaError> {
        self.resolve_failure(id, retry, false).await
    }

    /// 仅处理字段冲突，重新提交时基于当前可见版本建立新的字段前置条件。
    pub async fn resolve_model_conflict(
        &self,
        id: i64,
        keep_local: bool,
    ) -> Result<i64, ReplicaError> {
        self.resolve_failure(id, keep_local, true).await
    }

    async fn resolve_failure(
        &self,
        id: i64,
        retry: bool,
        conflict: bool,
    ) -> Result<i64, ReplicaError> {
        self.ensure_account()?;
        let client = self.client_id.clone();
        let account = self.account.clone();
        let next = self.db.tracked_sync_transaction(super::outbox::VISIBLE_CHANGES, move |tx| {
            if account.is_cancelled() {
                return Err(Error::AccountMismatch);
            }
            let payload: Vec<u8> = tx.query_row(
                "SELECT payload FROM _pebble_replica_upload_failures WHERE tx=?1
                 AND ((?2 AND code='FIELD_CONFLICT') OR (NOT ?2 AND EXISTS(
                   SELECT 1 FROM _pebble_asset_local WHERE tx=?1 AND state='failed')))",
                params![id, conflict], |r| r.get(0),
            ).optional()?.ok_or_else(invalid)?;
            let mut next = 0;
            if retry {
                #[derive(Deserialize)]
                struct Batch { mutations: Vec<Mutation> }
                let mut batch: Batch = serde_json::from_slice(&payload).map_err(|_| invalid())?;
                if conflict {
                    for mutation in &mut batch.mutations {
                        if mutation.preconditions.is_empty() { continue; }
                        let row = super::projection::visible_data(tx, &mutation.collection, &mutation.row_id)?
                            .ok_or_else(|| Error::InvalidArgument("记录已被删除或不可见".into()))?;
                        for (key, value) in &mut mutation.preconditions {
                            if mutation.merge_relations.contains(key) { continue; }
                            *value = row.get(key).cloned().unwrap_or(serde_json::Value::Null);
                        }
                        super::projection::wire_values(tx, &mutation.collection, &mut mutation.preconditions, mutation.action)?;
                    }
                }
                next = super::outbox::enqueue(tx, client, batch.mutations)?.0;
                tx.execute(
                    "UPDATE _pebble_asset_local SET tx=?,state='pending',last_error=NULL WHERE tx=?",
                    params![next, id],
                )?;
            } else {
                tx.execute("DELETE FROM _pebble_asset_local WHERE tx=?", [id])?;
            }
            tx.execute("INSERT OR REPLACE INTO _pebble_model_receipts VALUES(?,'cancelled')", [id])?;
            tx.execute("DELETE FROM _pebble_replica_upload_failures WHERE tx=?", [id])?;
            Ok(next)
        }).await?;
        if !retry {
            self.db.sync_transaction(|tx| sweep(tx, true)).await?
        }
        Ok(next)
    }
}

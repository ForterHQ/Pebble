use super::{outbox, Action, Counter, Mutation};
use crate::{Error, Result};
use rusqlite::{params, Connection, OpenFlags, OptionalExtension, Transaction};
use serde::{Deserialize, Serialize};
use serde_json::{value::RawValue, Value};
use std::{collections::BTreeMap, path::Path};

#[derive(Serialize)]
struct ImportedUpload<'a> {
    client_id: &'a str,
    transaction: Counter,
    mutations: &'a [ImportedMutation],
}

#[derive(Serialize)]
struct ImportedMutation {
    action: Action,
    collection: String,
    row_id: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    values: Option<BTreeMap<String, Box<RawValue>>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    previous: Option<Box<RawValue>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    metadata: Option<String>,
}

#[derive(Deserialize)]
struct OldTable {
    columns: Vec<OldColumn>,
}

#[derive(Deserialize)]
struct OldColumn {
    name: String,
    #[serde(default)]
    logical_type: String,
}

pub(super) fn import(tx: &Transaction<'_>, source: &Path, owner: &str) -> Result<Option<String>> {
    if !source
        .try_exists()
        .map_err(|error| Error::Database(error.to_string()))?
    {
        return Ok(None);
    }
    let mut old = Connection::open_with_flags(source, OpenFlags::SQLITE_OPEN_READ_ONLY)?;
    old.pragma_update(None, "query_only", true)?;
    old.pragma_update(None, "trusted_schema", false)?;
    let old = old.transaction()?;
    let (identity, client): (String, String) = old.query_row(
        "SELECT account,client_id FROM pebble_sync_identity WHERE id=1",
        [],
        |row| Ok((row.get(0)?, row.get(1)?)),
    )?;
    check_owner(&identity, owner)?;
    let (requested, target): (i64, i64) = old.query_row(
        "SELECT requested,target FROM pebble_sync_state WHERE id=1",
        [],
        |row| Ok((row.get(0)?, row.get(1)?)),
    )?;
    tx.execute(
        "INSERT INTO _pebble_replica_options VALUES('checkpoint_request',?)",
        [requested.max(target)],
    )?;
    if let Some(enabled) = old
        .query_row(
            "SELECT enabled FROM pebble_sync_sync_settings WHERE id=1",
            [],
            |row| row.get::<_, bool>(0),
        )
        .optional()?
    {
        tx.execute(
            "INSERT INTO _pebble_replica_options VALUES('sync_enabled',?)",
            [enabled],
        )?;
    }

    // Keep the previous published view readable offline until the first new
    // verified checkpoint. Pending writes are layered above these rows.
    let mut cached = old.prepare(
        "SELECT name,id,data FROM (
            SELECT object_type AS name,id,data,
            row_number() OVER (PARTITION BY object_type,id ORDER BY op_id DESC,bucket,subkey) AS rank
            FROM pebble_sync_visible_buckets
        ) WHERE rank=1",
    )?;
    let mut rows = cached.query([])?;
    let mut save = tx.prepare_cached("INSERT INTO _pebble_replica_visible VALUES (?,?,?)")?;
    while let Some(row) = rows.next()? {
        save.execute(params![
            row.get::<_, String>(0)?,
            row.get::<_, String>(1)?,
            row.get::<_, String>(2)?
        ])?;
    }
    tx.execute_batch(
        "INSERT INTO _pebble_replica_dirty SELECT name,id FROM _pebble_replica_visible",
    )?;

    let mut uploaded = old.prepare(
        "SELECT 0,c.kind,c.object_type,c.object_id,c.data,NULL,NULL,s.definition
         FROM pebble_sync_uploaded c LEFT JOIN pebble_sync_managed_schema s ON s.name=c.object_type
         ORDER BY c.id",
    )?;
    let edits = uploaded
        .query_map([], |row| Ok(read_mutation(row)))?
        .collect::<rusqlite::Result<Result<Vec<_>>>>()??;
    if !edits.is_empty() {
        // These edits already crossed the upload endpoint. Keep them ahead of any
        // unsent transactions and retire them only after a fresh write checkpoint.
        outbox::store_batch(tx, 0, &[], replica_edits(edits)?)?;
        tx.execute(
            "UPDATE _pebble_replica_outbox SET uploaded=1 WHERE id=0",
            [],
        )?;
    }
    let mut pending = old.prepare(
        "SELECT c.tx_id,c.kind,c.object_type,c.object_id,c.data,c.old_values,c.metadata,s.definition
         FROM pebble_sync_crud c LEFT JOIN pebble_sync_managed_schema s ON s.name=c.object_type
         ORDER BY c.tx_id,c.id",
    )?;
    let mut rows = pending.query([])?;
    let mut queued = Vec::new();
    let mut sequence = 0;
    while let Some(row) = rows.next()? {
        let id: i64 = row.get(0)?;
        if id != sequence {
            if !queued.is_empty() {
                store(tx, &client, sequence, std::mem::take(&mut queued))?;
            }
            sequence = id;
        }
        queued.push(read_mutation(row)?);
    }
    if !queued.is_empty() {
        store(tx, &client, sequence, queued)?;
    }

    let previous: i64 = old.query_row(
        "SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name='pebble_sync_transactions'),0)",
        [], |row| row.get(0),
    )?;
    let maximum = sequence.max(previous);
    if maximum > 0 {
        tx.execute(
            "UPDATE sqlite_sequence SET seq=MAX(seq,?) WHERE name='_pebble_replica_outbox'",
            [maximum],
        )?;
        tx.execute(
            "INSERT INTO sqlite_sequence SELECT '_pebble_replica_outbox',? WHERE NOT EXISTS
            (SELECT 1 FROM sqlite_sequence WHERE name='_pebble_replica_outbox')",
            [maximum],
        )?;
    }
    Ok(Some(client))
}

fn check_owner(legacy: &str, owner: &str) -> Result<()> {
    let [endpoint, environment, collection, user]: [String; 4] =
        serde_json::from_str(owner).map_err(json_error)?;
    let suffix = format!("|{environment}|{collection}:{user}");
    let source = legacy
        .strip_suffix(&suffix)
        .and_then(|url| url::Url::parse(url).ok());
    if source.is_none_or(|url| url.as_str().trim_end_matches('/') != endpoint.trim_end_matches('/'))
    {
        return Err(Error::AccountMismatch);
    }
    Ok(())
}

fn read_mutation(row: &rusqlite::Row<'_>) -> Result<ImportedMutation> {
    let action = match row.get::<_, String>(1)?.as_str() {
        "PUT" => Action::Put,
        "PATCH" => Action::Patch,
        "DELETE" => Action::Delete,
        _ => return Err(Error::UnsupportedFormat),
    };
    let values = if matches!(action, Action::Delete) {
        None
    } else {
        let mut values: BTreeMap<String, Box<RawValue>> =
            serde_json::from_str(&row.get::<_, String>(4)?).map_err(json_error)?;
        if let Some(definition) = row.get::<_, Option<String>>(7)? {
            let table: OldTable = serde_json::from_str(&definition).map_err(json_error)?;
            for field in table.columns {
                if !matches!(
                    field.logical_type.as_str(),
                    "enum_int_array" | "enum_text_array"
                ) {
                    continue;
                }
                if let Some(value) = values.get_mut(&field.name) {
                    if value.get() == "null" && matches!(action, Action::Put) {
                        *value = RawValue::from_string("[]".into()).map_err(json_error)?;
                    } else if let Ok(text) = serde_json::from_str::<String>(value.get()) {
                        if text.starts_with('[') {
                            if let Ok(parsed) = RawValue::from_string(text) {
                                *value = parsed;
                            }
                        }
                    }
                }
            }
        }
        Some(values)
    };
    Ok(ImportedMutation {
        action,
        collection: row.get(2)?,
        row_id: row.get(3)?,
        values,
        previous: row
            .get::<_, Option<String>>(5)?
            .map(RawValue::from_string)
            .transpose()
            .map_err(json_error)?,
        metadata: row.get(6)?,
    })
}

fn store(tx: &Transaction<'_>, client: &str, id: i64, wire: Vec<ImportedMutation>) -> Result<()> {
    let upload = ImportedUpload {
        client_id: client,
        transaction: Counter(id),
        mutations: &wire,
    };
    let payload = serde_json::to_vec(&upload).map_err(json_error)?;
    outbox::store_batch(tx, id, &payload, replica_edits(wire)?)
}

fn replica_edits(wire: Vec<ImportedMutation>) -> Result<Vec<Mutation>> {
    wire.into_iter()
        .map(|mutation| {
            let values = mutation
                .values
                .map(|values| {
                    values
                        .into_iter()
                        .map(|(key, raw)| {
                            serde_json::from_str::<Value>(raw.get())
                                .map(|value| (key, value))
                                .map_err(json_error)
                        })
                        .collect::<Result<_>>()
                })
                .transpose()?;
            Ok(Mutation {
                action: mutation.action,
                collection: mutation.collection,
                row_id: mutation.row_id,
                values,
                previous: mutation.previous,
                preconditions: Default::default(),
                merge_relations: Vec::new(),
                metadata: mutation.metadata,
            })
        })
        .collect()
}

fn json_error(error: serde_json::Error) -> Error {
    Error::Database(error.to_string())
}

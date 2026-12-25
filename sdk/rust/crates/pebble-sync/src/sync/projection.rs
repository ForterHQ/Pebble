use super::{Action, Counter, Mutation, Replica, ReplicaError};
use crate::{
    database::run_statements, CancellationToken, Error, Observation, Snapshot, SqlStatement,
};
use rusqlite::{params, Transaction};
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use std::collections::HashSet;

#[derive(Clone, Deserialize, Serialize)]
pub struct Schema {
    pub tables: Vec<Table>,
    #[serde(default)]
    pub indexes: Vec<Index>,
    #[serde(default, skip_serializing)]
    pub relations: std::sync::Arc<[crate::query::Relation]>,
}

#[derive(Clone, Deserialize, Serialize)]
pub struct Table {
    pub name: String,
    pub columns: Vec<Column>,
}

#[derive(Clone, Deserialize, Serialize)]
pub struct Column {
    pub name: String,
    #[serde(rename = "type")]
    pub data_type: ColumnType,
    pub logical_type: Option<String>,
    pub writable: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub required: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub default: Option<Value>,
}

#[derive(Clone, Deserialize, Serialize)]
pub struct Index {
    table: String,
    columns: Vec<String>,
}

#[derive(Deserialize, Serialize)]
#[serde(rename_all = "lowercase")]
#[derive(Clone, Copy)]
pub enum ColumnType {
    Text,
    Integer,
    Real,
    Json,
}

impl Schema {
    /// 只在打开客户端时展开一次关联，查询共享同一份字段列表。
    pub fn prepare(&mut self) -> crate::Result<()> {
        use crate::query::RelationColumn;
        self.validate()?;
        let mut names = HashSet::new();
        for relation in std::sync::Arc::make_mut(&mut self.relations) {
            validate_name(&relation.name)?;
            let source = self.tables.iter().find(|t| t.name == relation.source);
            let target = self.tables.iter().find(|t| t.name == relation.target);
            let valid = source.is_some_and(|table| {
                relation.field == "id" || table.columns.iter().any(|c| c.name == relation.field)
            });
            let key = (relation.source.clone(), relation.name.to_ascii_lowercase());
            let Some(target) = target.filter(|_| valid && names.insert(key)) else {
                return Err(Error::InvalidArgument(format!(
                    "关联定义无效或重复：{}.{}",
                    relation.source, relation.name
                )));
            };
            relation.target_columns = vec![RelationColumn {
                name: "id".into(),
                kind: "text".into(),
            }];
            relation
                .target_columns
                .extend(target.columns.iter().map(|column| {
                    let kind = match column.data_type {
                        ColumnType::Text
                            if column
                                .logical_type
                                .as_deref()
                                .is_some_and(|s| s.ends_with("_array")) =>
                        {
                            "json"
                        }
                        ColumnType::Text => "text",
                        ColumnType::Integer => "integer",
                        ColumnType::Real => "real",
                        ColumnType::Json => "json",
                    };
                    RelationColumn {
                        name: column.name.clone(),
                        kind: kind.into(),
                    }
                }));
        }
        Ok(())
    }

    pub fn validate(&self) -> crate::Result<()> {
        let mut names = HashSet::new();
        for table in &self.tables {
            validate_name(&table.name)?;
            if !names.insert(table.name.to_ascii_lowercase()) || table.columns.len() > 250 {
                return Err(Error::InvalidArgument(format!(
                    "同步表重复或字段过多：{}",
                    table.name
                )));
            }
            let mut fields = HashSet::from(["id".to_owned()]);
            for column in &table.columns {
                validate_name(&column.name)?;
                if !fields.insert(column.name.to_ascii_lowercase()) {
                    return Err(Error::InvalidArgument(format!(
                        "同步字段重复：{}.{}",
                        table.name, column.name
                    )));
                }
                let representation = match column.logical_type.as_deref() {
                    Some("enum_int" | "bool") => matches!(column.data_type, ColumnType::Integer),
                    Some(
                        "file" | "enum_text" | "enum_int_array" | "enum_text_array" | "date"
                        | "relation",
                    ) => matches!(column.data_type, ColumnType::Text),
                    Some("json" | "geo" | "relation_array" | "file_array") => {
                        matches!(column.data_type, ColumnType::Json)
                    }
                    _ => true,
                };
                if !representation {
                    return Err(Error::InvalidArgument(format!(
                        "同步字段存储类型不匹配：{}.{}",
                        table.name, column.name
                    )));
                }
            }
        }
        for index in &self.indexes {
            let table = self
                .tables
                .iter()
                .find(|table| table.name == index.table)
                .ok_or_else(|| Error::InvalidArgument(format!("索引表未声明：{}", index.table)))?;
            if index.columns.is_empty()
                || index.columns.iter().any(|field| {
                    field != "id" && !table.columns.iter().any(|column| column.name == *field)
                })
            {
                return Err(Error::InvalidArgument(format!(
                    "索引字段无效：{}",
                    index.table
                )));
            }
        }
        Ok(())
    }
}

fn column_expression(column: &Column) -> crate::Result<String> {
    let path = json_path(&column.name)?;
    Ok(match column.logical_type.as_deref() {
        Some("enum_int_array" | "enum_text_array" | "relation_array" | "file_array") => {
            format!("COALESCE(CAST(json_extract(data,'{path}') AS TEXT),'[]')")
        }
        _ => {
            let affinity = match column.data_type {
                ColumnType::Text | ColumnType::Json => "TEXT",
                ColumnType::Integer => "INTEGER",
                ColumnType::Real => "REAL",
            };
            format!("CAST(json_extract(data,'{path}') AS {affinity})")
        }
    })
}

fn index_ddl(schema: &Schema) -> crate::Result<Vec<(String, String)>> {
    let mut definitions = Vec::new();
    for (index, definition) in schema.indexes.iter().enumerate() {
        let table = schema
            .tables
            .iter()
            .find(|table| table.name == definition.table)
            .ok_or_else(|| Error::InvalidArgument("未知索引表".into()))?;
        let fields = definition
            .columns
            .iter()
            .map(|key| {
                if key == "id" {
                    Ok("id".to_owned())
                } else {
                    column_expression(
                        table
                            .columns
                            .iter()
                            .find(|column| &column.name == key)
                            .ok_or_else(|| Error::InvalidArgument("未知索引字段".into()))?,
                    )
                }
            })
            .collect::<crate::Result<Vec<_>>>()?
            .join(",");
        let name = format!("_pebble_index_read_{index}");
        let ddl = format!("CREATE INDEX {name} ON _pebble_replica_read(name,{fields})");
        definitions.push((name, ddl));
    }
    Ok(definitions)
}

impl Replica {
    /// Install typed read views over the last publication and the current offline edits.
    pub async fn configure_schema(&self, schema: Schema) -> Result<(), ReplicaError> {
        self.ensure_account()?;
        schema.validate()?;
        let indexes = index_ddl(&schema)?;
        let catalog =
            serde_json::to_string(&schema).map_err(|e| Error::InvalidArgument(e.to_string()))?;
        let mut names = HashSet::new();
        let views = schema
            .tables
            .into_iter()
            .map(|table| {
                validate_name(&table.name)?;
                if !names.insert(table.name.to_ascii_lowercase()) {
                    return Err(Error::InvalidArgument("Duplicate collection".into()));
                }
                let mut columns = HashSet::from(["id".to_owned()]);
                let mut fields = String::from("id");
                let mut json_columns = Vec::new();
                let mut enum_arrays = Vec::new();
                let mut new_columns = Vec::new();
                let mut updated_columns = Vec::new();
                if table.columns.len() > 250 {
                    return Err(Error::InvalidArgument(
                        "A collection can project up to 250 fields".into(),
                    ));
                }
                for column in table.columns {
                    if !columns.insert(column.name.to_ascii_lowercase()) {
                        return Err(Error::InvalidArgument("Duplicate projection column".into()));
                    }
                    let enum_array = matches!(
                        column.logical_type.as_deref(),
                        Some("enum_int_array" | "enum_text_array")
                    );
                    if enum_array {
                        enum_arrays.push(column.name.clone());
                    } else if matches!(column.data_type, ColumnType::Json) {
                        json_columns.push(column.name.clone());
                    }
                    let expression = column_expression(&column)?;
                    fields.push_str(&format!(", {expression} AS \"{}\"", column.name));
                    let name = column.name;
                    let new_value = if enum_array {
                        format!("json(COALESCE(NEW.\"{name}\",'[]'))")
                    } else {
                        match column.data_type {
                            ColumnType::Json => format!("json(NEW.\"{name}\")"),
                            _ => format!("NEW.\"{name}\""),
                        }
                    };
                    new_columns.push(format!("'{name}',{new_value}"));
                    updated_columns.push(format!(
                        "SELECT '{name}' AS field,json_quote({new_value}) AS raw
                                                   WHERE OLD.\"{name}\" IS NOT NEW.\"{name}\""
                    ));
                }
                let name = table.name;
                let source = visible_rows(&format!("'{name}'"));
                let internal = format!("_pebble_projection_{name}");
                let mut sql = format!(
                    "CREATE VIEW \"{internal}\" AS SELECT {fields} FROM ({source});
                               CREATE VIEW \"{name}\" AS SELECT * FROM \"{internal}\";"
                );
                sql.push_str(&capture_triggers(&name, &new_columns, &updated_columns));
                Ok((name, internal, sql, json_columns, enum_arrays))
            })
            .collect::<crate::Result<Vec<_>>>()?;

        self.db
            .tracked_sync_transaction(super::outbox::VISIBLE_CHANGES, move |tx| {
                tx.execute_batch(SCHEMA)?;
                tx.execute("INSERT OR REPLACE INTO _pebble_projection_catalog VALUES(1,?)", [&catalog])?;
                let mut read_indexes = tx.prepare("SELECT name,sql FROM sqlite_schema WHERE type='index' AND name GLOB '_pebble_index_*'")?;
                let existing_indexes = read_indexes.query_map([], |row| Ok((row.get::<_, String>(0)?,row.get::<_, String>(1)?)))?
                    .collect::<rusqlite::Result<std::collections::HashMap<_, _>>>()?;
                drop(read_indexes);
                for (name, sql) in &existing_indexes {
                    if !indexes.iter().any(|(new_name, new_sql)| name == new_name && sql == new_sql) {
                        if !name.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'_') {
                            return Err(Error::InvalidArgument("索引名称无效".into()));
                        }
                        tx.execute_batch(&format!("DROP INDEX {name}"))?;
                    }
                }
                for (name, sql) in indexes {
                    if existing_indexes.get(&name) != Some(&sql) { tx.execute_batch(&sql)?; }
                }
                let mut read = tx.prepare("SELECT name,sql FROM _pebble_projection_schema")?;
                let existing = read
                    .query_map([], |row| {
                        Ok((row.get::<_, String>(0)?, row.get::<_, String>(1)?))
                    })?
                    .collect::<rusqlite::Result<std::collections::HashMap<_, _>>>()?;
                for name in existing.keys() {
                    if !views.iter().any(|(next, _, _, _, _)| next == name) {
                        validate_name(name)?;
                        tx.execute_batch(&format!(
                            "DROP VIEW \"{name}\"; DROP VIEW \"_pebble_projection_{name}\";"
                        ))?;
                        tx.execute("DELETE FROM _pebble_projection_schema WHERE name=?", [name])?;
                        tx.execute("DELETE FROM _pebble_projection_json WHERE name=?", [name])?;
                        tx.execute(
                            "DELETE FROM _pebble_projection_enum_arrays WHERE name=?",
                            [name],
                        )?;
                    }
                }
                for (name, internal, sql, json_columns, enum_arrays) in views {
                    if existing.get(&name) == Some(&sql) {
                        continue;
                    }
                    if existing.contains_key(&name) {
                        tx.execute_batch(&format!(
                            "DROP VIEW \"{name}\"; DROP VIEW \"{internal}\";"
                        ))?;
                    }
                    tx.execute_batch(&sql)?;
                    tx.execute(
                        "INSERT OR REPLACE INTO _pebble_projection_schema VALUES(?,?)",
                        params![name, sql],
                    )?;
                    tx.execute("DELETE FROM _pebble_projection_json WHERE name=?", [&name])?;
                    for field in json_columns {
                        tx.execute(
                            "INSERT INTO _pebble_projection_json VALUES(?,?)",
                            params![name, field],
                        )?;
                    }
                    tx.execute(
                        "DELETE FROM _pebble_projection_enum_arrays WHERE name=?",
                        [&name],
                    )?;
                    for field in enum_arrays {
                        tx.execute(
                            "INSERT INTO _pebble_projection_enum_arrays VALUES(?,?)",
                            params![name, field],
                        )?;
                    }
                }
                Ok(())
            })
            .await?;
        Ok(())
    }

    /// Run a parameterized SQL write batch and queue captured replica changes atomically.
    pub async fn write_sql(&self, statements: Vec<SqlStatement>) -> Result<Counter, ReplicaError> {
        self.ensure_account()?;
        crate::validate(&statements)?;
        let account = self.account.clone();
        let client = self.client_id.clone();
        Ok(self
            .db
            .tracked_sync_transaction(super::outbox::LOCAL_CHANGES, move |tx| {
                run_statements(
                    tx,
                    &statements,
                    false,
                    false,
                    &account,
                    &CancellationToken::new(),
                )?;
                let mutations = captured(tx)?;
                if mutations.is_empty() {
                    return Ok(Counter(0));
                }
                tx.execute("DELETE FROM _pebble_replica_capture", [])?;
                super::outbox::enqueue(tx, client, mutations)
            })
            .await?)
    }

    pub async fn write_rows(
        &self,
        steps: Vec<crate::query::Step>,
        cancel: CancellationToken,
    ) -> Result<(Counter, crate::WriteResult), ReplicaError> {
        self.write_asset_rows(steps, cancel, Vec::new()).await
    }

    pub async fn write_asset_rows(
        &self,
        steps: Vec<crate::query::Step>,
        cancel: CancellationToken,
        inputs: Vec<super::AssetInput>,
    ) -> Result<(Counter, crate::WriteResult), ReplicaError> {
        self.ensure_account()?;
        if steps.is_empty() {
            return Err(Error::InvalidArgument("事务不能为空".into()).into());
        }
        let account = self.account.clone();
        let client = self.client_id.clone();
        let inputs = self.prepare_files(inputs, cancel.clone()).await?;
        let has_sources = !inputs.is_empty();
        let result = self
            .db
            .tracked_sync_transaction(super::outbox::VISIBLE_CHANGES, move |tx| {
                let mut dependencies = std::collections::BTreeSet::new();
                let mut edits = Vec::new();
                let mut catalog = None;
                let mut results = Vec::new();
                for step in steps {
                    if account.is_cancelled() {
                        return Err(Error::AccountMismatch);
                    }
                    if cancel.is_cancelled() {
                        return Err(Error::Cancelled);
                    }
                    let read = |statement| -> crate::Result<crate::RowSet> {
                        let (mut rows, _) =
                            run_statements(tx, &[statement], true, false, &account, &cancel)?;
                        Ok(rows.remove(0))
                    };
                    let result = match step {
                        crate::query::Step::Sql(statement) => {
                            let (mut rows, _) =
                                run_statements(tx, &[statement], false, false, &account, &cancel)?;
                            let mut changes = captured(tx)?;
                            tx.execute("DELETE FROM _pebble_replica_capture", [])?;
                            for change in &mut changes {
                                change.action = match change.action {
                                    Action::Put => Action::Insert,
                                    Action::Patch => Action::Update,
                                    action => action,
                                };
                            }
                            edits.extend(changes);
                            rows.remove(0)
                        }
                        crate::query::Step::Query(query) if query.action == "select" => {
                            let cardinality = query.cardinality;
                            let rows = read(query.read()?)?;
                            if let Some(cardinality) = cardinality {
                                cardinality.check(rows.rows.len())?;
                            }
                            rows
                        }
                        crate::query::Step::Query(mut query) => {
                            query.require_write_shape()?;
                            let table = schema_fields(tx, &mut query, &mut catalog)?;
                            let action = match query.action.as_str() {
                                "insert" => Action::Insert,
                                "upsert" => Action::Upsert,
                                "update" => Action::Update,
                                _ => Action::Delete,
                            };
                            let rows = if matches!(action, Action::Insert | Action::Upsert) {
                                std::mem::take(&mut query.values)
                                    .into_iter()
                                    .map(|mut fields| {
                                        let id = query.record_id(&mut fields)?;
                                        Ok((id, fields))
                                    })
                                    .collect::<crate::Result<Vec<_>>>()?
                            } else {
                                read(query.target_ids()?)?
                                    .rows
                                    .into_iter()
                                    .map(|row| match &row[0] {
                                        crate::Value::Text(id) => Ok((
                                            id.clone(),
                                            query.values.first().cloned().unwrap_or_default(),
                                        )),
                                        _ => {
                                            Err(Error::InvalidArgument("记录 ID 必须是文本".into()))
                                        }
                                    })
                                    .collect::<crate::Result<Vec<_>>>()?
                            };
                            if let Some(cardinality) = query.cardinality {
                                cardinality.check(rows.len())?;
                            }
                            let ids = rows.iter().map(|(id, _)| id.clone()).collect::<Vec<_>>();
                            let deleted =
                                if matches!(action, Action::Delete) && query.columns.is_some() {
                                    Some(read(query.rows_for_ids(&ids)?)?)
                                } else {
                                    None
                                };
                            for (id, mut fields) in rows {
                                if account.is_cancelled() {
                                    return Err(Error::AccountMismatch);
                                }
                                if cancel.is_cancelled() {
                                    return Err(Error::Cancelled);
                                }
                                let mut previous = visible_data(tx, &query.table, &id)?;
                                if matches!(action, Action::Insert) && previous.is_some() {
                                    return Err(Error::InvalidArgument(format!(
                                        "{} 中记录 ID 已存在：{id}",
                                        query.table
                                    )));
                                }
                                apply_increments(&table, previous.as_ref(), &mut fields, &query.increments)?;
                                let mut preconditions = Map::new();
                                if query.model {
                                    collect_dependencies(&query, &fields, &mut dependencies);
                                    if matches!(action, Action::Update | Action::Delete) {
                                        if let Some(row) = previous.as_ref() {
                                            preconditions = guarded_fields(&table, row, &fields, action);
                                            wire_values(tx, &query.table, &mut preconditions, action)?;
                                        }
                                    }
                                }
                                let original = super::assets::resolve(
                                    tx,
                                    &table,
                                    &id,
                                    previous.as_ref(),
                                    &mut fields,
                                    &inputs,
                                )?;
                                let values = if matches!(action, Action::Delete) {
                                    previous = None;
                                    None
                                } else {
                                    previous.get_or_insert_with(Map::new).extend(fields.clone());
                                    Some(fields)
                                };
                                let encoded =
                                    previous.map(|value| Value::Object(value).to_string());
                                tx.execute(
                                    "INSERT INTO _pebble_replica_local(name,id,data) VALUES(?,?,?)
                                        ON CONFLICT(name,id) DO UPDATE SET data=excluded.data",
                                    params![query.table, id, encoded],
                                )?;
                                edits.push(Mutation {
                                    action,
                                    collection: query.table.clone(),
                                    row_id: id,
                                    values,
                                    previous: original,
                                    preconditions,
                                    merge_relations: query.merge_relations.clone(),
                                    metadata: None,
                                });
                            }
                            if let Some(deleted) = deleted {
                                deleted
                            } else if query.columns.is_some() {
                                read(query.rows_for_ids(&ids)?)?
                            } else {
                                crate::RowSet {
                                    columns: Vec::new(),
                                    rows: Vec::new(),
                                }
                            }
                        }
                    };
                    results.push(result);
                }
                if account.is_cancelled() {
                    return Err(Error::AccountMismatch);
                }
                if cancel.is_cancelled() {
                    return Err(Error::Cancelled);
                }
                let changed_rows = edits.len() as u64;
                let counter = if edits.is_empty() {
                    Counter(0)
                } else {
                    let id = super::outbox::enqueue(tx, client, edits)?;
                    for (name, row) in dependencies {
                        tx.execute("INSERT OR IGNORE INTO _pebble_dependencies
                            SELECT ?1, e.tx FROM _pebble_replica_edits e JOIN _pebble_replica_outbox o ON e.tx=o.id
                            WHERE e.name=?2 AND e.id=?3 AND e.action='PUT' AND e.tx<?1 AND o.uploaded=0",
                            params![id.0,name,row])?;
                    }
                    if !inputs.is_empty() {
                        tx.execute("UPDATE _pebble_asset_local SET tx=? WHERE tx=0", [id.0])?;
                    }
                    id
                };
                Ok((
                    counter,
                    crate::WriteResult {
                        changed_rows,
                        results,
                    },
                ))
            })
            .await;
        if (result.is_err() && has_sources) || matches!(&result, Ok((Counter(0), _))) {
            self.db
                .sync_transaction(|tx| super::assets::sweep(tx, true))
                .await?;
        }
        Ok(result?)
    }

    pub async fn query(&self, statements: Vec<SqlStatement>) -> Result<Snapshot, ReplicaError> {
        self.ensure_account()?;
        let rows = self
            .db
            .read_snapshot(statements, self.account.clone())
            .await?;
        self.ensure_account()?;
        Ok(rows)
    }

    pub fn watch(&self, statements: Vec<SqlStatement>) -> Result<Observation, ReplicaError> {
        self.ensure_account()?;
        Ok(self.db.watch(statements)?)
    }
}

fn apply_increments(
    table: &Table,
    previous: Option<&Map<String, Value>>,
    fields: &mut Map<String, Value>,
    increments: &Map<String, Value>,
) -> crate::Result<()> {
    for (name, delta) in increments {
        let column = table
            .columns
            .iter()
            .find(|c| {
                &c.name == name
                    && c.writable != Some(false)
                    && c.logical_type.is_none()
                    && matches!(c.data_type, ColumnType::Integer | ColumnType::Real)
            })
            .ok_or_else(|| Error::InvalidArgument(format!("无效的数值字段：{name}")))?;
        let current = previous
            .and_then(|v| v.get(name))
            .ok_or_else(|| Error::InvalidArgument(format!("数值字段为空：{name}")))?;
        let value = if matches!(column.data_type, ColumnType::Integer) {
            current
                .as_i64()
                .zip(delta.as_i64())
                .and_then(|(a, b)| a.checked_add(b))
                .map(Value::from)
        } else {
            current
                .as_f64()
                .zip(delta.as_f64())
                .map(|(a, b)| a + b)
                .filter(|x| x.is_finite())
                .map(Value::from)
        }
        .ok_or_else(|| Error::InvalidArgument(format!("增量无效或溢出：{name}")))?;
        fields.insert(name.clone(), value);
    }
    Ok(())
}

fn collect_dependencies(
    query: &crate::query::Query,
    fields: &Map<String, Value>,
    dependencies: &mut std::collections::BTreeSet<(String, String)>,
) {
    for relation in query
        .relations
        .iter()
        .filter(|rel| rel.source == query.table)
    {
        if let Some(value) = fields.get(&relation.field) {
            let links = value
                .as_array()
                .map(Vec::as_slice)
                .unwrap_or(std::slice::from_ref(value));
            for link in links.iter().filter_map(Value::as_str) {
                dependencies.insert((relation.target.clone(), link.to_owned()));
            }
        }
    }
}

fn guarded_fields(
    table: &Table,
    row: &Map<String, Value>,
    fields: &Map<String, Value>,
    action: Action,
) -> Map<String, Value> {
    let files = table
        .columns
        .iter()
        .filter(|c| matches!(c.logical_type.as_deref(), Some("file" | "file_array")))
        .map(|c| c.name.as_str())
        .collect::<Vec<_>>();
    let edited = if matches!(action, Action::Delete) {
        row
    } else {
        fields
    };
    let mut result = pebble_model::guard_fields(row, edited, &files);
    for column in &table.columns {
        if edited.contains_key(&column.name)
            && column.writable != Some(false)
            && !files.contains(&column.name.as_str())
        {
            result.entry(column.name.clone()).or_insert_with(|| {
                match column.logical_type.as_deref() {
                    Some("relation_array" | "enum_int_array" | "enum_text_array") => {
                        Value::Array(vec![])
                    }
                    _ => Value::Null,
                }
            });
        }
    }
    result.retain(|k, _| {
        table
            .columns
            .iter()
            .any(|c| c.name == *k && c.writable != Some(false))
    });
    result
}

pub(super) fn visible_data(
    tx: &Transaction<'_>,
    table: &str,
    id: &str,
) -> crate::Result<Option<Map<String, Value>>> {
    use rusqlite::OptionalExtension;
    let sql = format!("SELECT data FROM ({}) WHERE id=?2", visible_rows("?1"));
    let text: Option<String> = tx
        .prepare_cached(&sql)?
        .query_row(params![table, id], |r| r.get(0))
        .optional()?;
    text.map(|text| serde_json::from_str(&text).map_err(|error| Error::Database(error.to_string())))
        .transpose()
}

fn schema_fields(
    tx: &Transaction<'_>,
    query: &mut crate::query::Query,
    catalog: &mut Option<Schema>,
) -> crate::Result<Table> {
    crate::query::identifier(&query.table)?;
    if catalog.is_none() {
        let raw: String = tx.query_row(
            "SELECT schema FROM _pebble_projection_catalog WHERE singleton=1",
            [],
            |row| row.get(0),
        )?;
        *catalog = Some(serde_json::from_str(&raw).map_err(|e| Error::Database(e.to_string()))?);
    }
    let schema = catalog.as_ref().ok_or(Error::UnsupportedFormat)?;
    let table = schema
        .tables
        .iter()
        .find(|table| table.name == query.table)
        .ok_or_else(|| Error::InvalidArgument(format!("同步表未声明：{}", query.table)))?;
    if query.action == "insert" {
        for row in &mut query.values {
            for column in &table.columns {
                if let Some(default) = &column.default {
                    row.entry(column.name.clone())
                        .or_insert_with(|| default.clone());
                }
                if column.required == Some(true) && row.get(&column.name).is_none_or(Value::is_null)
                {
                    return Err(Error::InvalidArgument(format!(
                        "缺少必填字段：{}.{}",
                        table.name, column.name
                    )));
                }
            }
        }
    }
    for (field, value) in query.values.iter_mut().flat_map(|row| row.iter_mut()) {
        if field == "id" {
            continue;
        }
        let column = table
            .columns
            .iter()
            .find(|column| column.name == *field)
            .ok_or_else(|| {
                Error::InvalidArgument(format!("字段未声明：{}.{field}", query.table))
            })?;
        if column.writable == Some(false) || field == "_created_by" {
            return Err(Error::InvalidArgument(format!(
                "字段不允许写入：{}.{field}",
                query.table
            )));
        }
        if column.required == Some(true) && value.is_null() {
            return Err(Error::InvalidArgument(format!(
                "必填字段不能为空：{}.{field}",
                table.name
            )));
        }
        if matches!(column.logical_type.as_deref(), Some("file" | "file_array")) {
            continue;
        }
        let array = |value: &Value, valid: fn(&Value) -> bool| {
            value
                .as_array()
                .is_some_and(|values| values.iter().all(valid))
        };
        let valid = match column.logical_type.as_deref() {
            Some("enum_int_array") => array(value, |value| value.is_i64()),
            Some("enum_text_array" | "relation_array" | "file_array") => {
                array(value, |value| value.is_string())
            }
            _ if value.is_null() => true,
            Some("bool") => value.is_boolean(),
            Some("date") => value.as_str().is_some_and(|date| !date.is_empty()),
            _ => match column.data_type {
                ColumnType::Text => value.is_string(),
                ColumnType::Integer => value.is_i64(),
                ColumnType::Real => value.is_number(),
                ColumnType::Json => true,
            },
        };
        if !valid {
            return Err(Error::InvalidArgument(format!(
                "字段类型不匹配：{}.{field}",
                query.table
            )));
        }
        if matches!(column.data_type, ColumnType::Json)
            && !value.is_null()
            && !matches!(
                column.logical_type.as_deref(),
                Some("relation_array" | "file_array")
            )
        {
            *value = Value::String(value.to_string());
        }
    }
    Ok(table.clone())
}

pub(super) const SCHEMA: &str = "
    CREATE TABLE IF NOT EXISTS _pebble_projection_catalog (singleton INTEGER PRIMARY KEY CHECK(singleton=1), schema TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS _pebble_projection_schema (name TEXT PRIMARY KEY, sql TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS _pebble_projection_json (name TEXT NOT NULL, field TEXT NOT NULL, PRIMARY KEY(name,field)) WITHOUT ROWID;
    CREATE TABLE IF NOT EXISTS _pebble_projection_enum_arrays (name TEXT NOT NULL, field TEXT NOT NULL, PRIMARY KEY(name,field)) WITHOUT ROWID;
    CREATE TABLE IF NOT EXISTS _pebble_replica_capture (
        seq INTEGER PRIMARY KEY, name TEXT NOT NULL, id TEXT NOT NULL, action TEXT NOT NULL, data TEXT NOT NULL
    );";

fn capture_triggers(name: &str, columns: &[String], updated: &[String]) -> String {
    let insert = format!("json_object({})", columns.join(","));
    let patch = if updated.is_empty() {
        "'{}'".to_owned()
    } else {
        format!(
            "(SELECT json_group_object(field,json(raw)) FROM ({}))",
            updated.join(" UNION ALL ")
        )
    };
    // An extra local overlay makes earlier statements visible to the later
    // statements in this same transaction. Enqueue recomputes it at commit.
    format!(
        r#"CREATE TRIGGER "_pebble_capture_{name}_put" INSTEAD OF INSERT ON "{name}" BEGIN
            SELECT CASE WHEN NEW.id IS NULL OR NEW.id='' THEN RAISE(ABORT,'Record ID is required for SQL INSERT') END;
            SELECT CASE WHEN EXISTS(SELECT 1 FROM ({source}) WHERE id=NEW.id)
                THEN RAISE(ABORT,'Record ID already exists') END;
            INSERT INTO _pebble_replica_capture(name,id,action,data) VALUES('{name}',NEW.id,'PUT',{insert});
            INSERT INTO _pebble_replica_local VALUES('{name}',NEW.id,{insert})
                ON CONFLICT(name,id) DO UPDATE SET data=excluded.data;
         END;
         CREATE TRIGGER "_pebble_capture_{name}_patch" INSTEAD OF UPDATE ON "{name}" BEGIN
            SELECT CASE WHEN OLD.id IS NOT NEW.id THEN RAISE(ABORT,'Record ID cannot be changed') END;
            INSERT INTO _pebble_replica_capture(name,id,action,data)
                SELECT '{name}',OLD.id,'PATCH',patch FROM (SELECT {patch} AS patch) WHERE patch != '{{}}';
            INSERT INTO _pebble_replica_local
            SELECT '{name}',OLD.id,(SELECT json_group_object(key,json(raw)) FROM (
                SELECT key,visible.data -> fullkey AS raw FROM json_each(visible.data)
                WHERE key NOT IN (SELECT key FROM json_each(edit.data))
                UNION ALL SELECT key,edit.data -> fullkey FROM json_each(edit.data)))
            FROM (SELECT * FROM _pebble_replica_capture WHERE seq=last_insert_rowid()) edit
            JOIN ({source}) visible ON visible.id=OLD.id
            WHERE edit.action='PATCH' AND edit.name='{name}' AND edit.id=OLD.id AND {patch} != '{{}}'
            ON CONFLICT(name,id) DO UPDATE SET data=excluded.data;
         END;
         CREATE TRIGGER "_pebble_capture_{name}_delete" INSTEAD OF DELETE ON "{name}" BEGIN
            INSERT INTO _pebble_replica_capture(name,id,action,data) VALUES('{name}',OLD.id,'DELETE','{{}}');
            INSERT INTO _pebble_replica_local VALUES('{name}',OLD.id,NULL)
                ON CONFLICT(name,id) DO UPDATE SET data=NULL;
         END;"#,
        source = visible_rows(&format!("'{name}'"))
    )
}

fn captured(tx: &Transaction<'_>) -> crate::Result<Vec<Mutation>> {
    let mut query =
        tx.prepare("SELECT name,id,action,data FROM _pebble_replica_capture ORDER BY seq")?;
    let mut rows = query.query([])?;
    let mut result = Vec::new();
    while let Some(row) = rows.next()? {
        let action = match row
            .get_ref(2)?
            .as_str()
            .map_err(|error| Error::Database(error.to_string()))?
        {
            "PUT" => Action::Put,
            "PATCH" => Action::Patch,
            "DELETE" => Action::Delete,
            _ => return Err(Error::Database("Invalid captured mutation".into())),
        };
        let data = row.get::<_, String>(3)?;
        result.push(Mutation {
            collection: row.get(0)?,
            row_id: row.get(1)?,
            action,
            values: if matches!(action, Action::Delete) {
                None
            } else {
                Some(
                    serde_json::from_str(&data)
                        .map_err(|error| Error::Database(error.to_string()))?,
                )
            },
            previous: None,
            preconditions: Default::default(),
            merge_relations: Vec::new(),
            metadata: None,
        });
    }
    Ok(result)
}

pub(super) fn wire_values(
    tx: &Transaction<'_>,
    name: &str,
    values: &mut Map<String, Value>,
    action: Action,
) -> crate::Result<()> {
    let mut query = tx.prepare_cached("SELECT field FROM _pebble_projection_json WHERE name=?")?;
    let mut rows = query.query([name])?;
    while let Some(row) = rows.next()? {
        let field: String = row.get(0)?;
        if let Some(value) = values.get_mut(&field) {
            if !value.is_null()
                && !value.as_str().is_some_and(|text| {
                    serde_json::from_str::<&serde_json::value::RawValue>(text).is_ok()
                })
            {
                *value = Value::String(value.to_string());
            }
        }
    }
    let mut query =
        tx.prepare_cached("SELECT field FROM _pebble_projection_enum_arrays WHERE name=?")?;
    let mut rows = query.query([name])?;
    while let Some(row) = rows.next()? {
        let field: String = row.get(0)?;
        if let Some(value) = values.get_mut(&field) {
            if value.is_null() && matches!(action, Action::Put | Action::Insert | Action::Upsert) {
                *value = Value::Array(Vec::new());
            } else if let Some(text) = value.as_str() {
                *value = Value::Array(serde_json::from_str(text).map_err(|_| {
                    Error::InvalidArgument(format!("{name}.{field} requires a JSON array"))
                })?);
            }
        }
    }
    Ok(())
}

/// Maintain an indexed read projection as base and offline rows change in a transaction.
pub(super) fn install_read_projection(tx: &Transaction<'_>) -> crate::Result<()> {
    let installed: bool = tx.query_row(
        "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='_pebble_replica_read')",
        [],
        |row| row.get(0),
    )?;
    if installed {
        return Ok(());
    }
    tx.execute_batch(
        "CREATE TABLE _pebble_replica_read (
            name TEXT NOT NULL, id TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY(name,id)
         ) WITHOUT ROWID;
         INSERT INTO _pebble_replica_read
         SELECT name,id,data FROM _pebble_replica_local WHERE data IS NOT NULL
         UNION ALL
         SELECT base.name,base.id,base.data FROM _pebble_replica_visible AS base
         WHERE NOT EXISTS(SELECT 1 FROM _pebble_replica_local local WHERE local.name=base.name AND local.id=base.id);",
    )?;
    // Both source tables preserve their keys on update.
    let upsert = "ON CONFLICT(name,id) DO UPDATE SET data=excluded.data
                  WHERE excluded.data IS NOT _pebble_replica_read.data";
    for event in ["INSERT", "UPDATE"] {
        tx.execute_batch(&format!(
            "CREATE TRIGGER _pebble_read_visible_{event} AFTER {event} ON _pebble_replica_visible
             WHEN NOT EXISTS(SELECT 1 FROM _pebble_replica_local WHERE name=NEW.name AND id=NEW.id)
             BEGIN
                 INSERT INTO _pebble_replica_read(name,id,data) VALUES(NEW.name,NEW.id,NEW.data) {upsert};
             END;
             CREATE TRIGGER _pebble_read_local_{event} AFTER {event} ON _pebble_replica_local
             BEGIN
                 DELETE FROM _pebble_replica_read WHERE name=NEW.name AND id=NEW.id AND NEW.data IS NULL;
                 INSERT INTO _pebble_replica_read(name,id,data)
                     SELECT NEW.name,NEW.id,NEW.data WHERE NEW.data IS NOT NULL {upsert};
             END;"
        ))?;
    }
    tx.execute_batch(&format!(
        "CREATE TRIGGER _pebble_read_visible_DELETE AFTER DELETE ON _pebble_replica_visible
         WHEN NOT EXISTS(SELECT 1 FROM _pebble_replica_local WHERE name=OLD.name AND id=OLD.id)
         BEGIN
             DELETE FROM _pebble_replica_read WHERE name=OLD.name AND id=OLD.id;
         END;
         CREATE TRIGGER _pebble_read_local_DELETE AFTER DELETE ON _pebble_replica_local
         BEGIN
             DELETE FROM _pebble_replica_read WHERE name=OLD.name AND id=OLD.id
                 AND NOT EXISTS(SELECT 1 FROM _pebble_replica_visible WHERE name=OLD.name AND id=OLD.id);
             INSERT INTO _pebble_replica_read(name,id,data)
                 SELECT name,id,data FROM _pebble_replica_visible WHERE name=OLD.name AND id=OLD.id {upsert};
         END;"
    ))?;
    Ok(())
}

pub(super) fn visible_rows(collection: &str) -> String {
    format!("SELECT id,data FROM _pebble_replica_read WHERE name={collection}")
}

pub(super) fn json_path(field: &str) -> crate::Result<String> {
    validate_name(field)?;
    Ok(format!("$.\"{field}\""))
}

fn validate_name(name: &str) -> crate::Result<()> {
    if name.is_empty()
        || name.len() > 128
        || name.to_ascii_lowercase().starts_with("_pebble_")
        || !name
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || byte == b'_')
    {
        return Err(Error::InvalidArgument(
            "Invalid projection identifier".into(),
        ));
    }
    Ok(())
}

#[cfg(test)]
mod read_projection_tests {
    use super::*;
    use crate::query::Query;

    #[test]
    fn indexed_relation_pages_apply_overlay_and_replace_authorized_rows() -> crate::Result<()> {
        let mut connection = rusqlite::Connection::open_in_memory()?;
        let tx = connection.transaction()?;
        tx.execute_batch(super::super::outbox::SCHEMA)?;
        tx.execute_batch(
            "CREATE TABLE _pebble_replica_visible (
                 name TEXT NOT NULL,id TEXT NOT NULL,data TEXT NOT NULL,PRIMARY KEY(name,id)
             ) WITHOUT ROWID;
             INSERT INTO _pebble_replica_visible VALUES ('groups','g','{}');",
        )?;
        install_read_projection(&tx)?;
        tx.execute_batch(
            "CREATE VIEW groups AS SELECT id FROM _pebble_replica_read WHERE name='groups';
             CREATE VIEW members AS SELECT id FROM _pebble_replica_read WHERE name='members';
             CREATE VIEW edges AS SELECT id,
                 CAST(json_extract(data,'$.owner') AS TEXT) AS owner,
                 CAST(json_extract(data,'$.member') AS TEXT) AS member
               FROM _pebble_replica_read WHERE name='edges';
             CREATE INDEX edge_membership ON _pebble_replica_read(name,
                 CAST(json_extract(data,'$.owner') AS TEXT),CAST(json_extract(data,'$.member') AS TEXT),id);
             WITH RECURSIVE members(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM members WHERE n<10000)
             INSERT INTO _pebble_replica_visible SELECT 'members',printf('u%05d',n),'{}' FROM members;
             INSERT INTO _pebble_replica_visible
             SELECT 'edges',id,json_object('owner','g','member',id)
             FROM _pebble_replica_visible WHERE name='members';",
        )?;

        let plan: Query = serde_json::from_value(serde_json::json!({
            "table": "members",
            "action": "select",
            "columns": "id",
            "membership": {
                "owner_table": "groups", "owner_id": "g",
                "route": {"table":"edges","owner_field":"owner","target_field":"member"}
            },
            "relations": [
                {"name":"owner","source":"edges","field":"owner","target":"groups","array":false},
                {"name":"member","source":"edges","field":"member","target":"members","array":false}
            ],
            "filters":[{"op":"gt","field":"id","value":"u09900"}],
            "limit": 50
        }))
        .unwrap();
        let statement = plan.read()?;
        let parameters = ["g", "g", "u09900"];
        let mut explain = tx.prepare(&format!("EXPLAIN QUERY PLAN {}", statement.sql))?;
        let steps = explain
            .query_map(parameters, |row| row.get::<_, String>(3))?
            .collect::<rusqlite::Result<Vec<_>>>()?;
        assert!(steps.iter().any(|step| step.contains("edge_membership")));
        assert!(steps
            .iter()
            .all(|step| !step.contains("TEMP B-TREE") && !step.contains("SCAN")));
        let mut page = tx.prepare(&statement.sql)?;
        let mut first = || page.query_row(parameters, |row| row.get::<_, String>(0));
        assert_eq!(first()?, "u09901");

        tx.execute_batch(
            "INSERT INTO _pebble_replica_local VALUES ('edges','u09901',NULL);
             INSERT INTO _pebble_replica_local VALUES ('edges','u09902','{\"owner\":\"other\",\"member\":\"u09902\"}');",
        )?;
        assert_eq!(first()?, "u09903");

        tx.execute_batch(
            "DELETE FROM _pebble_replica_local WHERE name='edges' AND id='u09901';
             DELETE FROM _pebble_replica_visible WHERE name='members' AND id='u09901';",
        )?;
        assert_eq!(first()?, "u09903");
        tx.execute("DELETE FROM _pebble_replica_local", [])?;
        assert_eq!(first()?, "u09902");
        tx.execute(
            "DELETE FROM _pebble_replica_visible WHERE name='groups'",
            [],
        )?;
        assert!(matches!(first(), Err(rusqlite::Error::QueryReturnedNoRows)));
        Ok(())
    }
}

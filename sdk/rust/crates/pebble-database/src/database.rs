use crate::{
    observation::{Observation, ObservationLease, Revision, SharedObservation},
    runtime, validate, CancellationToken, Error, Result, RowSet, Snapshot, SqlStatement, Value,
    WatchKey, WriteResult,
};
use rusqlite::{
    fallible_iterator::FallibleIterator,
    hooks::{AuthAction, AuthContext, Authorization},
    types::{ToSql, ToSqlOutput, ValueRef},
    Batch, Connection, OpenFlags, TransactionBehavior,
};
use std::{
    collections::{HashMap, HashSet},
    fs,
    path::{Path, PathBuf},
    sync::{Arc, Mutex, OnceLock, Weak},
    time::Duration,
};
use tokio::sync::{watch, Semaphore};

const APPLICATION_ID: i64 = 0x5042_4c52;
const DATABASE_VERSION: i64 = 1;
const READERS: usize = 2;
const INTERNAL_PREFIX: &str = "_pebble_";

pub struct Database {
    state: Mutex<DatabaseState>,
    closed: CancellationToken,
}

struct DatabaseState {
    engine: Option<Arc<Engine>>,
    observations: Vec<Weak<ObservationLease>>,
}

pub(crate) struct Engine {
    owner: String,
    writer: Mutex<Connection>,
    readers: Mutex<Vec<Connection>>,
    write_slot: Arc<Semaphore>,
    read_slots: Arc<Semaphore>,
    sync_slot: Arc<Semaphore>,
    upload_slot: Arc<Semaphore>,
    pub(crate) revisions: watch::Sender<Arc<Revision>>,
    pub(crate) observations: Mutex<HashMap<WatchKey, Weak<SharedObservation>>>,
}

#[derive(Default)]
pub struct Access {
    pub(crate) tables: HashSet<String>,
    pub(crate) schema: bool,
}

impl Database {
    /// Opens a database exclusively using the Rust format for this owner.
    pub async fn open(path: PathBuf, owner: String) -> Result<Self> {
        Self::open_bound(path, owner, CancellationToken::new()).await
    }

    pub async fn open_bound(
        path: PathBuf,
        owner: String,
        closed: CancellationToken,
    ) -> Result<Self> {
        if owner.trim().is_empty() || !path.is_absolute() {
            return Err(Error::InvalidArgument(
                "absolute path and owner are required".into(),
            ));
        }
        let inner = runtime()
            .spawn_blocking(move || Engine::open(&path, &owner))
            .await
            .map_err(join_error)??;
        if closed.is_cancelled() {
            return Err(Error::Closed);
        }
        Ok(Self {
            state: Mutex::new(DatabaseState {
                engine: Some(inner),
                observations: Vec::new(),
            }),
            closed,
        })
    }

    pub fn close(&self) {
        self.closed.cancel();
        let mut state = self.state.lock().unwrap();
        for observation in state
            .observations
            .drain(..)
            .filter_map(|observation| observation.upgrade())
        {
            observation.cancel();
        }
        if let Some(engine) = state.engine.take() {
            runtime().spawn_blocking(move || drop(engine));
        }
    }

    fn engine(&self) -> Result<Arc<Engine>> {
        self.state
            .lock()
            .unwrap()
            .engine
            .clone()
            .ok_or(Error::Closed)
    }

    pub async fn query(
        &self,
        statement: SqlStatement,
        cancel: CancellationToken,
    ) -> Result<RowSet> {
        Ok(self.read_snapshot(vec![statement], cancel).await?.remove(0))
    }

    pub async fn read_snapshot(
        &self,
        statements: Vec<SqlStatement>,
        cancel: CancellationToken,
    ) -> Result<Snapshot> {
        validate(&statements)?;
        let (rows, _) = self
            .engine()?
            .read(statements.into(), false, self.closed.clone(), cancel)
            .await?;
        Ok(rows)
    }

    pub async fn write_transaction(
        &self,
        statements: Vec<SqlStatement>,
        cancel: CancellationToken,
    ) -> Result<WriteResult> {
        validate(&statements)?;
        let engine = self.engine()?;
        let closed = self.closed.clone();
        tokio::select! {
            biased;
            _ = closed.cancelled() => Err(Error::Closed),
            _ = cancel.cancelled() => Err(Error::Cancelled),
            slot = engine.write_slot.clone().acquire_owned() => {
                let slot = slot.expect("writer semaphore is open");
                let result = runtime().spawn_blocking({
                    let engine = engine.clone();
                    move || {
                        let _slot = slot;
                        engine.write(&statements, &closed, &cancel)
                    }
                }).await.map_err(join_error)?;
                result
            }
        }
    }

    pub async fn configure_local(&self, schema: crate::query::LocalSchema) -> Result<()> {
        let version = schema.version;
        let migrations = schema.migrations.clone();
        let statements = schema.statements()?;
        let signature = serde_json::to_string(&schema.tables)
            .map_err(|e| Error::InvalidArgument(e.to_string()))?;
        self.sync_transaction(move |tx| {
            use rusqlite::OptionalExtension;
            tx.execute_batch("CREATE TABLE IF NOT EXISTS _pebble_local_schema (
                singleton INTEGER PRIMARY KEY CHECK(singleton=1), version INTEGER NOT NULL, signature TEXT NOT NULL
            ) STRICT")?;
            let prior = tx.query_row("SELECT version,signature FROM _pebble_local_schema WHERE singleton=1", [],
                |row| Ok((row.get::<_, u32>(0)?, row.get::<_, String>(1)?))).optional()?;
            if let Some((old, old_signature)) = prior {
                if version < old {
                    return Err(Error::InvalidArgument("本地 Schema 版本不匹配，请提高版本并声明逐版迁移".into()));
                }
                if version == old {
                    if signature == old_signature { return Ok(()); }
                    let tables: Vec<crate::query::LocalTable> = serde_json::from_str(&old_signature)
                        .map_err(|_|Error::UnsupportedFormat)?;
                    schema.evolve(tx,&tables)?;
                }
                let token = CancellationToken::new();
                for next in (old + 1)..=version {
                    let steps = migrations.iter().find(|migration| migration.to == next)
                        .ok_or_else(|| Error::InvalidArgument(format!("缺少本地 Schema 到版本 {next} 的迁移")))?;
                    run_statements(tx, &steps.statements, false, false, &token, &token)?;
                }
            }
            for statement in statements { tx.execute(&statement.sql, [])?; }
            schema.install_relations(tx)?;
            tx.execute("INSERT OR REPLACE INTO _pebble_local_schema VALUES(1,?,?)", (version, signature))?;
            Ok(())
        }).await
    }

    pub async fn write_local_rows(
        &self,
        steps: Vec<crate::query::Step>,
        cancel: CancellationToken,
    ) -> Result<WriteResult> {
        if steps.is_empty() {
            return Err(Error::InvalidArgument("事务不能为空".into()));
        }
        let engine = self.engine()?;
        let closed = self.closed.clone();
        let slot = tokio::select! {
            biased;
            _ = closed.cancelled() => return Err(Error::Closed),
            _ = cancel.cancelled() => return Err(Error::Cancelled),
            result = engine.write_slot.clone().acquire_owned() => result.expect("writer semaphore is open"),
        };
        runtime()
            .spawn_blocking(move || {
                let _slot = slot;
                let mut db = engine.writer.lock().unwrap();
                let tx = db.transaction_with_behavior(TransactionBehavior::Immediate)?;
                let before = tx.total_changes();
                let mut results = Vec::with_capacity(steps.len());
                let mut access = Access::default();
                for step in steps {
                    let (statements, read_only, cardinality, hide) = match step {
                        crate::query::Step::Sql(statement) => (vec![statement], false, None, false),
                        crate::query::Step::Query(query) if query.action == "select" => {
                            let cardinality = query.cardinality;
                            (vec![query.read()?], true, cardinality, false)
                        }
                        crate::query::Step::Query(query) => {
                            let cardinality = query.cardinality;
                            let hide = query.columns.is_none();
                            (query.write()?, false, cardinality, hide)
                        }
                    };
                    let (groups, touched) =
                        run_statements(&tx, &statements, read_only, !read_only, &closed, &cancel)?;
                    access.tables.extend(touched.tables);
                    access.schema |= touched.schema;
                    let mut result = RowSet {
                        columns: Vec::new(),
                        rows: Vec::new(),
                    };
                    for group in groups {
                        result.columns = group.columns;
                        result.rows.extend(group.rows);
                    }
                    if let Some(cardinality) = cardinality {
                        cardinality.check(result.rows.len())?;
                    }
                    if hide {
                        result.columns.clear();
                        result.rows.clear();
                    }
                    results.push(result);
                }
                check_cancelled(&closed, &cancel)?;
                let changed_rows = tx.total_changes() - before;
                tx.commit()?;
                if changed_rows > 0 || access.schema {
                    engine
                        .revisions
                        .send_modify(|revision| Arc::make_mut(revision).apply(access));
                }
                Ok(WriteResult {
                    changed_rows,
                    results,
                })
            })
            .await
            .map_err(join_error)?
    }

    pub fn watch(&self, statements: Vec<SqlStatement>) -> Result<Observation> {
        validate(&statements)?;
        let mut state = self.state.lock().unwrap();
        let engine = state.engine.clone().ok_or(Error::Closed)?;
        if self.closed.is_cancelled() {
            return Err(Error::Closed);
        }
        let observation = Observation::new(engine, statements, self.closed.child_token());
        state.observations.retain(|lease| lease.strong_count() > 0);
        state.observations.push(observation.lease());
        Ok(observation)
    }

    pub async fn sync_transaction<T: Send + 'static>(
        &self,
        update: impl FnOnce(&rusqlite::Transaction<'_>) -> Result<T> + Send + 'static,
    ) -> Result<T> {
        self.tracked_sync_transaction(&[], update).await
    }

    pub async fn tracked_sync_transaction<T: Send + 'static>(
        &self,
        tables: &'static [&'static str],
        update: impl FnOnce(&rusqlite::Transaction<'_>) -> Result<T> + Send + 'static,
    ) -> Result<T> {
        let engine = self.engine()?;
        let closed = self.closed.clone();
        let slot = tokio::select! {
            biased;
            _ = closed.cancelled() => return Err(Error::Closed),
            slot = engine.write_slot.clone().acquire_owned() => slot.expect("writer semaphore is open"),
        };
        runtime()
            .spawn_blocking(move || {
                let _slot = slot;
                if closed.is_cancelled() {
                    return Err(Error::Closed);
                }
                let mut db = engine.writer.lock().unwrap();
                let before = db.total_changes();
                let tx = db.transaction_with_behavior(TransactionBehavior::Immediate)?;
                let result = update(&tx)?;
                if closed.is_cancelled() {
                    return Err(Error::Closed);
                }
                tx.commit()?;
                if !tables.is_empty() && db.total_changes() != before {
                    engine.revisions.send_modify(|revision| {
                        Arc::make_mut(revision).apply(Access {
                            tables: tables.iter().map(|table| (*table).to_owned()).collect(),
                            schema: false,
                        })
                    });
                }
                Ok(result)
            })
            .await
            .map_err(join_error)?
    }

    pub fn revisions(&self) -> Result<watch::Receiver<Arc<Revision>>> {
        Ok(self.engine()?.revisions.subscribe())
    }

    pub fn sync_slot(&self) -> Result<Arc<Semaphore>> {
        Ok(self.engine()?.sync_slot.clone())
    }

    pub fn upload_slot(&self) -> Result<Arc<Semaphore>> {
        Ok(self.engine()?.upload_slot.clone())
    }

    pub async fn sync_read<T: Send + 'static>(
        &self,
        read: impl FnOnce(&Connection) -> Result<T> + Send + 'static,
    ) -> Result<T> {
        let engine = self.engine()?;
        let closed = self.closed.clone();
        let slot = tokio::select! {
            biased;
            _ = closed.cancelled() => return Err(Error::Closed),
            slot = engine.read_slots.clone().acquire_owned() => slot.expect("reader semaphore is open"),
        };
        runtime()
            .spawn_blocking(move || {
                let _slot = slot;
                check_cancelled(&closed, &CancellationToken::new())?;
                let db = engine.readers.lock().unwrap().pop().expect("reader slot");
                let result = read(&db);
                engine.readers.lock().unwrap().push(db);
                result
            })
            .await
            .map_err(join_error)?
    }
}

impl Drop for Database {
    fn drop(&mut self) {
        self.close();
    }
}

impl Engine {
    fn open(path: &Path, owner: &str) -> Result<Arc<Self>> {
        static OPEN: OnceLock<Mutex<HashMap<PathBuf, Weak<Engine>>>> = OnceLock::new();
        let parent = path
            .parent()
            .ok_or_else(|| Error::InvalidArgument("database directory is required".into()))?;
        fs::create_dir_all(parent).map_err(io_error)?;
        let path = if path.exists() {
            path.canonicalize().map_err(io_error)?
        } else {
            parent.canonicalize().map_err(io_error)?.join(
                path.file_name().ok_or_else(|| {
                    Error::InvalidArgument("database filename is required".into())
                })?,
            )
        };
        let mut engines = OPEN.get_or_init(Mutex::default).lock().unwrap();
        if let Some(engine) = engines.get(&path).and_then(Weak::upgrade) {
            return if engine.owner == owner {
                Ok(engine)
            } else {
                Err(Error::AccountMismatch)
            };
        }
        engines.retain(|_, engine| engine.strong_count() > 0);
        let mut writer = Connection::open(&path)?;
        writer.busy_timeout(Duration::from_secs(3))?;
        configure_owner(&mut writer, owner)?;
        writer.pragma_update(None, "journal_mode", "WAL")?;
        writer.pragma_update(None, "foreign_keys", true)?;
        writer.pragma_update(None, "recursive_triggers", true)?;

        let readers = (0..READERS)
            .map(|_| {
                let reader = Connection::open_with_flags(
                    &path,
                    OpenFlags::SQLITE_OPEN_READ_ONLY | OpenFlags::SQLITE_OPEN_NO_MUTEX,
                )?;
                reader.busy_timeout(Duration::from_secs(3))?;
                reader.pragma_update(None, "query_only", true)?;
                Ok(reader)
            })
            .collect::<Result<Vec<_>>>()?;
        let engine = Arc::new(Self {
            owner: owner.into(),
            writer: Mutex::new(writer),
            readers: Mutex::new(readers),
            write_slot: Arc::new(Semaphore::new(1)),
            read_slots: Arc::new(Semaphore::new(READERS)),
            sync_slot: Arc::new(Semaphore::new(1)),
            upload_slot: Arc::new(Semaphore::new(1)),
            revisions: watch::channel(Arc::new(Revision::default())).0,
            observations: Mutex::default(),
        });
        engines.insert(path, Arc::downgrade(&engine));
        Ok(engine)
    }

    pub(crate) async fn read(
        self: &Arc<Self>,
        statements: Arc<[SqlStatement]>,
        observe: bool,
        closed: CancellationToken,
        cancel: CancellationToken,
    ) -> Result<(Snapshot, Access)> {
        tokio::select! {
            biased;
            _ = closed.cancelled() => Err(Error::Closed),
            _ = cancel.cancelled() => Err(Error::Cancelled),
            slot = self.read_slots.clone().acquire_owned() => {
                let slot = slot.expect("reader semaphore is open");
                let engine = self.clone();
                let result = runtime().spawn_blocking(move || {
                    let _slot = slot;
                    let mut db = engine.readers.lock().unwrap().pop().expect("reader slot");
                    let result = run_snapshot(&mut db, &statements, observe, &closed, &cancel);
                    engine.readers.lock().unwrap().push(db);
                    result
                }).await.map_err(join_error)?;
                result
            }
        }
    }

    fn write(
        &self,
        statements: &[SqlStatement],
        closed: &CancellationToken,
        cancel: &CancellationToken,
    ) -> Result<WriteResult> {
        check_cancelled(closed, cancel)?;
        let mut db = self.writer.lock().unwrap();
        let before = db.total_changes();
        let tx = db.transaction_with_behavior(TransactionBehavior::Immediate)?;
        let (results, access) = run_statements(&tx, statements, false, true, closed, cancel)?;
        let changed_rows = tx.total_changes() - before;
        check_cancelled(closed, cancel)?;
        tx.commit()?;
        if access.schema || !access.tables.is_empty() {
            self.revisions
                .send_modify(|revision| Arc::make_mut(revision).apply(access));
        }
        Ok(WriteResult {
            changed_rows,
            results,
        })
    }
}

fn configure_owner(db: &mut Connection, owner: &str) -> Result<()> {
    let tx = db.transaction_with_behavior(TransactionBehavior::Immediate)?;
    let application_id =
        tx.pragma_query_value(None, "application_id", |row| row.get::<_, i64>(0))?;
    if application_id == 0 {
        let existing = tx.query_row("SELECT EXISTS(SELECT 1 FROM sqlite_schema)", [], |row| {
            row.get::<_, bool>(0)
        })?;
        if existing {
            return Err(Error::UnsupportedFormat);
        }
        tx.execute_batch("CREATE TABLE _pebble_owner (owner TEXT NOT NULL)")?;
        tx.execute("INSERT INTO _pebble_owner VALUES (?)", [owner])?;
        tx.pragma_update(None, "application_id", APPLICATION_ID)?;
        tx.pragma_update(None, "user_version", DATABASE_VERSION)?;
    } else {
        let version = tx.pragma_query_value(None, "user_version", |row| row.get::<_, i64>(0))?;
        if application_id != APPLICATION_ID || version != DATABASE_VERSION {
            return Err(Error::UnsupportedFormat);
        }
        let existing: String =
            tx.query_row("SELECT owner FROM _pebble_owner", [], |row| row.get(0))?;
        if existing != owner {
            return Err(Error::AccountMismatch);
        }
    }
    tx.commit()?;
    Ok(())
}

fn run_snapshot(
    db: &mut Connection,
    statements: &[SqlStatement],
    observe: bool,
    closed: &CancellationToken,
    cancel: &CancellationToken,
) -> Result<(Snapshot, Access)> {
    check_cancelled(closed, cancel)?;
    let tx = db.transaction()?;
    let result = run_statements(&tx, statements, true, observe, closed, cancel)?;
    check_cancelled(closed, cancel)?;
    tx.commit()?;
    Ok(result)
}

pub fn run_statements(
    db: &Connection,
    statements: &[SqlStatement],
    read_only: bool,
    track: bool,
    closed: &CancellationToken,
    cancel: &CancellationToken,
) -> Result<(Snapshot, Access)> {
    let access = Arc::new(Mutex::new(Access::default()));
    let authorizer = access.clone();
    db.authorizer(Some(move |context: AuthContext<'_>| {
        use AuthAction::*;
        match context.action {
            // SQLite validates its own table after ALTER TABLE ADD COLUMN.
            Pragma {
                pragma_name: "quick_check",
                pragma_value: Some(table),
            } if !read_only && !internal_name(table) && authorizer.lock().unwrap().schema => {
                Authorization::Allow
            }
            Attach { .. }
            | Detach { .. }
            | Pragma { .. }
            | Transaction { .. }
            | Savepoint { .. }
            | CreateVtable { .. }
            | DropVtable { .. } => Authorization::Deny,
            Function { function_name } if function_name.eq_ignore_ascii_case("load_extension") => {
                Authorization::Deny
            }
            Read { table_name, .. }
                if matches!(table_name, "_pebble_replica_read")
                    && context
                        .accessor
                        .is_some_and(|view| view.starts_with("_pebble_projection_")) =>
            {
                if track {
                    authorizer
                        .lock()
                        .unwrap()
                        .tables
                        .insert(table_name.to_owned());
                }
                Authorization::Allow
            }
            Read { table_name, .. }
                if table_name.starts_with("_pebble_projection_") && context.accessor.is_some() =>
            {
                Authorization::Allow
            }
            Read { table_name, .. }
                if !read_only && replica_trigger_access(context.accessor, table_name, false) =>
            {
                Authorization::Allow
            }
            Read { table_name, .. } => track_table(&authorizer, table_name, read_only && track),
            Insert { table_name } | Update { table_name, .. } | Delete { table_name } => {
                if read_only {
                    Authorization::Deny
                } else if replica_trigger_access(context.accessor, table_name, true) {
                    Authorization::Allow
                } else {
                    track_table(&authorizer, table_name, true)
                }
            }
            Select | Function { .. } | Recursive => Authorization::Allow,
            _ if read_only || context.database_name == Some("temp") => Authorization::Deny,
            _ => {
                if internal_action(context.action) {
                    return Authorization::Deny;
                }
                authorizer.lock().unwrap().schema = true;
                Authorization::Allow
            }
        }
    }))?;
    let (closed_token, cancel_token) = (closed.clone(), cancel.clone());
    let progress = db.progress_handler(
        1_000,
        Some(move || closed_token.is_cancelled() || cancel_token.is_cancelled()),
    );
    let result = progress.map_err(Error::from).and_then(|_| {
        statements
            .iter()
            .map(|input| {
                check_cancelled(closed, cancel)?;
                let mut batch = Batch::new(db, &input.sql);
                let mut statement = batch
                    .next()?
                    .ok_or_else(|| Error::InvalidArgument("SQL statement is empty".into()))?;
                if batch.next()?.is_some() {
                    return Err(Error::InvalidArgument(
                        "use separate entries for multiple SQL statements".into(),
                    ));
                }
                let mut rows = statement.query(rusqlite::params_from_iter(&input.arguments))?;
                let mut result = Vec::new();
                while let Some(row) = rows.next()? {
                    result.push(
                        (0..row.as_ref().column_count())
                            .map(|index| match row.get_ref(index)? {
                                ValueRef::Null => Ok(Value::Null),
                                ValueRef::Integer(value) => Ok(Value::Integer(value)),
                                ValueRef::Real(value) => Ok(Value::Real(value)),
                                ValueRef::Text(value) => std::str::from_utf8(value)
                                    .map(|value| Value::Text(value.to_owned()))
                                    .map_err(|error| Error::Database(error.to_string())),
                                ValueRef::Blob(value) => Ok(Value::Blob(value.to_vec())),
                            })
                            .collect::<Result<Vec<_>>>()?,
                    );
                }
                // SQLite may recompile SELECT * on the first step after a schema change.
                drop(rows);
                let columns = statement
                    .column_names()
                    .into_iter()
                    .map(str::to_owned)
                    .collect();
                Ok(RowSet {
                    columns,
                    rows: result,
                })
            })
            .collect::<Result<Snapshot>>()
    });
    let progress_removed = db.progress_handler(0, None::<fn() -> bool>);
    let authorizer_removed = db.authorizer(None::<fn(AuthContext<'_>) -> Authorization>);
    progress_removed?;
    authorizer_removed?;
    check_cancelled(closed, cancel)?;
    let access = std::mem::take(&mut *access.lock().unwrap());
    Ok((result?, access))
}

fn internal_name(table: &str) -> bool {
    table
        .get(..INTERNAL_PREFIX.len())
        .is_some_and(|prefix| prefix.eq_ignore_ascii_case(INTERNAL_PREFIX))
}

fn internal_action(action: AuthAction<'_>) -> bool {
    use AuthAction::*;
    match action {
        CreateTable { table_name }
        | DropTable { table_name }
        | AlterTable { table_name, .. }
        | CreateIndex { table_name, .. }
        | DropIndex { table_name, .. } => internal_name(table_name),
        CreateTrigger {
            table_name,
            trigger_name,
        }
        | DropTrigger {
            table_name,
            trigger_name,
        } => internal_name(table_name) || internal_name(trigger_name),
        CreateView { view_name } | DropView { view_name } => internal_name(view_name),
        _ => false,
    }
}

fn replica_trigger_access(accessor: Option<&str>, table: &str, write: bool) -> bool {
    if accessor.is_some_and(|name| name.starts_with("_pebble_capture_")) {
        return matches!(table, "_pebble_replica_local" | "_pebble_replica_capture")
            || (!write && table == "_pebble_replica_read");
    }
    if matches!(
        accessor,
        Some(
            "_pebble_read_visible_INSERT"
                | "_pebble_read_visible_UPDATE"
                | "_pebble_read_visible_DELETE"
                | "_pebble_read_local_INSERT"
                | "_pebble_read_local_UPDATE"
                | "_pebble_read_local_DELETE"
        )
    ) {
        return table == "_pebble_replica_read"
            || (!write && matches!(table, "_pebble_replica_visible" | "_pebble_replica_local"));
    }
    false
}

fn track_table(access: &Mutex<Access>, table: &str, track: bool) -> Authorization {
    if internal_name(table) {
        return Authorization::Deny;
    }
    if track {
        access
            .lock()
            .unwrap()
            .tables
            .insert(table.to_ascii_lowercase());
    }
    Authorization::Allow
}

fn check_cancelled(closed: &CancellationToken, cancel: &CancellationToken) -> Result<()> {
    if closed.is_cancelled() {
        Err(Error::Closed)
    } else if cancel.is_cancelled() {
        Err(Error::Cancelled)
    } else {
        Ok(())
    }
}

fn join_error(error: tokio::task::JoinError) -> Error {
    Error::Database(error.to_string())
}

fn io_error(error: std::io::Error) -> Error {
    Error::Database(error.to_string())
}

impl ToSql for Value {
    fn to_sql(&self) -> rusqlite::Result<ToSqlOutput<'_>> {
        Ok(ToSqlOutput::Borrowed(match self {
            Self::Null => ValueRef::Null,
            Self::Integer(value) => ValueRef::Integer(*value),
            Self::Real(value) => ValueRef::Real(*value),
            Self::Text(value) => ValueRef::Text(value.as_bytes()),
            Self::Blob(value) => ValueRef::Blob(value),
        }))
    }
}

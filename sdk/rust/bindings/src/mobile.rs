use pebble::{CancellationToken, Database, Error, Observation};
use std::{path::PathBuf, sync::Arc};

#[derive(uniffi::Enum)]
pub enum SqlValue {
    Null,
    Integer { value: i64 },
    Real { value: f64 },
    Text { value: String },
    Blob { value: Vec<u8> },
}

#[derive(uniffi::Record)]
pub struct SqlStatement {
    pub sql: String,
    pub arguments: Vec<SqlValue>,
}

#[derive(uniffi::Record)]
pub struct SqlRowSet {
    pub columns: Vec<String>,
    pub rows: Vec<Vec<SqlValue>>,
}

#[derive(uniffi::Record)]
pub struct SqlWriteResult {
    pub changed_rows: u64,
    pub results: Vec<SqlRowSet>,
}

#[derive(uniffi::Error, Debug)]
pub enum LocalDatabaseError {
    InvalidArgument { reason: String },
    Database { reason: String },
    Cancelled,
    Closed,
    AccountMismatch,
    UnsupportedFormat,
}

impl std::fmt::Display for LocalDatabaseError {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::InvalidArgument { reason } | Self::Database { reason } => {
                formatter.write_str(reason)
            }
            Self::Cancelled => formatter.write_str("Operation cancelled"),
            Self::Closed => formatter.write_str("Database closed"),
            Self::AccountMismatch => {
                formatter.write_str("Database belongs to another account or environment")
            }
            Self::UnsupportedFormat => formatter.write_str("Unsupported database format"),
        }
    }
}

impl std::error::Error for LocalDatabaseError {}

impl From<Error> for LocalDatabaseError {
    fn from(error: Error) -> Self {
        match error {
            Error::InvalidArgument(reason) => Self::InvalidArgument { reason },
            Error::Database(reason) => Self::Database { reason },
            Error::Cancelled => Self::Cancelled,
            Error::Closed => Self::Closed,
            Error::AccountMismatch => Self::AccountMismatch,
            Error::UnsupportedFormat => Self::UnsupportedFormat,
        }
    }
}

#[derive(uniffi::Object)]
pub struct SqlCancellation {
    pub(crate) token: CancellationToken,
}

#[uniffi::export]
impl SqlCancellation {
    #[uniffi::constructor]
    pub fn new() -> Arc<Self> {
        Arc::new(Self {
            token: CancellationToken::new(),
        })
    }

    pub fn cancel(&self) {
        self.token.cancel();
    }
}

#[derive(uniffi::Object)]
pub struct LocalDatabaseHandle {
    pub(crate) database: Database,
}

impl LocalDatabaseHandle {
    pub(crate) async fn open_configured(
        path: String,
        owner: String,
        raw: Vec<u8>,
        stop: CancellationToken,
    ) -> Result<Arc<Self>, LocalDatabaseError> {
        let schema = serde_json::from_slice(&raw)
            .map_err(|error| Error::InvalidArgument(error.to_string()))?;
        let database = Database::open_bound(PathBuf::from(path), owner, stop).await?;
        database.configure_local(schema).await?;
        Ok(Arc::new(Self { database }))
    }
}

#[uniffi::export]
impl LocalDatabaseHandle {
    #[uniffi::constructor]
    pub async fn open(path: String, owner: String) -> Result<Arc<Self>, LocalDatabaseError> {
        let database = Database::open(PathBuf::from(path), owner).await?;
        Ok(Arc::new(Self { database }))
    }

    #[uniffi::constructor]
    pub async fn open_device(
        path: String,
        schema: Vec<u8>,
    ) -> Result<Arc<Self>, LocalDatabaseError> {
        Self::open_configured(path, "device".into(), schema, CancellationToken::new()).await
    }

    pub async fn write_rows(
        &self,
        steps: Vec<crate::service::mobile::DataStep>,
        cancel: Arc<SqlCancellation>,
    ) -> Result<SqlWriteResult, LocalDatabaseError> {
        let result = self
            .database
            .write_local_rows(
                crate::service::mobile::lower_steps(steps)?,
                cancel.token.clone(),
            )
            .await?;
        Ok(SqlWriteResult {
            changed_rows: result.changed_rows,
            results: lift(result.results),
        })
    }

    pub fn shutdown(&self) {
        self.database.close();
    }

    pub async fn query(
        &self,
        statement: SqlStatement,
        cancel: Arc<SqlCancellation>,
    ) -> Result<SqlRowSet, LocalDatabaseError> {
        Ok(self
            .database
            .query(statement.into(), cancel.token.clone())
            .await?
            .into())
    }

    pub async fn read_snapshot(
        &self,
        statements: Vec<SqlStatement>,
        cancel: Arc<SqlCancellation>,
    ) -> Result<Vec<SqlRowSet>, LocalDatabaseError> {
        let result = self
            .database
            .read_snapshot(lower(statements), cancel.token.clone())
            .await?;
        Ok(lift(result))
    }

    pub async fn write_transaction(
        &self,
        statements: Vec<SqlStatement>,
        cancel: Arc<SqlCancellation>,
    ) -> Result<SqlWriteResult, LocalDatabaseError> {
        let result = self
            .database
            .write_transaction(lower(statements), cancel.token.clone())
            .await?;
        Ok(SqlWriteResult {
            changed_rows: result.changed_rows,
            results: lift(result.results),
        })
    }

    pub fn watch_snapshot(
        &self,
        statements: Vec<SqlStatement>,
    ) -> Result<Arc<SqlObservation>, LocalDatabaseError> {
        Ok(Arc::new(SqlObservation {
            observation: self.database.watch(lower(statements))?,
            account: CancellationToken::new(),
        }))
    }
}

#[derive(uniffi::Object)]
pub struct SqlObservation {
    pub(crate) observation: Observation,
    pub(crate) account: CancellationToken,
}

#[uniffi::export]
impl SqlObservation {
    pub async fn next(&self) -> Result<Option<Vec<SqlRowSet>>, LocalDatabaseError> {
        tokio::select! {
            biased;
            _ = self.account.cancelled() => Ok(None),
            rows = self.observation.next() => Ok(rows?.map(|rows| lift(Arc::unwrap_or_clone(rows)))),
        }
    }

    pub fn cancel(&self) {
        self.observation.cancel();
    }
}

pub(crate) fn lower(statements: Vec<SqlStatement>) -> Vec<pebble::SqlStatement> {
    statements.into_iter().map(Into::into).collect()
}

pub(crate) fn lift(rows: pebble::Snapshot) -> Vec<SqlRowSet> {
    rows.into_iter().map(Into::into).collect()
}

impl From<SqlStatement> for pebble::SqlStatement {
    fn from(statement: SqlStatement) -> Self {
        Self {
            sql: statement.sql,
            arguments: statement.arguments.into_iter().map(Into::into).collect(),
        }
    }
}

impl From<SqlValue> for pebble::Value {
    fn from(value: SqlValue) -> Self {
        match value {
            SqlValue::Null => Self::Null,
            SqlValue::Integer { value } => Self::Integer(value),
            SqlValue::Real { value } => Self::Real(value),
            SqlValue::Text { value } => Self::Text(value),
            SqlValue::Blob { value } => Self::Blob(value),
        }
    }
}

impl From<pebble::RowSet> for SqlRowSet {
    fn from(rows: pebble::RowSet) -> Self {
        Self {
            columns: rows.columns,
            rows: rows
                .rows
                .into_iter()
                .map(|row| row.into_iter().map(Into::into).collect())
                .collect(),
        }
    }
}

impl From<pebble::Value> for SqlValue {
    fn from(value: pebble::Value) -> Self {
        match value {
            pebble::Value::Null => Self::Null,
            pebble::Value::Integer(value) => Self::Integer { value },
            pebble::Value::Real(value) => Self::Real { value },
            pebble::Value::Text(value) => Self::Text { value },
            pebble::Value::Blob(value) => Self::Blob { value },
        }
    }
}

#[uniffi::export]
pub fn compile_row_query(
    input: Vec<u8>,
    replica: Option<Arc<crate::PebbleReplica>>,
) -> Result<SqlStatement, LocalDatabaseError> {
    let mut plan: pebble::query::Query = serde_json::from_slice(&input)
        .map_err(|error| Error::InvalidArgument(error.to_string()))?;
    if let Some(replica) = replica {
        replica.sync.transport.bind_query(&mut plan);
    }
    let statement = plan.read()?;
    Ok(SqlStatement {
        sql: statement.sql,
        arguments: statement.arguments.into_iter().map(Into::into).collect(),
    })
}

#[uniffi::export]
pub fn compile_local_schema(input: Vec<u8>) -> Result<Vec<SqlStatement>, LocalDatabaseError> {
    let schema: pebble::query::LocalSchema = serde_json::from_slice(&input)
        .map_err(|error| Error::InvalidArgument(error.to_string()))?;
    Ok(schema
        .statements()?
        .into_iter()
        .map(|statement| SqlStatement {
            sql: statement.sql,
            arguments: Vec::new(),
        })
        .collect())
}

/// 创建离线可用的正式记录 ID。
#[uniffi::export]
pub fn model_record_id() -> Result<String, LocalDatabaseError> {
    Ok(pebble::new_record_id()?)
}

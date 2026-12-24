//! SQLite 数据库、查询编译与观察。
pub use pebble_core::runtime;
pub mod database;
pub mod observation;
pub mod query;

pub use database::Database;
pub use observation::Observation;

use std::hash::{Hash, Hasher};

pub use tokio_util::sync::CancellationToken;

#[derive(Clone, Debug, thiserror::Error)]
pub enum Error {
    #[error("invalid argument: {0}")]
    InvalidArgument(String),
    #[error("SQLite: {0}")]
    Database(String),
    #[error("operation cancelled")]
    Cancelled,
    #[error("database closed")]
    Closed,
    #[error("database belongs to another account or environment")]
    AccountMismatch,
    #[error("unsupported database format")]
    UnsupportedFormat,
}

impl From<rusqlite::Error> for Error {
    fn from(error: rusqlite::Error) -> Self {
        if error.sqlite_error_code() == Some(rusqlite::ErrorCode::OperationInterrupted) {
            Self::Cancelled
        } else {
            Self::Database(error.to_string())
        }
    }
}

pub type Result<T> = std::result::Result<T, Error>;

#[derive(Clone, Debug, PartialEq)]
pub enum Value {
    Null,
    Integer(i64),
    Real(f64),
    Text(String),
    Blob(Vec<u8>),
}

impl Hash for Value {
    fn hash<H: Hasher>(&self, hasher: &mut H) {
        std::mem::discriminant(self).hash(hasher);
        match self {
            Self::Null => {}
            Self::Integer(value) => value.hash(hasher),
            Self::Real(value) => (if *value == 0.0 { 0 } else { value.to_bits() }).hash(hasher),
            Self::Text(value) => value.hash(hasher),
            Self::Blob(value) => value.hash(hasher),
        }
    }
}

#[derive(Clone, Debug, Hash, PartialEq)]
pub struct SqlStatement {
    pub sql: String,
    pub arguments: Vec<Value>,
}

// Statements enter the engine only after non-finite float arguments are rejected.
#[derive(Clone, Debug, Hash, PartialEq)]
pub(crate) struct WatchKey(pub(crate) Vec<SqlStatement>);

impl Eq for WatchKey {}

#[derive(Clone, Debug, PartialEq)]
pub struct RowSet {
    pub columns: Vec<String>,
    pub rows: Vec<Vec<Value>>,
}

pub type Snapshot = Vec<RowSet>;

#[derive(Clone, Debug)]
pub struct WriteResult {
    pub changed_rows: u64,
    pub results: Snapshot,
}

pub fn validate(statements: &[SqlStatement]) -> Result<()> {
    if statements.is_empty() {
        return Err(Error::InvalidArgument(
            "at least one SQL statement is required".into(),
        ));
    }
    for (index, statement) in statements.iter().enumerate() {
        if statement.sql.trim().is_empty() {
            return Err(Error::InvalidArgument(format!(
                "statements[{index}].sql is empty"
            )));
        }
        for (argument, value) in statement.arguments.iter().enumerate() {
            if matches!(value, Value::Real(value) if !value.is_finite()) {
                return Err(Error::InvalidArgument(format!(
                    "statements[{index}].arguments[{argument}] must be a finite number"
                )));
            }
        }
    }
    Ok(())
}
pub fn new_record_id() -> Result<String> {
    use ring::rand::SecureRandom;
    let rng = ring::rand::SystemRandom::new();
    let alphabet = b"abcdefghijklmnopqrstuvwxyz0123456789";
    let mut bytes = [0_u8; 20];
    let mut result = String::with_capacity(15);
    while result.len() < 15 {
        rng.fill(&mut bytes)
            .map_err(|_| Error::Database("随机数生成失败".into()))?;
        result.extend(
            bytes
                .iter()
                .copied()
                .filter(|byte| *byte < 252)
                .take(15 - result.len())
                .map(|byte| alphabet[byte as usize % alphabet.len()] as char),
        );
    }
    Ok(result)
}

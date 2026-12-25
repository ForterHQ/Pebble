use serde::{Deserialize, Deserializer, Serialize, Serializer};
use serde_json::{value::RawValue, Map, Value};
use std::collections::BTreeMap;

/// The server serializes counters as decimal strings to preserve their 64-bit range.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, PartialOrd, Ord)]
pub struct Counter(pub i64);

impl Serialize for Counter {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.collect_str(&self.0)
    }
}

impl<'de> Deserialize<'de> for Counter {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let value = <&str>::deserialize(deserializer)?;
        value
            .parse::<i64>()
            .map(Self)
            .map_err(serde::de::Error::custom)
    }
}

#[derive(Clone, Debug, Serialize)]
pub struct Offset {
    pub partition: String,
    pub cursor: Counter,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct Subscription {
    pub stream: String,
    pub parameters: Option<Map<String, Value>>,
    pub override_priority: Option<u8>,
}

#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct Streams {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub include_defaults: Option<bool>,
    pub subscriptions: Vec<Subscription>,
}

#[derive(Clone, Debug, Default, Serialize)]
pub struct StreamRequest {
    pub client_id: String,
    pub partitions: Vec<Offset>,
    pub streams: Streams,
    #[serde(skip_serializing_if = "Map::is_empty")]
    pub parameters: Map<String, Value>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub app_metadata: BTreeMap<String, String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub only: Vec<String>,
}

#[derive(Clone, Copy, Debug, Deserialize)]
pub struct Target {
    pub revision: Counter,
    pub accepted_write: Option<Counter>,
}

impl Target {
    fn valid(self) -> bool {
        self.revision.0 >= 0 && self.accepted_write.is_none_or(|value| value.0 > 0)
    }
}

#[derive(Clone, Debug, Deserialize)]
pub struct Partition {
    pub partition: String,
    pub checksum: i32,
    pub operation_count: i64,
    pub priority: u8,
    #[serde(default, deserialize_with = "nullable_vec")]
    pub subscriptions: Vec<StreamReference>,
}

impl Partition {
    fn valid(&self) -> bool {
        !self.partition.is_empty() && self.operation_count >= 0 && self.priority <= 3
    }
}

#[derive(Clone, Debug, Deserialize)]
pub struct StreamReference {
    pub default: Option<usize>,
    pub sub: Option<usize>,
}

#[derive(Clone, Debug, Deserialize)]
pub struct StreamDescription {
    pub name: String,
    pub automatic: bool,
    #[serde(default, deserialize_with = "nullable_vec")]
    pub errors: Vec<StreamError>,
}

#[derive(Clone, Debug, Deserialize)]
pub struct StreamError {
    pub subscription_index: Option<usize>,
    pub message: String,
}

#[derive(Clone, Debug, Deserialize)]
pub struct Snapshot {
    #[serde(flatten)]
    pub target: Target,
    #[serde(default, deserialize_with = "nullable_vec")]
    pub partitions: Vec<Partition>,
    #[serde(default, deserialize_with = "nullable_vec")]
    pub streams: Vec<StreamDescription>,
}

#[derive(Clone, Debug, Deserialize)]
pub struct Delta {
    #[serde(flatten)]
    pub target: Target,
    #[serde(default, deserialize_with = "nullable_vec")]
    pub set_partitions: Vec<Partition>,
    #[serde(default, deserialize_with = "nullable_vec")]
    pub drop_partitions: Vec<String>,
}

#[derive(Clone, Debug, Deserialize)]
pub struct Partial {
    #[serde(flatten)]
    pub target: Target,
    pub priority: u8,
}

#[derive(Clone, Copy, Debug, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "UPPERCASE")]
pub enum Change {
    Put,
    Remove,
    Move,
    Clear,
}

#[derive(Clone, Debug, Deserialize)]
pub struct Operation {
    pub sequence: Counter,
    pub change: Change,
    #[serde(default)]
    pub table: String,
    #[serde(default)]
    pub row: String,
    #[serde(default)]
    pub source: String,
    #[serde(default)]
    pub values: String,
    pub checksum: u32,
}

#[derive(Clone, Debug, Deserialize)]
pub struct Changes {
    pub partition: String,
    #[serde(default, deserialize_with = "nullable_vec")]
    pub operations: Vec<Operation>,
    pub cursor: Counter,
    pub next_cursor: Counter,
    pub more: bool,
}

impl Changes {
    fn valid(&self) -> bool {
        if self.partition.is_empty() || self.cursor.0 < 0 {
            return false;
        }
        let mut previous = self.cursor;
        for op in &self.operations {
            if op.sequence <= previous {
                return false;
            }
            let valid = match op.change {
                Change::Put => !op.table.is_empty() && !op.values.is_empty(),
                Change::Remove => !op.table.is_empty(),
                Change::Move | Change::Clear => true,
            };
            if !valid {
                return false;
            }
            previous = op.sequence;
        }
        self.next_cursor == previous
    }
}

#[derive(Clone, Copy, Debug, Deserialize)]
pub struct Session {
    pub seconds: i64,
}

#[derive(Clone, Debug, Deserialize)]
#[serde(tag = "type", content = "body", rename_all = "snake_case")]
pub enum Frame {
    Snapshot(Snapshot),
    Delta(Delta),
    Changes(Changes),
    PublishPriority(Partial),
    Publish(Target),
    Session(Session),
}

impl Frame {
    pub(crate) fn valid(&self) -> bool {
        match self {
            Self::Snapshot(frame) => {
                frame.target.valid() && frame.partitions.iter().all(Partition::valid)
            }
            Self::Delta(frame) => {
                frame.target.valid() && frame.set_partitions.iter().all(Partition::valid)
            }
            Self::Changes(frame) => frame.valid(),
            Self::PublishPriority(frame) => frame.target.valid() && frame.priority <= 3,
            Self::Publish(frame) => frame.valid(),
            Self::Session(_) => true,
        }
    }
}

#[derive(Clone, Copy, Debug, Deserialize, Serialize)]
#[serde(rename_all = "UPPERCASE")]
pub enum Action {
    Put,
    Insert,
    Upsert,
    Update,
    Patch,
    Delete,
}

#[derive(Clone, Debug, Deserialize, Serialize)]
pub struct Mutation {
    pub action: Action,
    pub collection: String,
    pub row_id: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub values: Option<Map<String, Value>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub previous: Option<Box<RawValue>>,
    #[serde(default, skip_serializing_if = "Map::is_empty")]
    pub preconditions: Map<String, Value>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub merge_relations: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub metadata: Option<String>,
}

#[derive(Clone, Debug, Serialize)]
pub struct Upload {
    pub client_id: String,
    pub transaction: Counter,
    pub mutations: Vec<Mutation>,
}

#[derive(Serialize)]
pub(crate) struct CheckpointRequest<'a> {
    pub client_id: &'a str,
    pub request_number: Counter,
}

#[derive(Deserialize)]
pub(crate) struct CheckpointResponse {
    pub data: CheckpointAcceptance,
}

#[derive(Deserialize)]
pub(crate) struct CheckpointAcceptance {
    pub request_number: Counter,
}

fn nullable_vec<'de, D, T>(input: D) -> Result<Vec<T>, D::Error>
where
    D: Deserializer<'de>,
    T: Deserialize<'de>,
{
    Ok(Option::<Vec<T>>::deserialize(input)?.unwrap_or_default())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_go_counters_and_nullable_partitions() {
        let frame: Frame = serde_json::from_str(
            r#"{"type":"snapshot","body":{"revision":"9007199254740993","accepted_write":"2","partitions":null,"streams":[]}}"#,
        )
        .unwrap();
        assert!(frame.valid());
        let Frame::Snapshot(snapshot) = frame else {
            panic!("expected snapshot");
        };
        assert_eq!(snapshot.target.revision.0, 9_007_199_254_740_993);
        assert!(snapshot.partitions.is_empty());
    }

    #[test]
    fn rejects_skipped_cursors() {
        let frame: Frame = serde_json::from_str(
            r#"{"type":"changes","body":{"partition":"p","cursor":"3","next_cursor":"6","operations":[{"sequence":"4","change":"CLEAR","checksum":0}],"more":false}}"#,
        )
        .unwrap();
        assert!(!frame.valid());
    }
}

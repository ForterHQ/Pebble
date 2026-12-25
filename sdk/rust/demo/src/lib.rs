//! Business rules and offline state shared by the three Pebble demos.

mod invites;
mod planning;
mod snapshot;
pub use invites::{invite_code, invite_target_error, parse_invite, InviteRejection};
pub use planning::{next_occurrence, plan_reminders, ReminderAlert};
pub use snapshot::{Countdown, Reminder, Snapshot, Tag, Todo, Workspace, WorkspaceInvite};

use pebble_core::{
    service::ApiError,
    sync::{Action, Column, ColumnType, Mutation, Replica, ReplicaError, Schema, Table},
    Observation, SqlStatement,
};
use serde::Deserialize;
use serde_json::{json, Map, Value};
use std::sync::Arc;

type Result<T> = std::result::Result<T, ReplicaError>;

const TODOS: &str = "todos";
const TAGS: &str = "tags";
const COUNTDOWNS: &str = "countdowns";
const GROUPS: &str = "withday_groups";
const INVITES: &str = "withday_invites";
const REMINDERS: &str = "withday_reminders";

const TABLES: &[(&str, &[&str], &str)] = &[
    (
        TODOS,
        &[
            "title",
            "note",
            "status",
            "completed_at",
            "created",
            "tag_ids",
            "schedule_kind",
            "starts_at",
            "ends_at",
            "time_zone",
            "reminder",
            "status_at",
            "pinned_at",
            "archived_at",
            "group_id",
            "owner_id",
        ],
        "id",
    ),
    (TAGS, &["name", "color"], "lower(name),id"),
    (
        COUNTDOWNS,
        &[
            "title",
            "note",
            "target_date",
            "category",
            "color",
            "created",
            "calendar_type",
            "repeat_rule",
            "reminder",
            "pinned_at",
            "archived_at",
            "group_id",
            "owner_id",
        ],
        "target_date,id",
    ),
    (
        GROUPS,
        &["name", "detail", "dissolved_at", "owner_id"],
        "name,id",
    ),
    (
        INVITES,
        &[
            "group_id",
            "invited_user_id",
            "inviter_id",
            "group_name",
            "status",
        ],
        "id",
    ),
    (REMINDERS, &["record_id", "kind", "rule"], "id"),
];

#[derive(Deserialize)]
#[serde(
    tag = "kind",
    rename_all = "camelCase",
    rename_all_fields = "camelCase"
)]
pub enum DemoCommand {
    SaveTask {
        id: Option<String>,
        title: String,
        note: String,
        tag_ids: Vec<String>,
        schedule: DemoSchedule,
        group_id: String,
        default_reminder: bool,
    },
    SetTaskStatus {
        id: String,
        status: String,
    },
    SaveTag {
        id: Option<String>,
        name: String,
        color: String,
    },
    DeleteTag {
        id: String,
    },
    SaveCountdown {
        id: Option<String>,
        title: String,
        note: String,
        target_date: String,
        category: String,
        color: String,
        calendar: String,
        repeat: String,
        reminder: String,
        group_id: String,
        default_reminder: bool,
    },
    SaveGroup {
        id: Option<String>,
        name: String,
        detail: String,
    },
    Invite {
        group_id: String,
        group_name: String,
        user_id: String,
    },
    RespondToInvite {
        id: String,
        status: String,
    },
    SetReminder {
        id: Option<String>,
        record_kind: String,
        record_id: String,
        rule: String,
    },
    Stamp {
        collection: String,
        id: String,
        field: String,
        enabled: bool,
    },
    Delete {
        collection: String,
        id: String,
    },
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DemoSchedule {
    pub kind: String,
    pub starts_at: String,
    pub ends_at: String,
    pub time_zone: String,
    pub reminder: String,
}

pub struct Demo {
    replica: Arc<Replica>,
    edits: tokio::sync::Mutex<()>,
}

pub struct DemoObservation {
    observation: Observation,
    account: pebble_core::CancellationToken,
}

impl Demo {
    pub async fn open(replica: Arc<Replica>) -> Result<Self> {
        replica
            .configure_schema(Schema {
                indexes: Vec::new(),
                relations: Default::default(),
                tables: TABLES
                    .iter()
                    .map(|&(name, columns, _)| Table {
                        name: name.into(),
                        columns: columns
                            .iter()
                            .map(|&name| Column {
                                name: name.into(),
                                data_type: if name == "tag_ids" {
                                    ColumnType::Json
                                } else {
                                    ColumnType::Text
                                },
                                logical_type: None,
                                writable: None,
                                required: None,
                                default: None,
                            })
                            .collect(),
                    })
                    .collect(),
            })
            .await?;
        Ok(Self {
            replica,
            edits: tokio::sync::Mutex::new(()),
        })
    }

    pub fn observe(&self) -> Result<DemoObservation> {
        Ok(DemoObservation {
            observation: self.replica.watch(snapshot_statements())?,
            account: self.replica.account_cancellation(),
        })
    }

    pub async fn invite_rejections(
        &self,
    ) -> Result<std::collections::BTreeMap<String, InviteRejection>> {
        self.replica
            .upload_failures(1000)
            .await
            .map(invites::rejections)
    }

    pub async fn snapshot(&self) -> Result<Snapshot> {
        Snapshot::read(&self.replica.query(snapshot_statements()).await?)
    }

    pub async fn execute(&self, command: DemoCommand) -> Result<Option<String>> {
        use DemoCommand::*;
        let _edit = self.edits.lock().await;
        let result = match command {
            SaveTask {
                id,
                title,
                note,
                mut tag_ids,
                schedule,
                group_id,
                default_reminder,
            } => {
                let mut fields = fields(json!({
                    "title": required_text(&title, "title")?, "note": note.trim(),
                    "schedule_kind": &schedule.kind, "starts_at": schedule.starts_at,
                    "ends_at": schedule.ends_at, "time_zone": schedule.time_zone,
                }));
                let rule = if schedule.kind == "none" {
                    String::new()
                } else {
                    schedule.reminder
                };
                if group_id.is_empty() || id.is_none() {
                    tag_ids.sort_unstable();
                    tag_ids.dedup();
                    if !group_id.is_empty() {
                        tag_ids.clear();
                    }
                    fields.insert("tag_ids".into(), json!(tag_ids));
                }
                if id.is_none() {
                    fields.extend(self.status_fields("open").await?);
                    fields.insert("group_id".into(), group_id.into());
                }
                self.save_with_reminder(TODOS, "task", id, fields, rule, default_reminder)
                    .await?
            }
            SetTaskStatus { id, status } => {
                self.save(TODOS, Some(id), self.status_fields(&status).await?)
                    .await?
            }
            SaveTag { id, name, color } => {
                self.save(
                    TAGS,
                    id,
                    fields(json!({
                        "name": required_text(&name, "name")?, "color": color,
                    })),
                )
                .await?
            }
            DeleteTag { id } => {
                self.replica
                    .delete_with_array_cleanup(TAGS.into(), id, TODOS.into(), "tag_ids".into())
                    .await?;
                return Ok(None);
            }
            SaveCountdown {
                id,
                title,
                note,
                target_date,
                category,
                color,
                calendar,
                repeat,
                reminder,
                group_id,
                default_reminder,
            } => {
                let mut fields = fields(json!({
                    "title": required_text(&title, "title")?, "note": note.trim(),
                    "target_date": required_text(&target_date, "targetDate")?,
                    "category": category, "color": color, "calendar_type": calendar, "repeat_rule": repeat,
                }));
                if id.is_none() {
                    fields.insert("group_id".into(), group_id.into());
                }
                self.save_with_reminder(
                    COUNTDOWNS,
                    "countdown",
                    id,
                    fields,
                    reminder,
                    default_reminder,
                )
                .await?
            }
            SaveGroup { id, name, detail } => {
                self.save(
                    GROUPS,
                    id,
                    fields(json!({
                        "name": required_text(&name, "name")?, "detail": detail.trim(),
                    })),
                )
                .await?
            }
            Invite {
                group_id,
                group_name,
                user_id,
            } => {
                let user_id = parse_invite(&user_id, false)
                    .ok_or_else(|| invalid("请输入有效的用户 ID。"))?;
                let snapshot = self.snapshot().await?;
                let own_id = self.replica.account_id();
                let existing = snapshot
                    .invites
                    .into_iter()
                    .filter(|item| item.group_id == group_id)
                    .collect::<Vec<_>>();
                if let Some(message) = invite_target_error(&user_id, own_id, &existing) {
                    return Err(invalid(message));
                }
                self.save(INVITES, None, fields(json!({
                    "group_id": group_id, "group_name": group_name, "invited_user_id": user_id, "status": "pending",
                }))).await?
            }
            RespondToInvite { id, status } => {
                if !matches!(
                    status.as_str(),
                    "accepted" | "declined" | "revoked" | "rejected" | "cancelled" | "left"
                ) {
                    return Err(invalid("Invalid invitation status"));
                }
                self.save(INVITES, Some(id), fields(json!({"status": status})))
                    .await?
            }
            SetReminder {
                id,
                record_kind,
                record_id,
                rule,
            } => {
                if rule.is_empty() {
                    if let Some(id) = id {
                        self.delete(REMINDERS, id).await?;
                    }
                    return Ok(None);
                }
                let data = if id.is_some() {
                    json!({"rule": rule})
                } else {
                    json!({"kind": record_kind, "record_id": record_id, "rule": rule})
                };
                self.save(REMINDERS, id, fields(data)).await?
            }
            Stamp {
                collection,
                id,
                field,
                enabled,
            } => {
                if !matches!(field.as_str(), "pinned_at" | "archived_at" | "dissolved_at") {
                    return Err(invalid("Invalid timestamp field"));
                }
                self.save(
                    &collection,
                    Some(id),
                    Map::from_iter([(
                        field,
                        if enabled {
                            self.timestamp().await?
                        } else {
                            String::new()
                        }
                        .into(),
                    )]),
                )
                .await?
            }
            Delete { collection, id } => {
                self.delete(&collection, id).await?;
                return Ok(None);
            }
        };
        Ok(Some(result))
    }

    async fn status_fields(&self, status: &str) -> Result<Map<String, Value>> {
        if !matches!(status, "open" | "in_progress" | "completed" | "closed") {
            return Err(invalid("Invalid task status"));
        }
        let now = self.timestamp().await?;
        Ok(fields(json!({
            "status": status, "status_at": now, "completed_at": if status == "completed" { &now } else { "" },
        })))
    }

    async fn save_with_reminder(
        &self,
        collection: &str,
        kind: &str,
        id: Option<String>,
        mut values: Map<String, Value>,
        rule: String,
        default_reminder: bool,
    ) -> Result<String> {
        if default_reminder || id.is_none() {
            values.insert("reminder".into(), rule.into());
            return self.save(collection, id, values).await;
        }
        let id = id.expect("updating a shared record");
        let snapshot = self.replica.query(vec![SqlStatement {
            sql: "SELECT id FROM withday_reminders WHERE kind=? AND record_id=? ORDER BY id LIMIT 1".into(),
            arguments: vec![pebble_core::Value::Text(kind.into()), pebble_core::Value::Text(id.clone())],
        }]).await?;
        let existing = match snapshot[0].rows.first().and_then(|row| row.first()) {
            Some(pebble_core::Value::Text(value)) => Some(value.clone()),
            _ => None,
        };
        let mut mutations = vec![mutation(
            Action::Patch,
            collection,
            id.clone(),
            Some(values),
        )];
        match (existing, rule.is_empty()) {
            (Some(reminder), true) => {
                mutations.push(mutation(Action::Delete, REMINDERS, reminder, None))
            }
            (Some(reminder), false) => mutations.push(mutation(
                Action::Patch,
                REMINDERS,
                reminder,
                Some(fields(json!({"rule": rule}))),
            )),
            (None, false) => mutations.push(mutation(
                Action::Put,
                REMINDERS,
                Replica::new_record_id()?,
                Some(fields(json!({"kind": kind, "record_id": id, "rule": rule}))),
            )),
            (None, true) => {}
        }
        self.replica.write(mutations).await?;
        Ok(id)
    }

    async fn timestamp(&self) -> Result<String> {
        let stamp = self
            .replica
            .query(vec![SqlStatement {
                sql: "SELECT strftime('%Y-%m-%dT%H:%M:%SZ', 'now')".into(),
                arguments: vec![],
            }])
            .await?;
        match stamp
            .first()
            .and_then(|set| set.rows.first())
            .and_then(|row| row.first())
        {
            Some(pebble_core::Value::Text(value)) => Ok(value.clone()),
            _ => Err(ApiError::Protocol.into()),
        }
    }

    async fn save(
        &self,
        collection: &str,
        id: Option<String>,
        values: Map<String, Value>,
    ) -> Result<String> {
        let columns = table_columns(collection)?;
        if let Some(field) = values
            .keys()
            .find(|field| !columns.contains(&field.as_str()))
        {
            return Err(invalid(format!("Unknown field {collection}.{field}")));
        }
        let action = if id.is_some() {
            Action::Patch
        } else {
            Action::Put
        };
        self.replica
            .mutate(action, collection.into(), id, Some(values))
            .await
    }

    async fn delete(&self, collection: &str, id: String) -> Result<()> {
        table_columns(collection)?;
        self.replica
            .mutate(Action::Delete, collection.into(), Some(id), None)
            .await?;
        Ok(())
    }
}

impl DemoObservation {
    pub async fn next(&self) -> Result<Option<Snapshot>> {
        tokio::select! {
            biased;
            _ = self.account.cancelled() => Ok(None),
            next = self.observation.next() => next?.map(|rows| Snapshot::read(&rows)).transpose(),
        }
    }

    pub fn cancel(&self) {
        self.observation.cancel();
    }
}

fn mutation(
    action: Action,
    collection: &str,
    row_id: String,
    values: Option<Map<String, Value>>,
) -> Mutation {
    Mutation {
        action,
        collection: collection.into(),
        row_id,
        values,
        previous: None,
        preconditions: Default::default(),
            merge_relations: Vec::new(),
        metadata: None,
    }
}

fn snapshot_statements() -> Vec<SqlStatement> {
    TABLES
        .iter()
        .map(|(name, _, order)| SqlStatement {
            sql: format!("SELECT * FROM {name} ORDER BY {order}"),
            arguments: vec![],
        })
        .collect()
}

fn table_columns(name: &str) -> Result<&'static [&'static str]> {
    TABLES
        .iter()
        .find(|(table, _, _)| *table == name)
        .map(|(_, columns, _)| *columns)
        .ok_or_else(|| invalid(format!("Unknown collection {name}")))
}

fn fields(value: Value) -> Map<String, Value> {
    match value {
        Value::Object(fields) => fields,
        _ => unreachable!("object literal"),
    }
}

fn required_text<'a>(value: &'a str, name: &str) -> Result<&'a str> {
    let value = value.trim();
    if value.is_empty() {
        Err(invalid(format!("{name} is required")))
    } else {
        Ok(value)
    }
}

fn invalid(message: impl Into<String>) -> ReplicaError {
    ApiError::InvalidArgument(message.into()).into()
}

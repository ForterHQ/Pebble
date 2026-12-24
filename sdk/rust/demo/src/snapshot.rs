use crate::Result;
use pebble_core::{service::ApiError, RowSet, Value};
use serde::Serialize;
use std::collections::HashMap;

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Snapshot {
    pub todos: Vec<Todo>,
    pub tags: Vec<Tag>,
    pub countdowns: Vec<Countdown>,
    pub groups: Vec<Workspace>,
    pub invites: Vec<WorkspaceInvite>,
    pub reminders: Vec<Reminder>,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Todo {
    pub id: String,
    pub title: String,
    pub note: String,
    pub status: String,
    pub completed_at: String,
    pub created: String,
    pub tag_ids: Vec<String>,
    pub schedule_kind: String,
    pub starts_at: String,
    pub ends_at: String,
    pub time_zone: String,
    pub reminder: String,
    pub pinned_at: String,
    pub archived_at: String,
    pub status_at: String,
    pub group_id: String,
    pub owner_id: String,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Tag {
    pub id: String,
    pub name: String,
    pub color: String,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Countdown {
    pub id: String,
    pub title: String,
    pub note: String,
    pub target_date: String,
    pub category: String,
    pub color: String,
    pub calendar_type: String,
    pub repeat_rule: String,
    pub reminder: String,
    pub pinned_at: String,
    pub archived_at: String,
    pub group_id: String,
    pub owner_id: String,
    pub created: String,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Workspace {
    pub id: String,
    pub name: String,
    pub detail: String,
    pub owner_id: String,
    pub dissolved_at: String,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct WorkspaceInvite {
    pub id: String,
    pub group_id: String,
    pub user_id: String,
    pub inviter_id: String,
    pub group_name: String,
    pub status: String,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Reminder {
    pub id: String,
    pub record_id: String,
    pub kind: String,
    pub rule: String,
}

impl Snapshot {
    pub(crate) fn read(sets: &[RowSet]) -> Result<Self> {
        let [todos, tags, countdowns, groups, invites, reminders]: &[_; 6] =
            sets.try_into().map_err(|_| ApiError::Protocol)?;
        Ok(Self {
            todos: read(todos, |row| {
                Ok(Todo {
                    id: row.id()?,
                    title: row.text("title"),
                    note: row.text("note"),
                    status: row.or("status", "open"),
                    completed_at: row.text("completed_at"),
                    created: row.text("created"),
                    tag_ids: row
                        .get("tag_ids")
                        .filter(|value| !value.is_empty())
                        .map(serde_json::from_str)
                        .transpose()
                        .map_err(|_| ApiError::Protocol)?
                        .unwrap_or_default(),
                    schedule_kind: row.or("schedule_kind", "none"),
                    starts_at: row.text("starts_at"),
                    ends_at: row.text("ends_at"),
                    time_zone: row.text("time_zone"),
                    reminder: row.text("reminder"),
                    pinned_at: row.text("pinned_at"),
                    archived_at: row.text("archived_at"),
                    status_at: row.text("status_at"),
                    group_id: row.text("group_id"),
                    owner_id: row.text("owner_id"),
                })
            })?,
            tags: read(tags, |row| {
                Ok(Tag {
                    id: row.id()?,
                    name: row.text("name"),
                    color: row.or("color", "blue"),
                })
            })?,
            countdowns: read(countdowns, |row| {
                Ok(Countdown {
                    id: row.id()?,
                    title: row.text("title"),
                    note: row.text("note"),
                    target_date: row.text("target_date"),
                    category: row.or("category", "生活"),
                    color: row.or("color", "blue"),
                    calendar_type: row.or("calendar_type", "gregorian"),
                    repeat_rule: row.or("repeat_rule", "none"),
                    reminder: row.text("reminder"),
                    pinned_at: row.text("pinned_at"),
                    archived_at: row.text("archived_at"),
                    group_id: row.text("group_id"),
                    owner_id: row.text("owner_id"),
                    created: row.text("created"),
                })
            })?,
            groups: read(groups, |row| {
                Ok(Workspace {
                    id: row.id()?,
                    name: row.text("name"),
                    detail: row.text("detail"),
                    owner_id: row.text("owner_id"),
                    dissolved_at: row.text("dissolved_at"),
                })
            })?,
            invites: read(invites, |row| {
                Ok(WorkspaceInvite {
                    id: row.id()?,
                    group_id: row.text("group_id"),
                    user_id: row.text("invited_user_id"),
                    inviter_id: row.text("inviter_id"),
                    group_name: row.text("group_name"),
                    status: row.text("status"),
                })
            })?,
            reminders: read(reminders, |row| {
                Ok(Reminder {
                    id: row.id()?,
                    record_id: row.text("record_id"),
                    kind: row.text("kind"),
                    rule: row.text("rule"),
                })
            })?,
        })
    }
}

fn read<T>(set: &RowSet, map: impl Fn(Row<'_>) -> Result<T>) -> Result<Vec<T>> {
    let columns: HashMap<_, _> = set
        .columns
        .iter()
        .map(String::as_str)
        .enumerate()
        .map(|(index, name)| (name, index))
        .collect();
    set.rows
        .iter()
        .map(|values| {
            map(Row {
                columns: &columns,
                values,
            })
        })
        .collect()
}

struct Row<'a> {
    columns: &'a HashMap<&'a str, usize>,
    values: &'a [Value],
}

impl<'a> Row<'a> {
    fn get(&self, name: &str) -> Option<&'a str> {
        match self.values.get(*self.columns.get(name)?)? {
            Value::Text(value) => Some(value),
            _ => None,
        }
    }

    fn id(&self) -> Result<String> {
        self.get("id")
            .map(str::to_owned)
            .ok_or_else(|| ApiError::Protocol.into())
    }

    fn text(&self, name: &str) -> String {
        self.or(name, "")
    }

    fn or(&self, name: &str, default: &str) -> String {
        self.get(name).unwrap_or(default).to_owned()
    }
}

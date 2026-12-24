use crate::WorkspaceInvite;
use pebble_core::sync::UploadFailure;
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;

const PREFIX: &str = "withday:invite:v1:";

pub fn invite_code(user_id: &str) -> String {
    format!("{PREFIX}{user_id}")
}

pub fn parse_invite(input: &str, scanned: bool) -> Option<String> {
    let input = input.trim();
    let id = match input.strip_prefix(PREFIX) {
        Some(id) => id,
        None if !scanned => input,
        None => return None,
    };
    (!id.is_empty()
        && id.len() <= 64
        && id
            .bytes()
            .all(|byte| byte.is_ascii_lowercase() || byte.is_ascii_digit()))
    .then(|| id.to_owned())
}

pub fn invite_target_error(
    id: &str,
    own_id: &str,
    invitations: &[WorkspaceInvite],
) -> Option<String> {
    let message = if id == own_id {
        "不能邀请自己。"
    } else if invitations
        .iter()
        .any(|item| item.user_id == id && item.status == "accepted")
    {
        "对方已经是这个分组的成员。"
    } else if invitations
        .iter()
        .any(|item| item.user_id == id && item.status == "pending")
    {
        "已有待确认的邀请，无需重复发送。"
    } else {
        return None;
    };
    Some(message.into())
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
pub struct InviteRejection {
    pub action: String,
    pub code: String,
    pub message: String,
    pub tx_id: i64,
    pub group_id: Option<String>,
    pub user_id: Option<String>,
}

pub(crate) fn rejections(failures: Vec<UploadFailure>) -> BTreeMap<String, InviteRejection> {
    #[derive(Deserialize)]
    struct Request {
        mutations: Vec<Edit>,
    }

    #[derive(Deserialize)]
    struct Edit {
        collection: String,
        row_id: String,
        action: String,
        values: Option<serde_json::Value>,
    }

    let mut rejected = BTreeMap::new();
    for failure in failures {
        let Ok(request) = serde_json::from_slice::<Request>(&failure.request_json) else {
            continue;
        };
        for edit in request
            .mutations
            .into_iter()
            .filter(|edit| edit.collection == crate::INVITES)
        {
            let entry = InviteRejection {
                action: edit.action,
                code: failure.code.clone(),
                message: failure.message.clone(),
                tx_id: failure.transaction.0,
                group_id: edit
                    .values
                    .as_ref()
                    .and_then(|value| value["group_id"].as_str())
                    .map(str::to_owned),
                user_id: edit
                    .values
                    .as_ref()
                    .and_then(|value| value["invited_user_id"].as_str())
                    .map(str::to_owned),
            };
            match rejected.entry(edit.row_id) {
                std::collections::btree_map::Entry::Vacant(slot) => {
                    slot.insert(entry);
                }
                std::collections::btree_map::Entry::Occupied(mut slot)
                    if slot.get().tx_id < entry.tx_id =>
                {
                    slot.insert(entry);
                }
                _ => {}
            }
        }
    }
    rejected
}

#[cfg(test)]
mod tests {
    use super::*;
    use pebble_core::sync::Counter;

    #[test]
    fn invite_codes_and_only_active_conflicts() {
        let code = invite_code("user123");
        assert_eq!(
            parse_invite(" user123\n", false).as_deref(),
            Some("user123")
        );
        assert_eq!(parse_invite(&code, false).as_deref(), Some("user123"));
        assert_eq!(parse_invite(&code, true).as_deref(), Some("user123"));
        assert!(parse_invite(&"a".repeat(64), false).is_some());
        assert!(parse_invite(&"a".repeat(65), false).is_none());
        for invalid in [
            "",
            "user123",
            "alice@example.test",
            "https://example.test/user123",
            "withday:invite:v2:user123",
        ] {
            assert!(parse_invite(invalid, true).is_none());
        }
        assert!(parse_invite("alice@example.test", false).is_none());
        assert!(invite_target_error("user1", "user1", &[]).is_some());
        for (status, blocked) in [
            ("pending", true),
            ("accepted", true),
            ("declined", false),
            ("cancelled", false),
            ("revoked", false),
            ("left", false),
        ] {
            let invitations = [WorkspaceInvite {
                id: "i1".into(),
                group_id: "group1".into(),
                user_id: "user2".into(),
                inviter_id: "user1".into(),
                group_name: "家人".into(),
                status: status.into(),
            }];
            assert_eq!(
                invite_target_error("user2", "user1", &invitations).is_some(),
                blocked
            );
            assert!(invite_target_error("user3", "user1", &invitations).is_none());
        }
    }

    #[test]
    fn only_invitation_rejections_are_exposed() {
        let rejected = rejections(vec![
            UploadFailure { transaction: Counter(42), code: "SYNC_DISABLED".into(), message: "Disabled".into(), fields_json: "[]".into(),
                request_json: br#"{"mutations":[{"collection":"todos","row_id":"t1","action":"PUT","values":{}},
                {"collection":"withday_invites","row_id":"i1","action":"PUT","values":{"group_id":"g1","invited_user_id":"user2"}}]}"#.to_vec() },
            UploadFailure { transaction: Counter(43), code: "".into(), message: "rejected".into(), fields_json: "[]".into(),
                request_json: br#"{"mutations":[{"collection":"withday_invites","row_id":"i2","action":"PATCH","values":{"status":"accepted"}}]}"#.to_vec() },
        ]);
        assert_eq!(
            rejected.keys().map(String::as_str).collect::<Vec<_>>(),
            ["i1", "i2"]
        );
        assert_eq!(rejected["i1"].action, "PUT");
        assert_eq!(rejected["i1"].tx_id, 42);
        assert_eq!(rejected["i1"].group_id.as_deref(), Some("g1"));
        assert_eq!(rejected["i1"].user_id.as_deref(), Some("user2"));
        assert_eq!(rejected["i2"].action, "PATCH");
        assert_eq!(rejected["i2"].tx_id, 43);
        assert!(rejected["i2"].group_id.is_none());
    }
}

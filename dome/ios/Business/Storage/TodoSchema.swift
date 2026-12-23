import PebbleSDK

enum TodoSchema {
    static let schema: [String: JSONValue] = [
        "tables": .array([
            table("withday_groups", columns: ["name", "detail", "dissolved_at", "owner_id"]),
            table("withday_invites", columns: ["group_id", "invited_user_id", "inviter_id", "group_name", "status"]),
            table("withday_reminders", columns: ["record_id", "kind", "rule"]),
            table("todos", columns: ["title", "note", "status", "completed_at", "created", "tag_ids", "schedule_kind", "starts_at", "ends_at", "time_zone", "reminder", "status_at", "pinned_at", "archived_at", "group_id", "owner_id"]),
            table("tags", columns: ["name", "color"]),
            table("countdowns", columns: ["title", "note", "target_date", "category", "color", "created", "calendar_type", "repeat_rule", "reminder", "pinned_at", "archived_at", "group_id", "owner_id"]),
        ])
    ]

    private static func table(_ name: String, columns: [String]) -> JSONValue {
        .object([
            "name": .string(name),
            "ignore_empty_update": .bool(true),
            "columns": .array(columns.map { .object(["name": .string($0), "type": .string("text")]) }),
        ])
    }
}


import GRDB

struct Workspace: FetchableRecord, TableRecord, Identifiable, Equatable, Sendable {
    static let databaseTableName = "withday_groups"
    let id, name, detail, ownerID, dissolvedAt: String
    var dissolved: Bool { !dissolvedAt.isEmpty }

    init(row: Row) {
        id = row["id"]
        name = row["name"] ?? ""
        detail = row["detail"] ?? ""
        ownerID = row["owner_id"] ?? ""
        dissolvedAt = row["dissolved_at"] ?? ""
    }
}

struct WorkspaceInvite: FetchableRecord, TableRecord, Identifiable, Equatable, Sendable {
    static let databaseTableName = "withday_invites"
    let id, groupID, userID, inviterID, groupName, status: String
    init(row: Row) {
        id = row["id"]
        groupID = row["group_id"] ?? ""
        userID = row["invited_user_id"] ?? ""
        inviterID = row["inviter_id"] ?? ""
        groupName = row["group_name"] ?? ""
        status = row["status"] ?? ""
    }
}

struct ReminderOverride: FetchableRecord, TableRecord, Equatable, Sendable {
    static let databaseTableName = "withday_reminders"
    let id, recordID, kind, rule: String
    init(row: Row) {
        id = row["id"]
        recordID = row["record_id"] ?? ""
        kind = row["kind"] ?? ""
        rule = row["rule"] ?? ""
    }
}

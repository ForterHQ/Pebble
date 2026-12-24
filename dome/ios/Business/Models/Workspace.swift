import PebbleRustDatabase

struct Workspace: Identifiable, Equatable, Sendable {
    static let databaseTableName = "withday_groups"
    let id, name, detail, ownerID, dissolvedAt: String
    var dissolved: Bool { !dissolvedAt.isEmpty }

    init(_ value: PebbleRustDatabase.Workspace) {
        id = value.id
        name = value.name
        detail = value.detail
        ownerID = value.ownerId
        dissolvedAt = value.dissolvedAt
    }
}

struct WorkspaceInvite: Identifiable, Equatable, Sendable {
    static let databaseTableName = "withday_invites"
    let id, groupID, userID, inviterID, groupName, status: String
    init(_ value: PebbleRustDatabase.WorkspaceInvite) {
        id = value.id
        groupID = value.groupId
        userID = value.userId
        inviterID = value.inviterId
        groupName = value.groupName
        status = value.status
    }
}

struct ReminderOverride: Equatable, Sendable {
    static let databaseTableName = "withday_reminders"
    let id, recordID, kind, rule: String
    init(_ value: PebbleRustDatabase.Reminder) {
        id = value.id
        recordID = value.recordId
        kind = value.kind
        rule = value.rule
    }
}

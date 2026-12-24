import PebbleRustDatabase
import Foundation

struct Todo: Identifiable, Equatable, Sendable {
    static let databaseTableName = "todos"
    let id: String
    var title: String
    var note: String
    var status: String
    var completedAt: String
    var created: String
    var tagIDs: [String]

    let state: TaskState
    let schedule: TaskSchedule
    let pinnedAt, archivedAt, statusAt, groupID, ownerID: String
    var isPinned: Bool { !pinnedAt.isEmpty }
    var isArchived: Bool { !archivedAt.isEmpty }
    var isCompleted: Bool { status == "completed" }

    init(_ value: PebbleRustDatabase.Todo) {
        id = value.id
        title = value.title
        note = value.note
        status = value.status
        state = TaskState(rawValue: value.status) ?? .open
        schedule = TaskSchedule(todo: value)
        pinnedAt = value.pinnedAt
        archivedAt = value.archivedAt
        statusAt = value.statusAt
        groupID = value.groupId
        ownerID = value.ownerId
        completedAt = value.completedAt
        created = value.created
        tagIDs = value.tagIds
    }
}

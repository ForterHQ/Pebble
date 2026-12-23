import Foundation
import GRDB

struct Todo: Identifiable, Equatable, Sendable, FetchableRecord, TableRecord {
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

    init(row: Row) throws {
        id = try row.decode(forColumn: "id")
        title = (try row.decode(forColumn: "title") as String?) ?? ""
        note = (try row.decode(forColumn: "note") as String?) ?? ""
        status = (try row.decode(forColumn: "status") as String?) ?? "open"
        state = TaskState(rawValue: status) ?? .open
        schedule = TaskSchedule(row: row)
        pinnedAt = row["pinned_at"] ?? ""
        archivedAt = row["archived_at"] ?? ""
        statusAt = row["status_at"] ?? ""
        groupID = row["group_id"] ?? ""
        ownerID = row["owner_id"] ?? ""
        completedAt = (try row.decode(forColumn: "completed_at") as String?) ?? ""
        created = (try row.decode(forColumn: "created") as String?) ?? ""
        if let text: String = try row.decode(forColumn: "tag_ids"), !text.isEmpty {
            tagIDs = try JSONDecoder().decode([String].self, from: Data(text.utf8))
        } else {
            tagIDs = []
        }
    }
}

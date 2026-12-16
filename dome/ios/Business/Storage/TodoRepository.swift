import Foundation
import GRDB
import PebbleSDK

/// All operations use the SDK's GRDB-backed store, which queues local writes for sync.
struct TodoRepository {
    let database: DatabaseClient

    struct Snapshot: Equatable, Sendable {
        let todos: [Todo]
        let tags: [Tag]
    }

    func observe() async throws -> AsyncValueObservation<Snapshot> {
        let reader = try await database.reader()
        return ValueObservation.tracking { db in
            try Snapshot(
                todos: Todo.order(Column("id")).fetchAll(db),
                tags: Tag.order(Column("name").collating(.localizedCaseInsensitiveCompare), Column("id")).fetchAll(db)
            )
        }
        .removeDuplicates()
        .values(in: reader, bufferingPolicy: .bufferingNewest(1))
    }

    func saveTask(id: String?, title: String, note: String, tagIDs: Set<String>) async throws {
        var fields: [String: JSONValue] = [
            "title": .string(title.trimmed), "note": .string(note.trimmed),
            "tag_ids": .array(tagIDs.sorted().map { .string($0) }),
        ]
        if id == nil { fields["status"] = .string("open") }
        _ = try await database.execute(DatabaseMutation(collection: "todos", operation: id == nil ? "create" : "update", id: id, data: fields))
    }

    func setCompleted(_ completed: Bool, id: String) async throws {
        _ = try await database.execute(DatabaseMutation(collection: "todos", operation: "update", id: id, data: [
            "status": .string(completed ? "completed" : "open"),
            "completed_at": .string(completed ? ISO8601DateFormatter().string(from: Date()) : ""),
        ]))
    }

    func deleteTask(id: String) async throws {
        _ = try await database.execute(DatabaseMutation(collection: "todos", operation: "delete", id: id))
    }

    func saveTag(id: String?, name: String, color: String) async throws {
        _ = try await database.execute(DatabaseMutation(collection: "tags", operation: id == nil ? "create" : "update", id: id,
            data: ["name": .string(name.trimmed), "color": .string(color)]))
    }

    func deleteTag(id: String) async throws {
        // One local transaction prevents a task from retaining an invalid relation offline.
        try await database.writeTransaction([
            DatabaseSQL("""
                UPDATE todos
                SET tag_ids=(SELECT json_group_array(value) FROM json_each(todos.tag_ids) WHERE value != ?)
                WHERE CASE WHEN json_valid(tag_ids) THEN
                    json_type(tag_ids) = 'array' AND EXISTS (SELECT 1 FROM json_each(todos.tag_ids) WHERE value = ?)
                ELSE 0 END
                """, args: [.string(id), .string(id)]),
            DatabaseSQL("DELETE FROM tags WHERE id=?", args: [.string(id)]),
        ])
    }
}

private extension String {
    var trimmed: String { trimmingCharacters(in: .whitespacesAndNewlines) }
}


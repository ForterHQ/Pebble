import Foundation
import GRDB
import PebbleSDK

/// All operations use the SDK's GRDB-backed store, which queues local writes for sync.
struct TodoRepository {
    let database: DatabaseClient

    struct Snapshot: Equatable, Sendable {
        let todos: [Todo]
        let tags: [Tag]
        let countdowns: [Countdown]
        let groups: [Workspace]
        let invites: [WorkspaceInvite]
        let reminders: [ReminderOverride]
    }

    func observe() async throws -> AsyncValueObservation<Snapshot> {
        let reader = try await database.reader()
        return ValueObservation.tracking { db in
            try Snapshot(
                todos: Todo.order(Column("id")).fetchAll(db),
                tags: Tag.order(Column("name").collating(.localizedCaseInsensitiveCompare), Column("id")).fetchAll(db),
                countdowns: Countdown.order(Column("target_date"), Column("id")).fetchAll(db),
                groups: Workspace.order(Column("name"), Column("id")).fetchAll(db),
                invites: WorkspaceInvite.order(Column("id")).fetchAll(db),
                reminders: ReminderOverride.order(Column("id")).fetchAll(db)
            )
        }
        .removeDuplicates()
        .values(in: reader, bufferingPolicy: .bufferingNewest(1))
    }

    func saveTask(id: String?, title: String, note: String, tagIDs: Set<String>, schedule: TaskSchedule, groupID: String, writeDefaultReminder: Bool) async throws {
        var fields: [String: JSONValue] = [
            "title": .string(title.trimmed), "note": .string(note.trimmed),
            "tag_ids": .array(tagIDs.sorted().map { .string($0) }),
        ]
        fields.merge(schedule.fields) { _, next in next }
        if !writeDefaultReminder { fields.removeValue(forKey: "reminder") }
        if id != nil && !groupID.isEmpty { fields.removeValue(forKey: "tag_ids") }
        if id == nil {
            fields["status"] = .string("open")
            fields["status_at"] = .string(TaskSchedule.timestamp())
            fields["group_id"] = .string(groupID)
        }
        _ = try await database.execute(DatabaseMutation(collection: "todos", operation: id == nil ? "create" : "update", id: id, data: fields))
    }

    func setState(_ state: TaskState, id: String) async throws {
        let now = TaskSchedule.timestamp()
        try await update("todos", id, [
            "status": .string(state.rawValue),
            "status_at": .string(now),
            "completed_at": .string(state == .completed ? now : ""),
        ])
    }

    func update(_ collection: String, _ id: String, _ fields: [String: JSONValue]) async throws {
        _ = try await database.execute(DatabaseMutation(collection: collection, operation: "update", id: id, data: fields))
    }

    func deleteTask(id: String) async throws {
        _ = try await database.execute(DatabaseMutation(collection: "todos", operation: "delete", id: id))
    }

    func saveTag(id: String?, name: String, color: String) async throws {
        _ = try await database.execute(DatabaseMutation(collection: "tags", operation: id == nil ? "create" : "update", id: id,
            data: ["name": .string(name.trimmed), "color": .string(color)]))
    }

    func saveCountdown(id: String?, title: String, note: String, targetDate: String, category: String, color: String, calendarType: String, repeatRule: DayRepeat, reminder: String, groupID: String, writeDefaultReminder: Bool) async throws {
        var values: [String: JSONValue] = [
            "title": .string(title.trimmed), "note": .string(note.trimmed), "target_date": .string(targetDate),
            "category": .string(category), "color": .string(color), "calendar_type": .string(calendarType), "repeat_rule": .string(repeatRule.rawValue),
        ]
        if writeDefaultReminder { values["reminder"] = .string(reminder) }
        if id == nil { values["group_id"] = .string(groupID) }
        try await mutate("countdowns", id: id, values: values)
    }

    func deleteCountdown(id: String) async throws {
        _ = try await database.execute(DatabaseMutation(collection: "countdowns", operation: "delete", id: id))
    }

    func mutate(_ collection: String, id: String?, values: [String: JSONValue]) async throws {
        _ = try await database.execute(DatabaseMutation(collection: collection, operation: id == nil ? "create" : "update", id: id, data: values))
    }

    func remove(_ collection: String, _ id: String) async throws {
        _ = try await database.execute(DatabaseMutation(collection: collection, operation: "delete", id: id))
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


import PebbleRustDatabase
import PebbleSDK

struct TodoRepository {
    let database: DatabaseClient
    let demo: DemoStore

    struct Snapshot: Equatable, Sendable {
        let todos: [Todo]
        let tags: [Tag]
        let countdowns: [Countdown]
        let groups: [Workspace]
        let invites: [WorkspaceInvite]
        let reminders: [ReminderOverride]

        init(_ value: PebbleRustDatabase.Snapshot) {
            todos = value.todos.map(Todo.init)
            tags = value.tags.map(Tag.init)
            countdowns = value.countdowns.map(Countdown.init)
            groups = value.groups.map(Workspace.init)
            invites = value.invites.map(WorkspaceInvite.init)
            reminders = value.reminders.map(ReminderOverride.init)
        }
    }

    func observe() throws -> AsyncThrowingStream<Snapshot, Error> {
        let observation = try demo.observe()
        return AsyncThrowingStream(bufferingPolicy: .bufferingNewest(1)) { continuation in
            let task = Task.detached {
                do {
                    while !Task.isCancelled, let value = try await observation.next() {
                        continuation.yield(Snapshot(value))
                    }
                    continuation.finish()
                } catch { continuation.finish(throwing: error) }
            }
            continuation.onTermination = { _ in observation.cancel(); task.cancel() }
        }
    }

    func saveTask(id: String?, title: String, note: String, tagIDs: Set<String>, schedule: TaskSchedule, groupID: String, writeDefaultReminder: Bool) async throws {
        try await run(.saveTask(id: id, title: title, note: note, tagIds: Array(tagIDs), schedule: schedule.demoSchedule,
                                groupId: groupID, defaultReminder: writeDefaultReminder))
    }

    func setState(_ state: TaskState, id: String) async throws {
        try await run(.setTaskStatus(id: id, status: state.rawValue))
    }

    func stamp(_ collection: String, _ id: String, _ field: String, enabled: Bool) async throws {
        try await run(.stamp(collection: collection, id: id, field: field, enabled: enabled))
    }

    func deleteTask(id: String) async throws { try await remove("todos", id) }

    func saveTag(id: String?, name: String, color: String) async throws {
        try await run(.saveTag(id: id, name: name, color: color))
    }

    func saveCountdown(id: String?, title: String, note: String, targetDate: String, category: String, color: String, calendarType: String, repeatRule: DayRepeat, reminder: String, groupID: String, writeDefaultReminder: Bool) async throws {
        try await run(.saveCountdown(id: id, title: title, note: note, targetDate: targetDate, category: category,
                                     color: color, calendar: calendarType, repeat: repeatRule.rawValue, reminder: reminder,
                                     groupId: groupID, defaultReminder: writeDefaultReminder))
    }

    func deleteCountdown(id: String) async throws { try await remove("countdowns", id) }
    func deleteTag(id: String) async throws { try await run(.deleteTag(id: id)) }

    func saveGroup(_ id: String?, _ name: String, _ detail: String) async throws {
        try await run(.saveGroup(id: id, name: name, detail: detail))
    }

    func invite(_ group: Workspace, _ user: String) async throws {
        try await run(.invite(groupId: group.id, groupName: group.name, userId: user))
    }

    func respond(_ id: String, _ status: String) async throws {
        try await run(.respondToInvite(id: id, status: status))
    }

    func remove(_ collection: String, _ id: String) async throws {
        try await run(.delete(collection: collection, id: id))
    }

    private func run(_ command: DemoCommand) async throws {
        _ = try await demo.execute(command: command)
    }
}

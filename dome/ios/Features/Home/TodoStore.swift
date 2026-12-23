import Foundation
import Observation
import PebbleSDK

/// Owns the home screen's local snapshot and its sync lifecycle.
@MainActor
@Observable
final class TodoStore {
    private(set) var todos: [Todo] = []
    private(set) var tags: [Tag] = []
    private(set) var countdowns: [Countdown] = []
    private(set) var groups: [Workspace] = []
    private(set) var invites: [WorkspaceInvite] = []
    var incomingInvites: [WorkspaceInvite] { invites.filter { $0.userID == userID && $0.status == "pending" } }
    private(set) var reminderRules: [ReminderOverride] = []
    private(set) var userID = ""
    var groupID = ""
    var group: Workspace? { groups.first { $0.id == groupID } }
    var writable: Bool { ready && (groupID.isEmpty || group?.dissolved == false) }
    var groupTodos: [Todo] { todos.filter { $0.groupID == groupID } }
    var groupCountdowns: [Countdown] { countdowns.filter { $0.groupID == groupID } }

    @ObservationIgnored private var users: UsersClient?
    private(set) var loading = true
    private(set) var ready = false
    private(set) var refreshing = false
    private(set) var syncEnabled = false
    private(set) var retrying = false
    var error: String?

    @ObservationIgnored private var repository: TodoRepository?

    func observe(session: SessionModel) async {
        do {
            let pebble = try session.platform()
            let database = pebble.database
            userID = session.user?.id ?? ""
            users = pebble.users
            try await database.replaceSchema(TodoSchema.schema)
            let repository = TodoRepository(database: database)
            let snapshots = try await repository.observe()
            let events = try await database.events()
            let statuses = try await database.syncStatuses()
            self.repository = repository
            let statusTask = Task {
                for await status in statuses {
                    syncEnabled = status.syncEnabled
                    retrying = status.retrying
                }
            }
            let eventsTask = Task {
                for await event in events {
                    if case .failed(let message) = event { error = message }
                }
            }
            defer {
                statusTask.cancel()
                eventsTask.cancel()
            }
            for try await snapshot in snapshots {
                try Task.checkCancellation()
                if todos != snapshot.todos { todos = snapshot.todos }
                if tags != snapshot.tags { tags = snapshot.tags }
                if countdowns != snapshot.countdowns { countdowns = snapshot.countdowns }
                groups = snapshot.groups
                invites = snapshot.invites
                reminderRules = snapshot.reminders
                if ready, group == nil, !groupID.isEmpty { groupID = "" }
                ready = true
                loading = false
            }
        } catch {
            if !Task.isCancelled { self.error = error.localizedDescription }
        }
        loading = false
        ready = false
        syncEnabled = false
        retrying = false
        repository = nil
    }

    private func perform(_ operation: (TodoRepository) async throws -> Void) async throws {
        guard let repository else { throw DemoError.message("清单正在准备中，请稍后再试。") }
        try await operation(repository)
    }

    func refresh() async {
        guard ready, syncEnabled, !refreshing, let repository else { return }
        refreshing = true
        defer { refreshing = false }
        do {
            try await repository.database.synchronize()
        } catch PebbleError.syncPaused {
            return
        } catch {
            if !Task.isCancelled { self.error = error.localizedDescription }
        }
    }

    func saveTask(id: String?, title: String, note: String, tagIDs: Set<String>, schedule: TaskSchedule, groupID: String, writeDefaultReminder: Bool) async throws {
        try await perform { try await $0.saveTask(id: id, title: title, note: note, tagIDs: groupID.isEmpty ? tagIDs : [], schedule: schedule, groupID: groupID, writeDefaultReminder: writeDefaultReminder) }
    }

    func toggle(_ todo: Todo) async {
        await setState(todo.isCompleted ? .open : .completed, todo)
    }

    func setState(_ state: TaskState, _ todo: Todo) async {
        do { try await perform { try await $0.setState(state, id: todo.id) } }
        catch { self.error = error.localizedDescription }
    }

    func stamp(_ collection: String, _ id: String, _ field: String, enabled: Bool) async {
        do {
            try await perform { try await $0.update(collection, id, [field: .string(enabled ? TaskSchedule.timestamp() : "")]) }
        } catch { self.error = error.localizedDescription }
    }

    func delete(_ todo: Todo) async {
        do { try await perform { try await $0.deleteTask(id: todo.id) } }
        catch { self.error = error.localizedDescription }
    }

    func saveTag(_ id: String?, _ name: String, _ color: String) async throws {
        try await perform { try await $0.saveTag(id: id, name: name, color: color) }
    }

    func deleteTag(_ id: String) async throws {
        try await perform { try await $0.deleteTag(id: id) }
    }

    func saveCountdown(id: String?, title: String, note: String, targetDate: String, category: String, color: String, calendarType: String, repeatRule: DayRepeat, reminder: String, groupID: String, writeDefaultReminder: Bool) async throws {
        try await perform { try await $0.saveCountdown(id: id, title: title, note: note, targetDate: targetDate, category: category, color: color, calendarType: calendarType, repeatRule: repeatRule, reminder: reminder, groupID: groupID, writeDefaultReminder: writeDefaultReminder) }
    }

    func lookup(_ id: String) async throws -> UserProfile? { try await users?.get(id) }

    func names(_ ids: [String]) async -> [String: String] {
        let profiles = try? await users?.getMany(ids.filter { !$0.isEmpty })
        return profiles?.mapValues(\.name) ?? [:]
    }

    func saveGroup(_ id: String?, _ name: String, _ detail: String) async throws {
        try await perform { try await $0.mutate("withday_groups", id: id, values: [
            "name": .string(name.trimmingCharacters(in: .whitespacesAndNewlines)),
            "detail": .string(detail.trimmingCharacters(in: .whitespacesAndNewlines)),
        ]) }
    }

    func changeGroup(_ id: String, dissolved: Bool) async throws {
        try await perform { try await $0.update("withday_groups", id, ["dissolved_at": .string(dissolved ? TaskSchedule.timestamp() : "")]) }
    }

    func deleteGroup(_ id: String) async throws {
        try await perform { try await $0.remove("withday_groups", id) }
    }

    func invite(_ group: Workspace, _ user: String) async throws {
        try await perform { try await $0.mutate("withday_invites", id: nil, values: [
            "group_id": .string(group.id), "group_name": .string(group.name),
            "invited_user_id": .string(user), "status": .string("pending"),
        ]) }
    }

    func respond(_ id: String, _ status: String) async throws {
        try await perform { try await $0.update("withday_invites", id, ["status": .string(status)]) }
    }

    func reminderOverride(kind: String, id: String) -> ReminderOverride? {
        reminderRules.first { $0.kind == kind && $0.recordID == id }
    }

    func setReminder(kind: String, id: String, rule: String) async throws {
        let existing = reminderOverride(kind: kind, id: id)
        if rule.isEmpty {
            if let existing { try await perform { try await $0.remove("withday_reminders", existing.id) } }
            return
        }
        try await perform { try await $0.mutate("withday_reminders", id: existing?.id, values: existing == nil ?
            ["kind": .string(kind), "record_id": .string(id), "rule": .string(rule)] : ["rule": .string(rule)]) }
    }

    func deleteCountdown(_ countdown: Countdown) async {
        do { try await perform { try await $0.deleteCountdown(id: countdown.id) } }
        catch { self.error = error.localizedDescription }
    }
}

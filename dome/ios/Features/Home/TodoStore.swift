import Observation
import PebbleSDK

/// Owns the home screen's local snapshot and its sync lifecycle.
@MainActor
@Observable
final class TodoStore {
    private(set) var todos: [Todo] = []
    private(set) var tags: [Tag] = []
    private(set) var loading = true
    private(set) var ready = false
    private(set) var refreshing = false
    private(set) var syncEnabled = false
    private(set) var retrying = false
    var error: String?

    @ObservationIgnored private var repository: TodoRepository?

    func observe(session: SessionModel) async {
        var handles: [DatabaseSubscriptionHandle] = []
        do {
            let pebble = try session.platform()
            let database = pebble.database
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
            for stream in TodoSchema.streams {
                handles.append(try await pebble.subscribe(stream))
                try Task.checkCancellation()
            }
            for try await snapshot in snapshots {
                try Task.checkCancellation()
                if todos != snapshot.todos { todos = snapshot.todos }
                if tags != snapshot.tags { tags = snapshot.tags }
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
        for handle in handles { await handle.unsubscribe() }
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

    func saveTask(id: String?, title: String, note: String, tagIDs: Set<String>) async throws {
        try await perform { try await $0.saveTask(id: id, title: title, note: note, tagIDs: tagIDs) }
    }

    func toggle(_ todo: Todo) async {
        do { try await perform { try await $0.setCompleted(!todo.isCompleted, id: todo.id) } }
        catch { self.error = error.localizedDescription }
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
}

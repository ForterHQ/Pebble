import Foundation

public enum DatabaseSubscriptionState: Sendable, Equatable {
    case connecting
    case syncing
    case active
    case reconnecting
    case unsubscribed
    case failed(String)
}

public enum DatabaseSubscriptionEvent: Sendable {
    case state(DatabaseSubscriptionState)
    case applied(DatabaseSyncSummary)
}

public final class DatabaseSubscriptionHandle: Sendable {
    public let id: UUID
    public let subscription: DatabaseSubscription
    private let coordinator: RealtimeSyncCoordinator

    init(id: UUID, selection: DatabaseSubscription, coordinator: RealtimeSyncCoordinator) {
        self.id = id
        self.subscription = selection
        self.coordinator = coordinator
    }

    deinit {
        Task { [coordinator, id] in await coordinator.unsubscribe(id) }
    }

    public var state: DatabaseSubscriptionState {
        get async { await coordinator.subscriptionState(id) }
    }

    public func events() async -> AsyncStream<DatabaseSubscriptionEvent> {
        await coordinator.subscriptionEvents(id)
    }

    /// Reads the rows published for this subscription.
    public func rows(in table: String) async throws -> [[String: JSONValue]] {
        try await coordinator.rows(in: table, handleID: id)
    }

    public func unsubscribe() async {
        await coordinator.unsubscribe(id)
    }

    public func unsubscribeAll() async throws {
        try await coordinator.unsubscribeAll(subscription)
    }
}

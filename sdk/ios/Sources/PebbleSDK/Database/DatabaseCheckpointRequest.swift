import Foundation

public struct DatabaseCheckpointRequest: Sendable {
    public let id: Int64
    let generation: UInt64
    let coordinator: RealtimeSyncCoordinator
    private let completion = Completion()

    private final class Completion: @unchecked Sendable {
        private let lock = NSLock()
        private var synced = false

        func read() -> Bool { lock.withLock { synced } }
        func markSynced() { lock.withLock { synced = true } }
    }

    public var hasSynced: Bool {
        get async throws {
            let synced = try await coordinator.checkpointHasSynced(id, generation: generation,
                                                                  alreadySynced: completion.read())
            if synced { completion.markSynced() }
            return synced
        }
    }

    public func waitForSync(timeout: Duration? = nil) async throws {
        if try await hasSynced { return }
        try await coordinator.waitForCheckpoint(id, generation: generation, timeout: timeout)
        completion.markSynced()
    }
}

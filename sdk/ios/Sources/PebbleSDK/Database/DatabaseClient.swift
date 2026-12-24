import Foundation
internal import PebbleBindings

/// 读取当前账号的同步状态和上传错误。
actor DatabaseClient {
    private let auth: AuthClient
    init(auth: AuthClient) { self.auth = auth }

    func replica() async throws -> PebbleReplica {
        do { return try await auth.service().activeReplica() }
        catch { throw translate(error) }
    }

    func syncEnabled() async throws -> Bool { try await replica().syncEnabled() }

    func setSyncEnabled(_ enabled: Bool) async throws {
        do { try await auth.service().setSyncEnabled(enabled: enabled) }
        catch { throw translate(error) }
    }

    func syncFailures(limit: UInt32 = 1000) async throws -> [SyncFailure] {
        try await replica().uploadFailures(limit: limit)
    }

    func syncStatuses() async throws -> AsyncStream<DatabaseSyncStatus> {
        let observer = try await replica().statusObservation()
        return AsyncStream(bufferingPolicy: .bufferingNewest(1)) { continuation in
            let task = Task.detached {
                var last: DatabaseSyncStatus?
                while !Task.isCancelled, let state = try? await observer.next() {
                    let value = DatabaseSyncStatus(lastSyncedAt: state.syncedAt.map { Date(timeIntervalSince1970: Double($0) / 1000) },
                        syncEnabled: state.syncEnabled, connected: state.connected,
                        connecting: state.running && !state.connected && state.error == nil,
                        retrying: state.retrying, queuedTransactions: state.queuedTransactions,
                        failedTransactions: state.failedTransactions,
                        uploadError: state.latestRejection.map { DatabaseSyncError(status: 422, message: $0, retryable: false) },
                        downloadError: state.error.map { DatabaseSyncError(status: 0, message: $0, retryable: state.retrying) })
                    if last != value { continuation.yield(value); last = value }
                }
                continuation.finish()
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

}

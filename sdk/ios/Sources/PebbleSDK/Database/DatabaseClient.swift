import CryptoKit
import Foundation
import GRDB

/// Local SQLite data and sync status for the active account.
public actor DatabaseClient {
    public let baseURL: URL
    private let session: URLSession
    private let auth: AuthClient
    private let syncParameters: [String: JSONValue]
    private let includeDefaultStreams: Bool
    private let databaseDirectory: URL?
    private let syncOnWrite: Bool
    private struct Engine {
        let id = UUID()
        let account: AuthClient.DatabaseSession
        let task: Task<RealtimeSyncCoordinator, Error>
    }

    private var cachedEngine: Engine?

    init(baseURL: URL, session: URLSession, auth: AuthClient,
         syncParameters: [String: JSONValue], includeDefaultStreams: Bool,
         databaseDirectory: URL?, syncOnWrite: Bool) {
        self.baseURL = baseURL
        self.session = session
        self.auth = auth
        self.syncParameters = syncParameters
        self.includeDefaultStreams = includeDefaultStreams
        self.databaseDirectory = databaseDirectory
        self.syncOnWrite = syncOnWrite
    }

    func engine() async throws -> RealtimeSyncCoordinator {
        guard let account = await auth.databaseSession else { throw PebbleError.unauthenticated }
        let engine: Engine
        if let cachedEngine, cachedEngine.account == account {
            engine = cachedEngine
        } else {
            let previous = cachedEngine?.task
            let task = Task {
                if let old = try? await previous?.value { await old.closeReader() }
                guard await auth.databaseSession == account else { throw PebbleError.accountMismatch }
                return try RealtimeSyncCoordinator.open(baseURL: baseURL, session: session, auth: auth, account: account,
                                                        syncParameters: syncParameters, includeDefaultStreams: includeDefaultStreams,
                                                        databaseDirectory: databaseDirectory, syncOnWrite: syncOnWrite)
            }
            engine = Engine(account: account, task: task)
            cachedEngine = engine
        }
        do {
            let coordinator = try await engine.task.value
            guard await auth.databaseSession == account, cachedEngine?.id == engine.id else {
                await coordinator.closeReader()
                throw PebbleError.accountMismatch
            }
            return coordinator
        } catch {
            if cachedEngine?.id == engine.id { cachedEngine = nil }
            throw error
        }
    }

    func stopAutomaticSync() async {
        if let coordinator = try? await cachedEngine?.task.value {
            await coordinator.stopAutomaticSync()
        }
    }

    func syncEnabled() async throws -> Bool {
        try await engine().syncEnabled()
    }

    func setSyncEnabled(_ enabled: Bool) async throws {
        try await engine().setSyncEnabled(enabled)
    }

    func subscribe(_ selection: DatabaseSubscription) async throws -> DatabaseSubscriptionHandle {
        let coordinator = try await engine()
        let handle = try await coordinator.subscribe(selection)
        await coordinator.startAutomaticSync()
        return handle
    }

    public func rows(in collection: String) async throws -> [[String: JSONValue]] {
        try await engine().rows(in: collection)
    }

    /// Opens the active account's local reader for GRDB queries and value observations.
    /// Scope observations to that account and cancel them when the account changes.
    public func reader() async throws -> any DatabaseReader {
        try await engine().reader()
    }

    public func events() async throws -> AsyncStream<DatabaseEvent> {
        try await engine().events()
    }

    /// Emits the current sync status and subsequent changes to it.
    public func syncStatuses() async throws -> AsyncStream<DatabaseSyncStatus> {
        try await engine().syncStatuses()
    }

    /// Wakes automatic sync. Local data stays available while the service is unreachable.
    public func syncInBackground() async throws {
        try await engine().syncInBackground()
    }

    @discardableResult
    public func synchronize() async throws -> DatabaseSyncSummary {
        try await engine().synchronize()
    }

    public func requestCheckpoint() async throws -> DatabaseCheckpointRequest {
        try await engine().requestCheckpoint()
    }

    /// Commits locally and queues the write for upload.
    public func execute(_ mutation: DatabaseMutation) async throws -> MutationResult {
        try await engine().perform(mutation)
    }

    public func replaceSchema(_ schema: [String: JSONValue]) async throws {
        try await engine().replaceSchema(schema)
    }

    public func replaceRawTables(_ tables: [DatabaseRawTable]) async throws {
        try await engine().replaceRawTables(tables)
    }

    public func createRawTableCRUDTriggers(for table: String) async throws {
        try await engine().createRawTableCRUDTriggers(for: table)
    }

    @discardableResult
    public func writeTransaction(_ statements: [DatabaseSQL]) async throws -> Int64 {
        try await engine().writeTransaction(statements)
    }

    public func query(_ statement: DatabaseSQL) async throws -> [[String: JSONValue]] {
        try await engine().query(statement)
    }

    /// Reads a query immediately, then refreshes it after committed changes to its SQLite tables.
    public func watch(_ statement: DatabaseSQL) async throws -> AsyncThrowingStream<[[String: JSONValue]], Error> {
        try await engine().watch(statement)
    }

    public func syncDownloadProgress() async throws -> DatabaseSyncDownloadProgress? {
        try await engine().syncDownloadProgress()
    }

    public func syncPriorities() async throws -> [DatabaseSyncPriority] {
        try await engine().syncPriorities()
    }

    public func syncStreams() async throws -> [DatabaseSyncStreamStatus] {
        try await engine().syncStreams()
    }

    public func syncFailures() async throws -> [[String: JSONValue]] {
        try await engine().syncFailures()
    }

    /// Disconnects and clears cached data. Set discardPending to explicitly discard unresolved writes.
    public func clearCache(clearLocal: Bool = true, soft: Bool = false, discardPending: Bool = false) async throws {
        try await engine().clearCache(clearLocal: clearLocal, soft: soft, discardPending: discardPending)
    }

    /// Reapplies synced data while preserving local edits. Redownload also resets bucket cursors.
    public func triggerResync(clearProgress: Bool = false, redownload: Bool = false) async throws {
        try await engine().triggerResync(clearProgress: clearProgress, redownload: redownload)
    }
}

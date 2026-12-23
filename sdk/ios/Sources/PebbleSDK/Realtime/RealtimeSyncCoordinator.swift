import CryptoKit
import Foundation
import GRDB
import PebbleSync

private struct SyncEnvelope<Value: Decodable>: Decodable {
    let value: Value?
    let error: String?
}

private struct CheckpointRows: Decodable {
    let upserts: Int
    let deletes: Int

    func since(_ previous: Self) -> DatabaseSyncSummary {
        DatabaseSyncSummary(upserts: upserts - previous.upserts, deletes: deletes - previous.deletes)
    }
}

private struct GoSyncStatus: Decodable {
    struct Store: Decodable {
        let connected: Bool
        let connecting: Bool
        let queued: Int64
        let target: Int64
        let applied: Int64
        let confirmed_write_request: Int64?
        let checkpoint_rows: CheckpointRows
        let last_op: Int64
        let failed: Int64
        let subscription_errors: [String: String]?
        let priority_status: [DatabaseSyncPriority]
        let streams: [DatabaseSyncStreamStatus]
        let downloading: DatabaseSyncDownloadProgress?
    }
    let store: Store
    let updates: Int64
    let data_changes: Int64
    let uploading: Bool
    let credential_warnings: Int64
    let upload_error: DatabaseSyncError
    let download_error: DatabaseSyncError
    let applied: Store?

    var needsCredentials: Bool { upload_error.status == 401 || download_error.status == 401 }
    var retrying: Bool { upload_error.retryable || download_error.retryable }
    var errorMessage: String? {
        [download_error, upload_error].first { !$0.message.isEmpty }?.message
    }
    var failureMessage: String? {
        [download_error, upload_error].first {
            !$0.message.isEmpty && !$0.retryable && $0.status != 401
        }?.message
    }

    func publicStatus(enabled: Bool, retrying: Bool) -> DatabaseSyncStatus {
        DatabaseSyncStatus(syncEnabled: enabled, connected: enabled && store.connected, connecting: enabled && store.connecting,
                           retrying: enabled && retrying, uploading: enabled && uploading,
                           queuedTransactions: store.queued, failedTransactions: store.failed,
                           uploadError: enabled && !upload_error.message.isEmpty ? upload_error : nil,
                           downloadError: enabled && !download_error.message.isEmpty ? download_error : nil,
                           downloadProgress: enabled ? store.downloading : nil, priorities: store.priority_status, streams: store.streams)
    }
}

private final class SyncWake: Sendable {
    let (stream, continuation) = AsyncStream<Void>.makeStream(bufferingPolicy: .bufferingNewest(1))
    let databaseChanges: DatabaseChangeSignal

    init(databaseChanges: DatabaseChangeSignal) { self.databaseChanges = databaseChanges }

    func signal() { continuation.yield() }
}

func bridgeError(_ result: UnsafeMutablePointer<CChar>?) throws {
    if let result {
        defer { free(result) }
        throw PebbleError.database(String(cString: result))
    }
}

func bridgeValue<T: Decodable>(_ result: UnsafeMutablePointer<CChar>?) throws -> T {
    guard let result else { throw PebbleError.invalidResponse }
    defer { free(result) }
    let data = Data(bytes: result, count: strlen(result))
    let envelope = try JSONDecoder().decode(SyncEnvelope<T>.self, from: data)
    if let error = envelope.error { throw PebbleError.database(error) }
    guard let value = envelope.value else { throw PebbleError.invalidResponse }
    return value
}

func cInput<T>(_ text: String, _ body: (UnsafeMutablePointer<CChar>) throws -> T) rethrows -> T {
    try text.withCString { try body(UnsafeMutablePointer(mutating: $0)) }
}

actor RealtimeSyncCoordinator {
    let baseURL: URL
    let principal: String
    private let auth: AuthClient
    private let session: URLSession
    private let db: UInt64
    private let localDatabase: GRDBSyncDatabase
    private let databaseChanges: DatabaseChangeSignal
    private let syncSettingChanges: DatabaseChangeSignal
    private let syncParameters: [String: JSONValue]
    private let includeDefaultStreams: Bool
    private let syncOnWrite: Bool

    private var handles: [UUID: Int64] = [:]
    private var selections: [UUID: DatabaseSubscription] = [:]
    private var states: [Int64: DatabaseSubscriptionState] = [:]
    private var subscriptionListeners: [UUID: [UUID: AsyncStream<DatabaseSubscriptionEvent>.Continuation]] = [:]
    private var listeners: [UUID: AsyncStream<DatabaseEvent>.Continuation] = [:]
    private var automatic: Task<Void, Never>?
    private var automaticRequested = false
    private var enabled: Bool
    private var wake: SyncWake?
    private var authChanges: Task<Void, Never>?
    private var credentialTimer: Task<Void, Never>?
    private var statusListeners: [UUID: AsyncStream<DatabaseSyncStatus>.Continuation] = [:]
    private var syncWaiters: [UUID: AsyncThrowingStream<Void, Error>.Continuation] = [:]
    private var currentStatus: DatabaseSyncStatus?
    private var credentialToken: String?
    private var credentialWarnings: Int64 = 0
    private var updates: Int64 = 0
    private var lastAppliedRows = CheckpointRows(upserts: 0, deletes: 0)
    private var dataChanges: Int64 = 0
    private var failures: Int64 = 0
    private struct QueryWatch {
        let query: DatabaseSQL
        var tables: Set<GRDBSyncDatabase.WatchedTable>
        var rows: [[String: JSONValue]]
        let continuation: AsyncThrowingStream<[[String: JSONValue]], Error>.Continuation
    }
    private var watches: [UUID: QueryWatch] = [:]
    private var pendingWatches: Set<UUID> = []
    private var watchTask: Task<Void, Never>?
    private var watchSchemaChanged = false
    private var revisionTask: Task<Void, Never>?
    private var syncSettingTask: Task<Void, Never>?
    private var revisions: GRDBSyncDatabase.Revisions?
    private var readerSessionTask: Task<Void, Never>?
    private let account: AuthClient.DatabaseSession?
    private var readerClosed = false
    private var lastError: String?
    private var reconnecting = false
    private var nextCredentialRetry: ContinuousClock.Instant?
    private var cacheGeneration: UInt64 = 0
    private var connectionGeneration: UInt64 = 0
    private var pauseGeneration: UInt64 = 0

    static func open(baseURL: URL, session: URLSession = .shared, auth: AuthClient, account: AuthClient.DatabaseSession,
                     syncParameters: [String: JSONValue], includeDefaultStreams: Bool,
                     databaseDirectory: URL?, syncOnWrite: Bool) throws -> RealtimeSyncCoordinator {
        let principal = account.principal
        let directory: URL
        if let databaseDirectory {
            guard databaseDirectory.isFileURL else { throw PebbleError.database("本地数据库目录必须是文件 URL") }
            directory = databaseDirectory
        } else {
            directory = try FileManager.default.url(for: .applicationSupportDirectory, in: .userDomainMask,
                                                     appropriateFor: nil, create: true)
                .appendingPathComponent("Pebble", isDirectory: true)
        }
        let identity = baseURL.absoluteString + "|" + PebbleEnvironment.current.rawValue + "|" + principal
        let filename = SHA256.hash(data: Data(identity.utf8)).map { String(format: "%02x", $0) }.joined()
        let url = directory.appendingPathComponent(filename + ".pebble.sqlite")
        return try RealtimeSyncCoordinator(baseURL: baseURL, databaseURL: url, principal: principal, session: session, auth: auth,
                                           syncParameters: syncParameters, includeDefaultStreams: includeDefaultStreams,
                                           syncOnWrite: syncOnWrite, account: account)
    }

    init(baseURL: URL, databaseURL: URL, principal: String, session: URLSession, auth: AuthClient,
         syncParameters: [String: JSONValue] = [:], includeDefaultStreams: Bool = true, syncOnWrite: Bool = true,
         account: AuthClient.DatabaseSession? = nil) throws {
        self.baseURL = baseURL
        self.principal = principal
        self.session = session
        self.auth = auth
        self.account = account
        self.syncParameters = syncParameters
        self.includeDefaultStreams = includeDefaultStreams
        self.syncOnWrite = syncOnWrite
        databaseChanges = DatabaseChangeSignal(url: databaseURL)
        syncSettingChanges = DatabaseChangeSignal(url: databaseURL, suffix: ".sync-enabled")
        let environment = PebbleEnvironment.current.rawValue
        let identity = baseURL.absoluteString + "|" + environment + "|" + principal
        var handle: UInt64 = 0
        try cInput(databaseURL.path) { path in
            try cInput(identity) { account in
                try cInput(baseURL.absoluteString) { url in
                    try cInput(environment) { value in
                        try bridgeError(PebbleSyncOpen(path, account, url, value, &handle))
                    }
                }
            }
        }
        do {
            let database = try GRDBSyncDatabase(url: databaseURL)
            enabled = try database.syncEnabled()
            localDatabase = database
        } catch {
            PebbleSyncClose(handle)
            throw error
        }
        db = handle
    }

    deinit {
        automatic?.cancel()
        authChanges?.cancel()
        credentialTimer?.cancel()
        watchTask?.cancel()
        revisionTask?.cancel()
        syncSettingTask?.cancel()
        readerSessionTask?.cancel()
        PebbleSyncClose(db)
        wake?.continuation.finish()
    }

    func subscribe(_ selection: DatabaseSubscription) throws -> DatabaseSubscriptionHandle {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        let payload = try encoder.encode(selection)
        let scope: Int64 = try cInput(String(decoding: payload, as: UTF8.self)) {
            try bridgeValue(PebbleSyncSubscribe(db, $0))
        }
        let id = UUID()
        handles[id] = scope
        selections[id] = selection
        let restored = matchingHandles(selection).filter { handles[$0] == nil }
        for matching in restored { handles[matching] = scope }
        if states[scope] == nil {
            setState(scope, reconnecting ? .reconnecting : .connecting)
        }
        do { try restartStream(updateSubscriptions: true) }
        catch {
            handles.removeValue(forKey: id)
            selections.removeValue(forKey: id)
            for matching in restored { handles.removeValue(forKey: matching) }
            if !handles.values.contains(scope) {
                states.removeValue(forKey: scope)
            }
            throw error
        }
        return DatabaseSubscriptionHandle(id: id, selection: selection, coordinator: self)
    }

    func unsubscribe(_ handleID: UUID) {
        let scope = handles[handleID]
        removeHandle(handleID)
        guard let scope else { return }
        if !handles.values.contains(scope) {
            states.removeValue(forKey: scope)
            do { try restartStream(updateSubscriptions: true) }
            catch { notify(.failed(error.localizedDescription)) }
        }
    }

    func unsubscribeAll(_ selection: DatabaseSubscription) throws {
        let matching = matchingHandles(selection)
        if let scope = matching.compactMap({ handles[$0] }).first {
            try bridgeError(PebbleSyncUnsubscribe(db, scope))
            states.removeValue(forKey: scope)
        }
        for id in matching { removeHandle(id) }
        try restartStream(updateSubscriptions: true)
    }

    private func matchingHandles(_ selection: DatabaseSubscription) -> [UUID] {
        selections.compactMap { id, existing in
            existing.stream == selection.stream && existing.parameters == selection.parameters ? id : nil
        }
    }

    private func removeHandle(_ handleID: UUID) {
        handles.removeValue(forKey: handleID)
        selections.removeValue(forKey: handleID)
        for continuation in subscriptionListeners.removeValue(forKey: handleID)?.values ?? [:].values {
            continuation.yield(.state(.unsubscribed))
            continuation.finish()
        }
    }

    func subscriptionState(_ handleID: UUID) -> DatabaseSubscriptionState {
        guard selections[handleID] != nil else { return .unsubscribed }
        guard let scope = handles[handleID] else { return .connecting }
        return states[scope] ?? .connecting
    }

    func subscriptionEvents(_ handleID: UUID) -> AsyncStream<DatabaseSubscriptionEvent> {
        AsyncStream { continuation in
            continuation.yield(.state(subscriptionState(handleID)))
            guard selections[handleID] != nil else { continuation.finish(); return }
            let listener = UUID()
            subscriptionListeners[handleID, default: [:]][listener] = continuation
            continuation.onTermination = { [weak self] _ in
                Task { await self?.removeSubscriptionListener(handleID, listener) }
            }
        }
    }

    private func removeSubscriptionListener(_ handle: UUID, _ listener: UUID) {
        subscriptionListeners[handle]?.removeValue(forKey: listener)
    }

    private func setState(_ scope: Int64, _ state: DatabaseSubscriptionState) {
        guard states[scope] != state else { return }
        states[scope] = state
        for (handle, name) in handles where name == scope {
            for continuation in subscriptionListeners[handle]?.values ?? [:].values { continuation.yield(.state(state)) }
        }
    }

    func rows(in table: String) throws -> [[String: JSONValue]] {
        try cInput(table) { table in try cInput("") { try bridgeValue(PebbleSyncRows(db, table, $0)) } }
    }

    func reader() async throws -> any DatabaseReader {
        let events = readerSessionTask == nil ? await auth.events() : nil
        guard let active = await auth.databaseSession, active.principal == principal,
              account == nil || account == active, !readerClosed else {
            throw PebbleError.accountMismatch
        }
        if let events, readerSessionTask == nil {
            try localDatabase.trackApplicationTables()
            try observeSharedDatabase()
            readerSessionTask = Task { [weak self] in
                for await _ in events {
                    guard !Task.isCancelled, let self else { break }
                    if await self.auth.databaseSession != active {
                        await self.closeReader()
                        return
                    }
                }
            }
        }
        return localDatabase.reader
    }

    func closeReader() {
        guard !readerClosed else { return }
        readerClosed = true
        stopAutomaticSync()
        readerSessionTask?.cancel()
        readerSessionTask = nil
        revisionTask?.cancel()
        syncSettingTask?.cancel()
        watchTask?.cancel()
        for watch in watches.values { watch.continuation.finish() }
        for listener in statusListeners.values { listener.finish() }
        statusListeners.removeAll()
        watches.removeAll()
        pendingWatches.removeAll()
        do { try localDatabase.close() }
        catch { notify(.failed(error.localizedDescription)) }
        databaseChanges.removeListener()
        syncSettingChanges.removeListener()
    }

    func userProfiles(_ ids: [String]) throws -> [String: CachedUserProfile] {
        guard !readerClosed else { throw PebbleError.accountMismatch }
        return try localDatabase.userProfiles(ids)
    }

    func storeUserProfiles(_ profiles: [UserProfile], removing ids: [String], checked: Int64) throws {
        guard !readerClosed else { throw PebbleError.accountMismatch }
        try localDatabase.storeUserProfiles(profiles, removing: ids, checked: checked)
    }

    func userAvatar(id: String, version: String, cutoff: Int64) throws -> Data? {
        guard !readerClosed else { throw PebbleError.accountMismatch }
        return try localDatabase.userAvatar(id: id, version: version, cutoff: cutoff)
    }

    func storeUserAvatar(_ data: Data, id: String, version: String) throws {
        guard !readerClosed else { throw PebbleError.accountMismatch }
        try localDatabase.storeUserAvatar(data, id: id, version: version)
    }

    func replaceSchema(_ schema: [String: JSONValue]) throws {
        let data = try JSONEncoder().encode(schema)
        try cInput(String(decoding: data, as: UTF8.self)) { try bridgeError(PebbleSyncReplaceSchema(db, $0)) }
        localDatabaseDidCommit()
    }

    func replaceRawTables(_ tables: [DatabaseRawTable]) throws {
        let data = try JSONEncoder().encode(tables)
        try cInput(String(decoding: data, as: UTF8.self)) { try bridgeError(PebbleSyncReplaceRawTables(db, $0)) }
        localDatabaseDidCommit()
    }

    func createRawTableCRUDTriggers(for table: String) throws {
        try cInput(table) { try bridgeError(PebbleSyncCreateRawTableCRUDTriggers(db, $0)) }
    }

    func writeTransaction(_ statements: [DatabaseSQL]) throws -> Int64 {
        let transaction = try localDatabase.write(statements)
        localDatabaseDidCommit()
        notifyLocalWrite(transaction)
        return transaction
    }

    func query(_ statement: DatabaseSQL) throws -> [[String: JSONValue]] {
        let result = try localDatabase.query(statement)
        if !result.isReadOnly { localDatabaseDidCommit() }
        notifyLocalWrite(result.transaction)
        return result.rows
    }

    private func notifyLocalWrite(_ transaction: Int64) {
        guard transaction != 0 else { return }
        PebbleSyncNotifyLocalWrite(db)
        if syncOnWrite && !automaticRequested { startAutomaticSync() }
        wake?.signal()
        if !enabled { publishCurrentStatus() }
    }

    func syncDownloadProgress() throws -> DatabaseSyncDownloadProgress? {
        let status: GoSyncStatus = try bridgeValue(PebbleSyncStatus(db))
        return enabled ? status.store.downloading : nil
    }

    func syncPriorities() throws -> [DatabaseSyncPriority] {
        let status: GoSyncStatus = try bridgeValue(PebbleSyncStatus(db))
        return status.store.priority_status
    }

    func syncStreams() throws -> [DatabaseSyncStreamStatus] {
        let status: GoSyncStatus = try bridgeValue(PebbleSyncStatus(db))
        return status.store.streams
    }

    func rows(in table: String, handleID: UUID) throws -> [[String: JSONValue]] {
        guard let scopeID = handles[handleID] else { return [] }
        return try cInput(table) { table in
            try cInput(String(scopeID)) { try bridgeValue(PebbleSyncStreamRows(db, table, $0)) }
        }
    }

    func events() throws -> AsyncStream<DatabaseEvent> {
        try observeSharedDatabase()
        return AsyncStream { continuation in
            let id = UUID()
            listeners[id] = continuation
            if reconnecting { continuation.yield(.connectionRetrying(true)) }
            continuation.onTermination = { [weak self] _ in Task { await self?.removeListener(id) } }
        }
    }

    func syncStatuses() throws -> AsyncStream<DatabaseSyncStatus> {
        try observeSharedDatabase()
        _ = try syncEnabled()
        let status: GoSyncStatus = try bridgeValue(PebbleSyncStatus(db))
        publishStatus(status)
        let id = UUID()
        let (stream, continuation) = AsyncStream<DatabaseSyncStatus>.makeStream(bufferingPolicy: .bufferingNewest(1))
        statusListeners[id] = continuation
        continuation.yield(status.publicStatus(enabled: enabled, retrying: reconnecting))
        continuation.onTermination = { [weak self] _ in Task { await self?.removeStatusListener(id) } }
        return stream
    }

    private func removeStatusListener(_ id: UUID) { statusListeners[id] = nil }

    private func publishStatus(_ status: GoSyncStatus) {
        let value = status.publicStatus(enabled: enabled, retrying: reconnecting)
        guard currentStatus != value else { return }
        currentStatus = value
        for listener in statusListeners.values { listener.yield(value) }
    }

    private func publishCurrentStatus() {
        if let status: GoSyncStatus = try? bridgeValue(PebbleSyncStatus(db)) { publishStatus(status) }
    }

    private func removeListener(_ id: UUID) { listeners.removeValue(forKey: id) }
    private func notify(_ event: DatabaseEvent) { for listener in listeners.values { listener.yield(event) } }

    private func setReconnecting(_ value: Bool) {
        guard reconnecting != value else { return }
        reconnecting = value
        notify(.connectionRetrying(value))
    }

    private func updateSubscriptionConnections(_ status: GoSyncStatus) {
        let retrying = status.download_error.retryable || status.download_error.status == 401 ||
            nextCredentialRetry != nil
        for scope in Set(handles.values) where retrying || states[scope] == .reconnecting {
            if let error = status.applied?.subscription_errors?[String(scope)] {
                setState(scope, .failed(error))
            } else {
                setState(scope, retrying ? .reconnecting : (status.applied == nil ? .connecting : .active))
            }
        }
    }

    func watch(_ query: DatabaseSQL) throws -> AsyncThrowingStream<[[String: JSONValue]], Error> {
        try observeSharedDatabase()
        let tables = try localDatabase.watchDependencies(query)
        let rows = try localDatabase.query(query).rows
        let id = UUID()
        let (stream, continuation) = AsyncThrowingStream<[[String: JSONValue]], Error>.makeStream(bufferingPolicy: .bufferingNewest(1))
        watches[id] = QueryWatch(query: query, tables: tables, rows: rows, continuation: continuation)
        continuation.yield(rows)
        continuation.onTermination = { [weak self] _ in Task { await self?.removeWatch(id) } }
        return stream
    }

    private func removeWatch(_ id: UUID) {
        watches[id] = nil
        pendingWatches.remove(id)
    }

    private func observeSharedDatabase() throws {
        guard !readerClosed else { throw PebbleError.accountMismatch }
        guard revisions == nil else { return }
        let (signals, continuation) = AsyncStream<Void>.makeStream(bufferingPolicy: .bufferingNewest(1))
        databaseChanges.listen { continuation.yield() }
        do { revisions = try localDatabase.revisions() }
        catch { continuation.finish(); throw error }
        revisionTask = Task { [weak self] in
            for await _ in signals {
                guard !Task.isCancelled else { break }
                _ = await self?.publishTableChanges()
                try? await Task.sleep(for: .milliseconds(30))
            }
        }
    }

    private func sharedSyncSettingDidChange() {
        guard !readerClosed else { return }
        do { _ = try syncEnabled() }
        catch { notify(.failed(error.localizedDescription)) }
    }

    private func localDatabaseDidCommit() {
        publishTableChanges()
        databaseChanges.post()
    }

    @discardableResult
    private func publishTableChanges() -> Bool {
        guard let previous = revisions, !readerClosed else { return true }
        do {
            let current = try localDatabase.revisions(since: previous)
            let schemaChanged = current.schema != previous.schema
            let changed = Set(current.tables.keys.filter { current.tables[$0] != previous.tables[$0] })
            if readerSessionTask != nil {
                if schemaChanged { try localDatabase.trackApplicationTables() }
                try localDatabase.notifyObservers(tables: changed, schemaChanged: schemaChanged)
            }
            revisions = current
            let managed = Set(changed.compactMap { table -> String? in
                if case .managed(let name) = table { return name }
                return nil
            })
            if !managed.isEmpty { notify(.tablesChanged(managed)) }
            if schemaChanged && !watches.isEmpty { watchSchemaChanged = true }
            for (id, watch) in watches where schemaChanged || !watch.tables.isDisjoint(with: changed) {
                pendingWatches.insert(id)
            }
            if !pendingWatches.isEmpty && watchTask == nil {
                watchTask = Task { [weak self] in
                    do { try await Task.sleep(for: .milliseconds(30)) }
                    catch { return }
                    await self?.refreshWatches()
                }
            }
            if current.crudSequence != previous.crudSequence {
                if automatic != nil {
                    PebbleSyncNotifyLocalWrite(db)
                    wake?.signal()
                } else if !enabled {
                    publishCurrentStatus()
                }
            }
            return true
        } catch {
            notify(.failed(error.localizedDescription))
            return false
        }
    }

    private func refreshWatches() {
        watchTask = nil
        let dirty = pendingWatches
        let schemaChanged = watchSchemaChanged
        pendingWatches.removeAll()
        watchSchemaChanged = false
        for id in dirty {
            guard var watch = watches[id] else { continue }
            do {
                if schemaChanged {
                    watch.tables = try localDatabase.watchDependencies(watch.query)
                }
                let rows = try localDatabase.query(watch.query).rows
                if rows != watch.rows {
                    watch.rows = rows
                    watch.continuation.yield(rows)
                }
                watches[id] = watch
            } catch {
                watch.continuation.finish(throwing: error)
                removeWatch(id)
            }
        }
    }

    func perform(_ mutation: DatabaseMutation) throws -> MutationResult {
        let kind: String
        let id: String
        switch mutation.operation {
        case "create":
            kind = "PUT"
            if let supplied = mutation.id, !supplied.isEmpty { id = supplied }
            else { id = try bridgeValue(PebbleSyncNewID()) }
        case "update", "delete":
            kind = mutation.operation == "update" ? "PATCH" : "DELETE"
            guard let supplied = mutation.id, !supplied.isEmpty else { throw PebbleError.database("修改需要记录 ID") }
            id = supplied
        default:
            throw PebbleError.database("该操作不支持离线 CRUD")
        }
        let transaction = try localDatabase.mutate(table: mutation.collection, id: id, operation: kind,
                                                   values: mutation.data ?? [:])
        localDatabaseDidCommit()
        notifyLocalWrite(transaction)
        notify(.applied(DatabaseSyncSummary(upserts: kind == "DELETE" ? 0 : 1, deletes: kind == "DELETE" ? 1 : 0)))
        return MutationResult(id: id, collection: mutation.collection, operation: mutation.operation, replayed: false)
    }

    func synchronize() async throws -> DatabaseSyncSummary {
        try requireSyncEnabled()
        let initial: GoSyncStatus = try bridgeValue(PebbleSyncStatus(db))
        requestAutomaticSync()
        let connection = connectionGeneration
        let pause = pauseGeneration
        try restartStream()
        return try await waitForSyncChange(timeout: .seconds(30), timeoutMessage: "等待同步检查点超时") {
            guard pause == pauseGeneration else { throw PebbleError.syncPaused }
            guard automatic != nil, connection == connectionGeneration else { throw PebbleError.unauthenticated }
            let status: GoSyncStatus = try bridgeValue(PebbleSyncStatus(db))
            if status.store.failed > initial.store.failed { throw PebbleError.database("有离线写入被服务端拒绝") }
            if let applied = status.applied, status.updates > initial.updates, status.store.queued == 0,
               status.store.target >= 0, applied.applied >= status.store.target {
                return applied.checkpoint_rows.since(initial.store.checkpoint_rows)
            }
            return nil
        }
    }

    /// Starts or wakes background synchronization without waiting for the network.
    func syncInBackground() throws {
        try requireSyncEnabled()
        requestAutomaticSync()
        PebbleSyncNotifyLocalWrite(db)
    }

    func syncFailures() throws -> [[String: JSONValue]] { try bridgeValue(PebbleSyncFailures(db)) }

    func requestCheckpoint() async throws -> DatabaseCheckpointRequest {
        try requireSyncEnabled()
        let connection = connectionGeneration
        let pause = pauseGeneration
        let generation = cacheGeneration
        let _: Bool = try await waitForSyncChange(timeout: .seconds(30), timeoutMessage: "等待同步连接超时") {
            guard pause == pauseGeneration else { throw PebbleError.syncPaused }
            guard automatic != nil, connection == connectionGeneration else {
                throw PebbleError.database("同步连接已断开")
            }
            return credentialToken == nil ? nil : true
        }
        try requireSyncEnabled()
        guard pause == pauseGeneration else { throw PebbleError.syncPaused }
        try Task.checkCancellation()
        let id: Int64
        do {
            id = try await Task.detached { [self] in
                try bridgeValue(PebbleSyncRequestCheckpoint(db, connection))
            }.value
        } catch {
            if pause != pauseGeneration { throw PebbleError.syncPaused }
            throw error
        }
        guard pause == pauseGeneration else { throw PebbleError.syncPaused }
        try Task.checkCancellation()
        guard connection == connectionGeneration else { throw PebbleError.database("同步连接已断开") }
        guard generation == cacheGeneration else { throw PebbleError.database("检查点已随缓存清空") }
        return DatabaseCheckpointRequest(id: id, generation: generation, coordinator: self)
    }

    func checkpointHasSynced(_ id: Int64, generation: UInt64, alreadySynced: Bool = false) throws -> Bool {
        guard generation == cacheGeneration else { throw PebbleError.database("检查点已随缓存清空") }
        if alreadySynced { return true }
        let status: GoSyncStatus = try bridgeValue(PebbleSyncStatus(db))
        return (status.store.confirmed_write_request ?? 0) >= id
    }

    func waitForCheckpoint(_ id: Int64, generation: UInt64, timeout: Duration?) async throws {
        let connection = connectionGeneration
        let pause = pauseGeneration
        let _: Bool = try await waitForSyncChange(timeout: timeout, timeoutMessage: "等待同步检查点超时") {
            if try checkpointHasSynced(id, generation: generation) { return true }
            guard enabled, pause == pauseGeneration else { throw PebbleError.syncPaused }
            guard automatic != nil, connection == connectionGeneration else {
                throw PebbleError.database("同步连接已断开")
            }
            let status: GoSyncStatus = try bridgeValue(PebbleSyncStatus(db))
            if let error = status.errorMessage { throw PebbleError.database(error) }
            return nil
        }
    }

    private func waitForSyncChange<Value>(timeout: Duration?, timeoutMessage: String,
                                          until ready: () throws -> Value?) async throws -> Value {
        try Task.checkCancellation()
        if let value = try ready() { return value }
        let id = UUID()
        let (stream, continuation) = AsyncThrowingStream<Void, Error>.makeStream(bufferingPolicy: .bufferingNewest(1))
        syncWaiters[id] = continuation
        let timer = timeout.map { duration in
            Task {
                do { try await Task.sleep(for: duration) }
                catch { return }
                continuation.finish(throwing: PebbleError.database(timeoutMessage))
            }
        }
        defer {
            timer?.cancel()
            syncWaiters[id] = nil
        }
        for try await _ in stream {
            try Task.checkCancellation()
            if let value = try ready() { return value }
        }
        throw CancellationError()
    }

    private func signalSyncWaiters() {
        for waiter in syncWaiters.values { waiter.yield() }
    }

    func clearCache(clearLocal: Bool, soft: Bool, discardPending: Bool) throws {
        let wasRunning = automatic != nil
        stopAutomaticSync()
        do {
            try bridgeError(PebbleSyncClear(db, clearLocal ? 1 : 0, soft ? 1 : 0, discardPending ? 1 : 0))
        } catch {
            if wasRunning { startAutomaticSync() }
            throw error
        }
        localDatabaseDidCommit()
        cacheGeneration &+= 1
        for scope in Set(handles.values) { setState(scope, .connecting) }
        handles.removeAll()
        states.removeAll()
        if let status: GoSyncStatus = try? bridgeValue(PebbleSyncStatus(db)) { publishStatus(status) }
    }

    func triggerResync(clearProgress: Bool, redownload: Bool) throws {
        try requireSyncEnabled()
        try resetSync {
            try bridgeError(PebbleSyncTriggerResync(db, clearProgress ? 1 : 0, redownload ? 1 : 0))
        }
    }

    private func resetSync(_ action: () throws -> Void) throws {
        PebbleSyncStop(db)
        do {
            try action()
            try restartStream()
        } catch {
            try? restartStream()
            throw error
        }
    }

    func syncEnabled() throws -> Bool {
        guard !readerClosed else { throw PebbleError.accountMismatch }
        observeSyncSetting()
        applySyncSetting(try localDatabase.syncEnabled())
        return enabled
    }

    func setSyncEnabled(_ value: Bool) throws {
        guard !readerClosed else { throw PebbleError.accountMismatch }
        observeSyncSetting()
        let changed = try localDatabase.setSyncEnabled(value)
        if value { automaticRequested = true }
        applySyncSetting(value)
        if value { connectIfEnabled() }
        if changed { syncSettingChanges.post() }
    }

    private func observeSyncSetting() {
        guard syncSettingTask == nil else { return }
        let (signals, continuation) = AsyncStream<Void>.makeStream(bufferingPolicy: .bufferingNewest(1))
        syncSettingChanges.listen { continuation.yield() }
        syncSettingTask = Task { [weak self] in
            for await _ in signals {
                guard !Task.isCancelled else { break }
                await self?.sharedSyncSettingDidChange()
            }
        }
    }

    private func requireSyncEnabled() throws {
        guard try syncEnabled() else { throw PebbleError.syncPaused }
    }

    private func applySyncSetting(_ value: Bool) {
        guard enabled != value else { return }
        enabled = value
        if value {
            connectIfEnabled()
            publishCurrentStatus()
        } else {
            pauseGeneration &+= 1
            for waiter in syncWaiters.values { waiter.finish(throwing: PebbleError.syncPaused) }
            disconnectSync()
        }
    }

    func startAutomaticSync() {
        guard !readerClosed else { return }
        do {
            _ = try syncEnabled()
            requestAutomaticSync()
        }
        catch { notify(.failed(error.localizedDescription)) }
    }

    private func requestAutomaticSync() {
        automaticRequested = true
        connectIfEnabled()
    }

    private func connectIfEnabled() {
        guard enabled, automaticRequested, automatic == nil, !readerClosed else { return }
        do { try observeSharedDatabase() }
        catch { notify(.failed(error.localizedDescription)) }
        let wake = SyncWake(databaseChanges: databaseChanges)
        self.wake = wake
        PebbleSyncSetWake(db, { context, dataChanged in
            guard let context else { return }
            let wake = Unmanaged<SyncWake>.fromOpaque(context).takeUnretainedValue()
            if dataChanged != 0 { wake.databaseChanges.post() }
            wake.signal()
        }, Unmanaged.passUnretained(wake).toOpaque())
        wake.signal()
        automatic = Task { [weak self] in
            for await _ in wake.stream {
                guard !Task.isCancelled else { break }
                guard let self, await self.tick() else { break }
            }
        }
        authChanges = Task { [auth] in
            let events = await auth.events()
            wake.signal()
            for await event in events {
                if Task.isCancelled { break }
                if case .userUpdated = event { continue }
                wake.signal()
            }
        }
    }

    func stopAutomaticSync() {
        automaticRequested = false
        disconnectSync()
    }

    private func disconnectSync() {
        guard automatic != nil else {
            publishCurrentStatus()
            return
        }
        connectionGeneration &+= 1
        automatic?.cancel()
        automatic = nil
        authChanges?.cancel()
        authChanges = nil
        credentialTimer?.cancel()
        credentialTimer = nil
        PebbleSyncSetWake(db, nil, nil)
        wake?.continuation.finish()
        wake = nil
        credentialToken = nil
        nextCredentialRetry = nil
        setReconnecting(false)
        PebbleSyncStop(db)
        publishCurrentStatus()
        signalSyncWaiters()
    }

    private func scheduleCredentialCheck(at deadline: ContinuousClock.Instant) {
        credentialTimer?.cancel()
        guard let wake else { return }
        credentialTimer = Task { [weak self] in
            do { try await ContinuousClock().sleep(until: deadline) }
            catch { return }
            await self?.credentialTimerFired(wake)
        }
    }

    private func credentialTimerFired(_ wake: SyncWake) {
        guard !Task.isCancelled else { return }
        credentialTimer = nil
        wake.signal()
    }

    private func restartStream(updateSubscriptions: Bool = false) throws {
        guard enabled, credentialToken != nil else { return }
        struct Options: Encodable {
            struct Streams: Encodable {
                let include_defaults: Bool
            }
            let streams: Streams
            let parameters: [String: JSONValue]
            let active_subscriptions: [Int64]
            let update_subscriptions: Bool
            let connection_generation: UInt64
        }
        let streams = Options.Streams(include_defaults: includeDefaultStreams)
        let data = try JSONEncoder().encode(Options(streams: streams, parameters: syncParameters,
                                                    active_subscriptions: Set(handles.values).sorted(),
                                                    update_subscriptions: updateSubscriptions,
                                                    connection_generation: connectionGeneration))
        try cInput(String(decoding: data, as: UTF8.self)) { try bridgeError(PebbleSyncStart(db, $0)) }
    }

    private func tick() async -> Bool {
        defer { signalSyncWaiters() }
        do {
            if let account, await auth.databaseSession != account {
                guard !Task.isCancelled else { return false }
                closeReader()
                return false
            }
            guard var credentials = await auth.currentSession, credentials.user.principal == principal else {
                if Task.isCancelled { return false }
                stopAutomaticSync()
                return false
            }
            if Task.isCancelled { return false }
            let status: GoSyncStatus = try bridgeValue(PebbleSyncStatus(db))
            if status.data_changes != dataChanges, publishTableChanges() {
                dataChanges = status.data_changes
            }
            setReconnecting(status.retrying || nextCredentialRetry != nil || status.needsCredentials)
            updateSubscriptionConnections(status)
            publishStatus(status)
            signalSyncWaiters()
            let refreshRequested = status.credential_warnings > credentialWarnings
            let usingCurrentToken = credentialToken == nil || credentialToken == credentials.accessToken
            if usingCurrentToken && (refreshRequested && credentialToken != nil || status.needsCredentials) ||
                credentials.expiresAt <= Int64(Date().timeIntervalSince1970) {
                if let retry = nextCredentialRetry, ContinuousClock.now < retry {
                    return !Task.isCancelled
                }
                do {
                    credentials = try await auth.refresh()
                } catch {
                    guard !Task.isCancelled else { return false }
                    if let account, await auth.databaseSession != account {
                        closeReader()
                        return false
                    }
                    nextCredentialRetry = ContinuousClock.now + .seconds(5)
                    if let nextCredentialRetry { scheduleCredentialCheck(at: nextCredentialRetry) }
                    if isRetryableSyncConnectionError(error) {
                        setReconnecting(true)
                        publishStatus(status)
                        return true
                    }
                    throw error
                }
                guard !Task.isCancelled else { return false }
                nextCredentialRetry = nil
            }
            if credentialToken != credentials.accessToken { nextCredentialRetry = nil }
            if credentialToken != credentials.accessToken || credentialTimer == nil {
                scheduleCredentialCheck(at: ContinuousClock.now + .seconds(max(0, Double(credentials.expiresAt) - Date().timeIntervalSince1970)))
            }
            credentialWarnings = status.credential_warnings
            guard !Task.isCancelled, credentials.user.principal == principal else { return false }
            if credentialToken != credentials.accessToken {
                let needsStart = credentialToken == nil
                try cInput(credentials.accessToken) { token in
                    try cInput(credentials.keyID) { keyID in
                        try cInput(credentials.signingKey) { key in try bridgeError(PebbleSyncCredentials(db, token, keyID, key)) }
                    }
                }
                credentialToken = credentials.accessToken
                do { if needsStart { try restartStream() } }
                catch { credentialToken = nil; throw error }
                return true
            }
            if let applied = status.applied, status.updates > updates {
                updates = status.updates
                let summary = applied.checkpoint_rows.since(lastAppliedRows)
                lastAppliedRows = applied.checkpoint_rows
                notify(.applied(summary))
                for scope in Set(handles.values) {
                    if let error = applied.subscription_errors?[String(scope)] {
                        setState(scope, .failed(error))
                        continue
                    }
                    setState(scope, status.download_error.retryable ? .reconnecting : .active)
                    for (handle, name) in handles where name == scope {
                        for continuation in subscriptionListeners[handle]?.values ?? [:].values {
                            continuation.yield(.applied(summary))
                        }
                    }
                }
            }
            if status.store.failed > failures {
                failures = status.store.failed
                notify(.failed("有离线写入被服务端拒绝，可在同步失败记录中查看"))
            }
            if let message = status.failureMessage, message != lastError {
                notify(.failed(message))
            }
            lastError = status.failureMessage
        } catch {
            if Task.isCancelled { return false }
            if credentialToken == nil, nextCredentialRetry == nil {
                scheduleCredentialCheck(at: ContinuousClock.now + .seconds(5))
            }
            if lastError != error.localizedDescription {
                lastError = error.localizedDescription
                notify(.failed(error.localizedDescription))
            }
        }
        return !Task.isCancelled
    }
}

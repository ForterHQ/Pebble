import Foundation
internal import PebbleBindings

actor RowStorage {
    let auth: AuthClient
    let deviceSchema: LocalSchema
    let accountSchema: LocalSchema
    private var device: LocalDatabase?
    private var account: LocalDatabase?
    private var generation: UInt64?
    private var isClosed = false

    init(auth: AuthClient, deviceSchema: LocalSchema, accountSchema: LocalSchema) {
        self.auth = auth
        self.deviceSchema = deviceSchema
        self.accountSchema = accountSchema
    }

    func openDevice() async throws {
        let store = try await LocalDatabase.open(service: auth.service(), generation: nil, schema: JSONEncoder().encode(deviceSchema))
        guard !isClosed else { store.close(); throw CancellationError() }
        device = store
    }

    func invalidateAccount(generation retired: UInt64) {
        if generation == retired { invalidateAccount() }
    }

    private func invalidateAccount() {
        account?.close()
        account = nil
        generation = nil
    }

    func close() {
        isClosed = true
        invalidateAccount()
        device?.close()
        device = nil
    }

    private func local(_ scope: RowScope) async throws -> LocalDatabase {
        guard !isClosed else { throw CancellationError() }
        if scope.storage == .device {
            guard let device else { throw CancellationError() }
            return device
        }
        guard let expected = scope.generation else { throw PebbleError.unauthenticated }
        let active = try await auth.activeGeneration()
        guard active == expected else { throw PebbleError.accountMismatch }
        if let account, generation == expected { return account }
        let store = try await LocalDatabase.open(service: auth.service(), generation: expected,
                                                 schema: JSONEncoder().encode(accountSchema))
        let latest = try? await auth.activeGeneration()
        guard !isClosed, latest == expected else { store.close(); throw PebbleError.accountMismatch }
        if let account, generation == expected { store.close(); return account }
        invalidateAccount()
        account = store
        generation = expected
        return store
    }

    func replica(_ scope: RowScope) async throws -> PebbleReplica {
        guard !isClosed else { throw CancellationError() }
        guard let generation = scope.generation else { throw PebbleError.unauthenticated }
        do { return try await auth.service().replicaFor(generation: generation) }
        catch { throw translate(error) }
    }

    private func validate(_ steps: [DataStatement], scope: RowScope) throws {
        guard !steps.isEmpty else { throw PebbleError.invalidArgument("事务至少需要一步") }
        for step in steps {
            if case .plan = step.source, step.scope != scope {
                throw PebbleError.invalidArgument("一笔事务只能使用同一数据库和同一账号的操作")
            }
        }
    }

    func read(_ steps: [DataStatement], scope: RowScope) async throws -> [[Row]] {
        try validate(steps, scope: scope)
        do {
            let synced = scope.storage == .synced ? try await replica(scope) : nil
            let statements = try steps.map { try $0.compile(replica: synced) }
            let result = if let synced {
                try await synced.querySnapshot(statements: statements)
            } else {
                try await local(scope).readSnapshot(statements)
            }
            if scope.storage == .account, try await auth.activeGeneration() != scope.generation {
                throw PebbleError.accountMismatch
            }
            let rows = result.map { rowsFromNative($0, replica: synced) }
            for (step, result) in zip(steps, rows) { try step.checkCardinality(result.count) }
            return rows
        } catch { throw translate(error) }
    }

    func write(_ steps: [DataStatement], scope: RowScope) async throws -> RowTransactionResult {
        try validate(steps, scope: scope)
        if scope.storage == .synced {
            let replica = try await replica(scope)
            let token = SqlCancellation()
            var sources: [AssetSource] = []
            let native = try steps.map { try $0.assetStep(&sources) }
            do {
                let result = try await withTaskCancellationHandler {
                    try await replica.writeAssetSteps(steps: native, cancel: token, assets: sources)
                } onCancel: { token.cancel() }
                return .init(results: result.results.map { rowsFromNative($0, replica: replica) },
                             transactionID: result.transaction == 0 ? nil : result.transaction,
                             changedRows: result.changedRows)
            } catch { throw translate(error) }
        }
        do {
            let store = try await local(scope)
            let result = try await store.writeRows(steps.map { try $0.nativeStep() })
            return .init(results: result.results.map(rowsFromNative), transactionID: nil, changedRows: result.changedRows)
        } catch { throw translate(error) }
    }

    func observe(_ step: DataStatement, scope: RowScope) async throws -> RowsStream {
        try validate([step], scope: scope)
        let synced = scope.storage == .synced ? try await replica(scope) : nil
        let statement = try step.compile(replica: synced)
        guard let synced else {
            let stream = try await local(scope).watch(statement)
            return RowsStream(bufferingPolicy: .bufferingNewest(1)) { output in
                let task = Task {
                    do {
                        for try await rows in stream { output.yield(rowsFromNative(rows)) }
                        output.finish()
                    } catch { output.finish(throwing: error) }
                }
                output.onTermination = { _ in task.cancel() }
            }
        }
        let observer = try synced.watchSnapshot(statements: [statement])
        return RowsStream(bufferingPolicy: .bufferingNewest(1)) { output in
            let task = Task {
                defer { observer.cancel() }
                do {
                    while !Task.isCancelled, let result = try await observer.next() {
                        output.yield(result.flatMap { rowsFromNative($0, replica: synced) })
                    }
                    output.finish()
                } catch { output.finish(throwing: translate(error)) }
            }
            output.onTermination = { _ in observer.cancel(); task.cancel() }
        }
    }
}


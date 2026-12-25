import Foundation
internal import PebbleBindings

/// 本地事务回执。等待超时只结束等待，队列仍由同步引擎管理。
@MainActor public struct WriteReceipt {
    public let transactionID: Int64?
    public let changedCount: UInt64
    let database: Database
    let scope: RowScope

    /// 查询已持久化的事务状态。
    public func status() async throws -> ModelSyncState {
        guard database.scope == scope, !database.closed else { throw PebbleError.accountMismatch }
        guard let id = transactionID else { return scope.storage == .synced ? .synced : .localOnly }
        return try await database.transactionStatus(id)
    }
    /// 等待服务器确认或返回拒绝、取消和超时错误。
    public func waitForSync(timeout: Duration = .seconds(30)) async throws {
        let clock = ContinuousClock()
        let end = clock.now.advanced(by: timeout)
        while true {
            try Task.checkCancellation()
            switch try await status() {
            case .synced, .localOnly: return
            case .conflict: throw ModelError.conflict
            case .cancelled: throw CancellationError()
            case .rejected: throw ModelError.syncRejected(transactionID ?? 0)
            case .blocked:
                if let id = transactionID, try await database.failed(id, scope: scope) {
                    throw ModelError.syncRejected(id)
                }
            default: break
            }
            guard clock.now < end else { throw ModelError.timeout }
            try await clock.sleep(until: Swift.min(end, clock.now.advanced(by: .milliseconds(150))))
        }
    }
}

public struct ImportResult {
    public fileprivate(set) var insertedCount = 0
    public fileprivate(set) var failedCount = 0
    public fileprivate(set) var committedBatches = 0
    public fileprivate(set) var errors: [Error] = []
}

@MainActor
private struct ModelStep {
    var plan: RowPlan
    var key: ObjectKey?
    var references: [ObjectKey] = []
    var finish: ((ModelRecord) -> Void)?
}

/// 批量写入只声明要更改的字段。数值增量在 Rust 的写事务内计算。
@dynamicMemberLookup @MainActor public final class ModelPatch<M: PebbleEntity> {
    let local: Bool
    var values: [String: Value] = [:]
    var increments: [String: Value] = [:]
    var error: Error?
    init(local: Bool) { self.local = local }
    public subscript<V: Codable>(dynamicMember path: KeyPath<M, V>) -> V? {
        get {
            guard let field = M.modelSchema.column(path), let raw = values[field.name] else { return nil }
            return try? ModelCodec.decode(V.self, raw)
        }
        set {
            guard let field = M.modelSchema.column(path), field.writable else {
                error = ModelError.invalidQuery("字段不可写")
                return
            }
            do {
                let encoded = try ModelCodec.encode(newValue, local: local)
                values[field.name] = try field.write(encoded, local: local)
            } catch { self.error = error }
        }
    }
    /// 在数据库中将该列增加指定值，负数表示扣减。
    public func increment<N: Numeric & Codable>(_ path: KeyPath<M, N>, by amount: N) {
        guard let field = M.modelSchema.column(path), field.writable, [.integer, .number].contains(field.kind) else {
            error = ModelError.invalidQuery("需要可写的数值字段")
            return
        }
        do { increments[field.name] = try ModelCodec.encode(amount, local: local) } catch { self.error = error }
    }
}

extension ModelColumn {
    func write(_ value: Value, local: Bool) throws -> Value {
        guard value != .null else { return .null }
        if local && kind.json { return try .sqliteJSON(value) }
        return value
    }
}

/// 一个作用域内的多表写入计划。闭包结束后统一提交。
@MainActor public final class ModelTransaction {
    let database: Database
    let scope: RowScope
    private var steps: [ModelStep] = []
    private var errors: [FieldIssue] = []
    private var failure: Error?
    private var objects = Set<ObjectIdentifier>()
    private var releases: [() -> Void] = []
    fileprivate var saved: [ObjectKey: any PebbleEntity] = [:]
    private var index = 0

    init(database: Database) {
        self.database = database
        scope = database.scope
    }

    /// 保存新建或编辑的模型，在提交前合并同一个草稿的重复引用。
    public func save<M: PebbleEntity>(_ draft: ModelDraft<M>) {
        guard objects.insert(ObjectIdentifier(draft)).inserted else { return }
        defer { index += 1 }
        do {
            try database.validate(M.self, scope: scope)
            try draft._record.check()
            guard draft._record.database === database, !draft.busy else { throw ModelError.invalidated }
            let issues = draft.issues(index: index)
            guard issues.isEmpty else {
                errors += issues
                return
            }
            let key = ObjectKey(table: M.tableName, id: draft.id)
            let submitted = draft._record.copy()
            var request = RowPlan(table: M.tableName)
            request.model = true
            request.blobs = M.modelSchema.fields.filter { $0.kind == .blob }.map(\.name)
            request.columns = "*"
            request.cardinality = .init(min: 1, max: 1)
            request.action = draft.isNew ? "insert" : "update"
            var values: [String: Value] = [:]
            var references: [ObjectKey] = []
            let changed = Set(draft.changedFields)
            for column in M.modelSchema.fields where column.writable && (draft.isNew || changed.contains(column.name)) {
                let name = column.name
                guard let raw = submitted.cells[name]?.raw else { continue }
                if draft.isNew && raw == .null { continue }
                if let target = column.target {
                    references += submitted.ids(name).map { ObjectKey(table: target.tableName, id: $0) }
                }
                if !draft.isNew, let cell = draft.baseline.cells[name] {
                    request.expected[name] = cell.stored ?? cell.raw
                    if submitted.cells[name]?.mergeRelation == true && scope.storage == .synced {
                        request.merge_relations.append(name)
                    }
                }
                values[name] = try column.write(raw, local: scope.storage != .synced)
            }
            if draft.isNew {
                values["id"] = .string(draft.id)
            } else {
                request.filters = [.eq("id", .string(draft.id))]
                if values.isEmpty { request.action = "select" }
            }
            request.values = [values]
            let step = ModelStep(plan: request, key: key, references: references) { record in
                for field in record.schema.fields where field.target != nil && submitted.cells[field.name]?.links != nil
                {
                    guard let target = field.target else { continue }
                    record.cells[field.name]?.links = record.ids(field.name).compactMap { id in
                        record.database?.cache[ObjectKey(table: target.tableName, id: id)]?.model
                    }
                }
                draft.committed(record, submitted: submitted)
            }
            steps.append(step)
            draft.busy = true
            releases.append { draft.busy = false }
        } catch { failure = error }
    }
    /// 将同一数据库内的一组草稿加入事务。
    public func save<M: PebbleEntity>(_ drafts: [ModelDraft<M>]) { for draft in drafts { save(draft) } }
    /// 删除一个已有对象。
    public func delete<M: PebbleEntity>(_ model: M) {
        guard model._record.database === database, model.isValid else {
            failure = ModelError.invalidated
            return
        }
        delete(M.self, id: model.id)
    }
    /// 通过稳定 ID 删除。
    public func delete<M: PebbleEntity>(_ type: M.Type, id: String) {
        let query = database.from(type).filterID([id])
        add(query, action: "delete", count: nil)
    }
    /// 批量条件删除，可在事务中断言受影响行数。
    public func delete<M: PebbleEntity>(_ query: ModelQuery<M>, requireChangedCount: Int? = nil) {
        add(query, action: "delete", count: requireChangedCount)
    }
    /// 批量修改，匹配行数不满足要求时整笔回滚。
    public func update<M: PebbleEntity>(
        _ query: ModelQuery<M>, requireChangedCount: Int? = nil,
        _ edit: (ModelPatch<M>) throws -> Void
    ) rethrows {
        let patch = ModelPatch<M>(local: scope.storage != .synced)
        try edit(patch)
        if let error = patch.error {
            failure = error
            return
        }
        add(query, action: "update", count: requireChangedCount, patch: patch)
    }
    private func add<M: PebbleEntity>(_ query: ModelQuery<M>, action: String, count: Int?, patch: ModelPatch<M>? = nil)
    {
        do {
            guard query.database === database else { throw PebbleError.accountMismatch }
            var plan = try query.prepared()
            guard query.cursor == nil else { throw ModelError.invalidQuery("游标只用于读取分页") }
            guard !plan.filters.isEmpty else { throw ModelError.invalidQuery("请先筛选目标记录，删除全部使用 deleteAll()") }
            plan.action = action
            plan.columns = action == "update" ? "*" : "id"
            if let count {
                guard count >= 0 else { throw ModelError.invalidQuery("行数不能为负数") }
                plan.cardinality = .init(min: count, max: count)
            }
            if let patch {
                plan.values = [patch.values]
                plan.increments = patch.increments
            }
            steps.append(.init(plan: plan))
        } catch { failure = error }
    }

    private func ordered() throws -> [ModelStep] {
        var positions: [ObjectKey: Int] = [:]
        for (index, step) in steps.enumerated() where step.plan.action == "insert" {
            if let key = step.key {
                guard positions.updateValue(index, forKey: key) == nil else { throw ModelError.conflict }
            }
        }
        var sorted: [ModelStep] = []
        var visited = Set<Int>()
        var visiting = Set<Int>()
        func visit(_ index: Int) throws {
            guard !visited.contains(index) else { return }
            guard visiting.insert(index).inserted else { throw ModelError.invalidQuery("新建对象之间存在循环依赖") }
            for reference in steps[index].references {
                if let dependency = positions[reference] { try visit(dependency) }
            }
            visiting.remove(index)
            visited.insert(index)
            sorted.append(steps[index])
        }
        for index in steps.indices { try visit(index) }
        return sorted
    }

    fileprivate func release() {
        for release in releases { release() }
        releases.removeAll()
    }
    fileprivate func commit() async throws -> WriteReceipt {
        if let failure { throw failure }
        if !errors.isEmpty { throw ModelError.validationFailed(errors) }
        let ordered = try ordered()
        guard database.scope == scope else { throw PebbleError.accountMismatch }
        if ordered.isEmpty {
            return WriteReceipt(transactionID: nil, changedCount: 0, database: database, scope: scope)
        }
        // 同表相邻的新增共享一次计划编译与回读，保留拓扑顺序和每个草稿的提交回调。
        var plans: [RowPlan] = []
        var insertCallbacks: [ObjectKey: (ModelRecord) -> Void] = [:]
        for step in ordered {
            if step.plan.action == "insert", let key = step.key {
                insertCallbacks[key] = step.finish
                if let last = plans.indices.last, plans[last].action == "insert", plans[last].table == step.plan.table {
                    plans[last].values.append(contentsOf: step.plan.values)
                    let count = plans[last].values.count
                    plans[last].cardinality = .init(min: count, max: count)
                    continue
                }
            }
            plans.append(step.plan)
        }
        let statements = plans.map { DataStatement(source: .plan($0), scope: scope) }
        let result: RowTransactionResult
        do { result = try await database.storage.write(statements, scope: scope) } catch let error as PebbleError {
            if error.message.contains("2 MiB") { throw ModelError.transactionTooLarge }
            if error.message.contains("行数") { throw ModelError.conflict }
            throw error
        }
        guard database.scope == scope, !database.closed else { throw PebbleError.accountMismatch }
        var stepIndex = 0
        for (plan, rows) in zip(plans, result.results) {
            let step = ordered[stepIndex]
            stepIndex += plan.action == "insert" ? plan.values.count : 1
            let table = plan.table
            guard let type = database.models[table] else { throw ModelError.modelNotRegistered(table) }
            for row in rows {
                guard case .text(let id) = row["id"] else { throw PebbleError.invalidResponse }
                let key = ObjectKey(table: table, id: id)
                if step.plan.action == "delete" {
                    database.cache[key]?.model?._record.state = .deleted
                } else if step.finish != nil || database.cache[key]?.model != nil {
                    let record = try database.readRecord(type, row: row, scope: scope)
                    let model = database.register(type, record: record)
                    let finish = plan.action == "insert" ? insertCallbacks[key] : step.finish
                    finish?(model._record)
                    saved[key] = model
                }
                if result.transactionID != nil && step.plan.action != "select" {
                    database.cache[key]?.model?._record.syncState = .pending
                }
            }
        }
        return WriteReceipt(
            transactionID: result.transactionID, changedCount: result.changedRows, database: database, scope: scope)
    }
}

extension Database {
    /// 原子提交一组模型操作并返回可等待的回执。
    @discardableResult
    public func transaction(_ build: (ModelTransaction) throws -> Void) async throws -> WriteReceipt {
        let tx = ModelTransaction(database: self)
        defer { tx.release() }
        try build(tx)
        return try await tx.commit()
    }
    /// 新对象使用 INSERT，已有对象只保存变化字段。
    @discardableResult
    public func save<M: PebbleEntity>(_ draft: ModelDraft<M>) async throws -> M {
        try await save([draft])[0]
    }
    /// 批量提交，按传入顺序返回已提交的实时对象。
    @discardableResult
    public func save<M: PebbleEntity>(_ drafts: [ModelDraft<M>]) async throws -> [M] {
        let tx = ModelTransaction(database: self)
        defer { tx.release() }
        tx.save(drafts)
        _ = try await tx.commit()
        return try drafts.map {
            guard let model = tx.saved[.init(table: M.tableName, id: $0.id)] as? M else {
                throw ModelError.recordNotFound
            }
            return model
        }
    }
    /// 在独立编辑副本上修改，成功后刷新原实例。
    @discardableResult
    public func update<M: PebbleEntity>(_ model: M, _ edit: (M.Draft) throws -> Void) async throws -> M {
        let draft = try model.edit()
        try edit(draft)
        return try await save(draft)
    }
    /// 原子删除指定记录。
    @discardableResult public func delete<M: PebbleEntity>(_ model: M) async throws -> WriteReceipt {
        try await transaction { $0.delete(model) }
    }
    /// 按主键删除。
    @discardableResult public func delete<M: PebbleEntity>(_ type: M.Type, id: String) async throws -> WriteReceipt {
        try await transaction { $0.delete(type, id: id) }
    }
    /// 原子删除一组对象。
    @discardableResult public func delete<M: PebbleEntity>(_ models: [M]) async throws -> WriteReceipt {
        guard models.allSatisfy({ $0._record.database === self && $0.isValid }) else { throw ModelError.invalidated }
        return try await from(M.self).filterID(models.map { $0.id }).delete()
    }
    /// 分批提交大批量数据，每批独立回滚，取消时保留之前已完成的批次。
    public func importMany<M: PebbleEntity>(_ drafts: [ModelDraft<M>], batchSize: Int = 500) async throws
        -> ImportResult
    {
        guard batchSize > 0 else { throw ModelError.invalidQuery("批次大小必须大于零") }
        var result = ImportResult()
        for start in stride(from: 0, to: drafts.count, by: batchSize) {
            try Task.checkCancellation()
            let batch = Array(drafts[start...].prefix(batchSize))
            do {
                try await save(batch)
                result.insertedCount += batch.count
                result.committedBatches += 1
            } catch is CancellationError { throw CancellationError() } catch {
                result.failedCount += batch.count
                result.errors.append(error)
            }
        }
        return result
    }
    /// 重新打开客户端后按本机事务号获取当前账号的同步结果。
    public func transactionStatus(_ id: Int64) async throws -> ModelSyncState {
        guard kind == .synced else { return .localOnly }
        let expected = scope
        let data = try await storage.replica(expected).modelStatus(transaction: id)
        guard expected == scope, !closed else { throw PebbleError.accountMismatch }
        guard let first = try JSONDecoder().decode([ModelStatus].self, from: data).first else {
            throw ModelError.recordNotFound
        }
        return first.state
    }
    func failed(_ id: Int64, scope: RowScope) async throws -> Bool {
        try await storage.replica(scope).uploadFailures(limit: 1000).contains { $0.transaction == String(id) }
    }
}

extension ModelQuery {
    /// 批量修改筛选结果。
    @discardableResult public func update(_ edit: (ModelPatch<M>) throws -> Void) async throws -> WriteReceipt {
        try await database.transaction { try $0.update(self, edit) }
    }
    /// 删除筛选后的记录。
    @discardableResult public func delete() async throws -> WriteReceipt {
        try await database.transaction { $0.delete(self) }
    }
    /// 删除当前本地范围内本表的所有记录。
    @discardableResult public func deleteAll() async throws -> WriteReceipt {
        guard plan.filters.isEmpty, plan.limit == nil, plan.offset == nil, cursor == nil else {
            throw ModelError.invalidQuery("筛选后使用 delete()")
        }
        return try await changing { $0.plan.filters.append(.not(.is("id", .null))) }.delete()
    }
}

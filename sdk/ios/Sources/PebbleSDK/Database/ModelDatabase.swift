import Foundation
import Observation
internal import PebbleBindings

struct ObjectKey: Hashable {
    let table: String
    let id: String
}

@MainActor
final class WeakEntity {
    weak var model: (any PebbleEntity)?
    let token = UUID()
    init(_ model: any PebbleEntity) { self.model = model }
}

@MainActor @Observable
final class ModelTransfers {
    var items: [String: AssetTransfer] = [:]
}

struct ModelStatus: Decodable {
    let transaction: Int64
    let table: String
    let id: String
    let state: ModelSyncState
}

extension Database {
    static func validateSchema(_ models: [any PebbleEntity.Type], synced: Bool) throws {
        var names = Set<String>()
        for model in models {
            let schema = model.modelSchema
            guard names.insert(schema.table.lowercased()).inserted else {
                throw ModelError.schemaMismatch(schema.table)
            }
            var columns: Set<String> = ["id"]
            var fieldIDs = Set<String>()
            for field in schema.fields {
                if let id = field.fieldID, !id.isEmpty, !fieldIDs.insert(id).inserted {
                    throw ModelError.schemaMismatch(schema.table + "." + field.name)
                }
                guard columns.insert(field.name.lowercased()).inserted,
                    synced ? field.kind != .blob : !field.kind.file
                else {
                    throw ModelError.schemaMismatch("\(schema.table).\(field.name)")
                }
                if let target = field.target, !models.contains(where: { $0 == target }) {
                    throw ModelError.modelNotRegistered(target.tableName)
                }
            }
        }
    }
    func validate(_ type: any PebbleEntity.Type, scope expected: RowScope) throws {
        guard !closed else { throw ModelError.invalidated }
        guard scope == expected else { throw PebbleError.accountMismatch }
        guard kind == .device || scope.generation != nil else { throw PebbleError.unauthenticated }
        guard models[type.tableName] == type else { throw ModelError.modelNotRegistered(type.tableName) }
    }

    func invalidate() {
        epoch &+= 1
        for entry in cache.values {
            guard let record = entry.model?._record else { continue }
            record.state = .invalidated
            for cell in record.cells.values { cell.links = nil }
        }
        cache.removeAll()
        for task in subscriptions.values { task.cancel() }
        subscriptions.removeAll()
        pendingTables.removeAll()
        refreshTask?.cancel()
        refreshTask = nil
        statusTask?.cancel()
        statusTask = nil
        statuses.removeAll()
        transferStore.items.removeAll()
    }

    func readRecord(_ type: any PebbleEntity.Type, row: Row, scope: RowScope) throws -> ModelRecord {
        guard case .text(let id) = row["id"] else { throw ModelError.schemaMismatch(type.tableName + ".id") }
        let record = ModelRecord(id: id, database: self, schema: type.modelSchema, scope: scope)
        try record.read(row)
        return record
    }

    func register(_ type: any PebbleEntity.Type, record: ModelRecord) -> any PebbleEntity {
        let key = ObjectKey(table: type.tableName, id: record.id)
        if let existing = cache[key]?.model {
            existing._record.apply(record)
            return existing
        }
        let model = type.init(_record: record)
        let entry = WeakEntity(model)
        cache[key] = entry
        record.syncState = statuses[key] ?? (kind == .synced ? .synced : .localOnly)
        record.lease = { [weak self, token = entry.token] in
            Task { @MainActor in
                guard let self, self.cache[key]?.token == token else { return }
                self.cache[key] = nil
                self.schedule(key.table)
            }
        }
        schedule(key.table)
        return model
    }

    // 将同一事件循环内的新增和释放合并为一次订阅调整。
    func schedule(_ table: String) {
        pendingTables.insert(table)
        guard refreshTask == nil else { return }
        refreshTask = Task { [weak self] in
            guard let self, !Task.isCancelled else { return }
            self.refreshTask = nil
            let tables = self.pendingTables
            self.pendingTables.removeAll()
            for table in tables { self.subscribe(table) }
            if self.cache.isEmpty {
                self.statusTask?.cancel()
                self.statusTask = nil
            } else if self.kind == .synced && self.statusTask == nil {
                self.watchStatus()
            }
        }
    }

    func subscribe(_ table: String) {
        subscriptions.removeValue(forKey: table)?.cancel()
        let ids = cache.compactMap { key, entry in key.table == table && entry.model != nil ? key.id : nil }.sorted()
        guard !ids.isEmpty, let type = models[table] else { return }
        let expected = scope
        let stream = from(table).filter(RowFilter(op: "ids", field: "id", value: .array(ids.map(Value.string)))).watch()
        subscriptions[table] = Task { [weak self] in
            do {
                for try await rows in stream {
                    guard let self, !Task.isCancelled, self.scope == expected else { return }
                    var missing = Set(ids)
                    var reloads: [String: [ModelRecord]] = [:]
                    for row in rows {
                        let record = try self.readRecord(type, row: row, scope: expected)
                        missing.remove(record.id)
                        let key = ObjectKey(table: table, id: record.id)
                        guard let model = self.cache[key]?.model else { continue }
                        let reload = model._record.schema.fields.filter {
                            $0.target != nil && model._record.cells[$0.name]?.links != nil
                                && model._record.ids($0.name) != record.ids($0.name)
                        }
                        model._record.apply(record)
                        for field in reload {
                            reloads[field.name, default: []].append(model._record)
                        }
                    }
                    for (name, owners) in reloads {
                        guard !Task.isCancelled, let field = type.modelSchema.field(name) else { return }
                        try await self.load(owners, field: field)
                    }
                    guard !Task.isCancelled, self.scope == expected else { return }
                    for id in missing {
                        let record = self.cache[.init(table: table, id: id)]?.model?._record
                        if record?.state == .available {
                            record?.state = self.kind == .synced ? .unavailable : .deleted
                        }
                    }
                }
            } catch {
                guard !Task.isCancelled, let self, self.scope == expected else { return }
                for id in ids { self.cache[.init(table: table, id: id)]?.model?._record.state = .unavailable }
            }
        }
    }

    func watchStatus() {
        let expected = scope
        statusTask = Task { [weak self, storage] in
            do {
                let replica = try await storage.replica(expected)
                let observer = try replica.statusObservation()
                while !Task.isCancelled {
                    _ = try await observer.next()
                    guard self != nil else { return }
                    try await self?.updateStatus(expected)
                }
            } catch { return }
        }
    }

    func updateStatus(_ expected: RowScope) async throws {
        guard kind == .synced else { return }
        let replica = try await storage.replica(expected)
        let data = try await replica.modelStatus(transaction: nil)
        let states = try JSONDecoder().decode([ModelStatus].self, from: data)
        guard expected == scope, !closed else { throw PebbleError.accountMismatch }
        var next: [ObjectKey: ModelSyncState] = [:]
        for item in states { next[.init(table: item.table, id: item.id)] = item.state }
        statuses = next
        for (key, entry) in cache {
            guard let record = entry.model?._record else { continue }
            let state = next[key] ?? .synced
            if record.syncState != state { record.syncState = state }
        }
        if models.values.contains(where: { $0.modelSchema.fields.contains { $0.kind.file } }) {
            let items = try JSONDecoder().decode([AssetTransfer].self, from: try await replica.assetTransfers())
            guard expected == scope, !closed else { return }
            transferStore.items = Dictionary(uniqueKeysWithValues: items.map { ($0.assetID, $0) })
        }
    }

    /// 从当前数据库加载指定 ID 的可观察对象。
    public func get<M: PebbleEntity>(_ type: M.Type, id: String) async throws -> M? {
        try await from(type).filterID([id]).first()
    }
    /// 按输入 ID 顺序返回本地可见的对象。
    public func getMany<M: PebbleEntity>(_ type: M.Type, ids: [String]) async throws -> [M] {
        let values = try await from(type).filterID(ids).fetch()
        let indexed = Dictionary(uniqueKeysWithValues: values.map { ($0.id, $0) })
        return ids.compactMap { indexed[$0] }
    }
    /// 开始类型安全查询，绑定当前账号。
    public func from<M: PebbleEntity>(_ type: M.Type) -> ModelQuery<M> {
        ModelQuery(database: self, scope: scope)
    }
    /// 从当前数据库重新读取已持有的对象。
    public func refresh<M: PebbleEntity>(_ model: M) async throws {
        guard model._record.database === self else { throw PebbleError.accountMismatch }
        try validate(M.self, scope: model._record.scope)
        if try await get(M.self, id: model.id) == nil { model._record.state = .unavailable }
    }
    /// 批量加载单关联或多关联，不改变原始 ID。
    public func load<M: PebbleEntity, V>(_ model: M, _ path: KeyPath<M, V>) async throws {
        guard model._record.database === self else { throw PebbleError.accountMismatch }
        try model._record.check()
        guard let field = M.modelSchema.column(path), field.target != nil else {
            throw ModelError.invalidQuery("未声明关联")
        }
        try await load([model._record], field: field)
    }

    func load(_ owners: [ModelRecord], field: ModelColumn) async throws {
        guard let target = field.target, let expected = owners.first?.scope else { return }
        try validate(target, scope: expected)
        let ids = Set(owners.flatMap { $0.ids(field.name) })
        for owner in owners { owner.cells[field.name]?.loading = true }
        defer { for owner in owners { owner.cells[field.name]?.loading = false } }
        var linked: [String: any PebbleEntity] = [:]
        if !ids.isEmpty {
            let rows = try await from(target.tableName)
                .filter(RowFilter(op: "ids", field: "id", value: .array(ids.sorted().map(Value.string))))
                .execute().value
            try validate(target, scope: expected)
            for row in rows {
                let record = try readRecord(target, row: row, scope: expected)
                linked[record.id] = register(target, record: record)
            }
        }
        for owner in owners {
            owner.cells[field.name]?.links = owner.ids(field.name).compactMap { linked[$0] }
        }
    }
}

@MainActor
public struct Backlink<M: PebbleEntity> {
    let record: ModelRecord
    let field: ModelColumn?
    /// 查询反向关联对象，允许继续增加条件。
    public func query() throws -> ModelQuery<M> {
        try record.check()
        guard let database = record.database, let field else { throw ModelError.invalidated }
        var q = database.from(M.self)
        let id = Value.string(record.id)
        q.plan.filters.append(field.kind == .relationArray ? .contains(field.name, [id]) : .eq(field.name, id))
        return q
    }
    /// 获取反向关联的可见对象。
    public func fetch() async throws -> [M] { try await query().fetch() }
    /// 获取关联数量。
    public func count() async throws -> Int64 { try await query().count() }
    /// 为反向关联增加条件。
    public func filter(_ predicate: (M.Fields) -> ModelPredicate) throws -> ModelQuery<M> {
        try query().filter(predicate)
    }
}

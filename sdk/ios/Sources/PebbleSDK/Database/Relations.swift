import Foundation

/// 一次关联计数及其口径。同步库仅缓存部分记录时，副本计数可能小于服务端摘要。
public struct RelationCount: Sendable, Equatable {
    public enum Source: Sendable, Equatable {
        case local
        case replica
        case serverSnapshot
    }

    public let value: Int64?
    public let source: Source
}

@MainActor
public struct ToOne<T: PebbleEntity> {
    let record: ModelRecord
    let name: String

    /// 单关联的 ID。读取属性不会查询目标表。
    public var id: String? { record.valid ? record.ids(name).first : nil }

    /// 当前仍在内存中的目标。需要时可使用 get 重新读取。
    public var loaded: T? { record.one(name, as: T.self) }

    public var state: RelationState {
        guard record.valid, record.state == .available else { return .unavailable }
        guard id != nil else { return .empty }
        if loaded != nil { return .loaded }
        if record.cells[name]?.loading == true { return .loading }
        return record.cells[name]?.missingLink == true ? .unavailable : .unloaded
    }

    private func query() throws -> ModelQuery<T> {
        try record.check()
        guard let database = record.database else { throw ModelError.invalidated }
        var query = database.from(T.self)
        query.plan.reference = .init(owner_table: record.schema.table, owner_id: record.id, field: name)
        return query.limit(1)
    }

    /// 从当前数据库读取关联目标。未设置关联或目标未下发时返回 nil。
    public func get() async throws -> T? {
        let query = try query()
        let cell = record.cells[name]
        cell?.loading = true
        defer { cell?.loading = false }
        let item = try await query.first()
        try record.check()
        if item?.id == id { cell?.link = item }
        cell?.missingLink = item == nil && id != nil
        return item
    }

    /// 观察当前可见的目标及关联指向。权限撤销时目标从列表中移除。
    public func watch() -> AsyncThrowingStream<T?, Error> {
        AsyncThrowingStream(bufferingPolicy: .bufferingNewest(1)) { output in
            let task = Task {
                do {
                    for try await items in try query().watch() {
                        try Task.checkCancellation()
                        try record.check()
                        output.yield(items.first)
                    }
                    output.finish()
                } catch { output.finish(throwing: error) }
            }
            output.onTermination = { _ in task.cancel() }
        }
    }

    /// 读取关联目标，缺少可见记录时抛出错误。
    public func require() async throws -> T {
        guard let model = try await get() else { throw ModelError.recordNotFound }
        return model
    }
}

/// 宏生成的多关联描述。多关联本身不属于父模型的存储列。
public struct ModelCollection: @unchecked Sendable {
    let name: String
    let path: AnyKeyPath
    let target: any PebbleEntity.Type
    let link: any PebbleEntity.Type
    let ownerPath: AnyKeyPath
    let targetPath: AnyKeyPath?
    let countPath: AnyKeyPath?

    public static func inverse<O: PebbleEntity, T: PebbleEntity>(
        _ path: KeyPath<O, ToMany<T>>, name: String, via owner: KeyPath<T, ToOne<O>>, count: AnyKeyPath?
    ) -> Self {
        .init(name: name, path: path, target: T.self, link: T.self, ownerPath: owner, targetPath: nil, countPath: count)
    }

    public static func through<O: PebbleEntity, E: PebbleEntity, T: PebbleEntity>(
        _ path: KeyPath<O, ToMany<T>>, name: String, via owner: KeyPath<E, ToOne<O>>,
        target field: KeyPath<E, ToOne<T>>, count: AnyKeyPath?
    ) -> Self {
        .init(name: name, path: path, target: T.self, link: E.self, ownerPath: owner, targetPath: field, countPath: count)
    }

    @MainActor
    func route(owner: ModelSchema) throws -> RowPlan.RelationRoute {
        let schema = link.modelSchema
        guard let ownerField = schema.column(ownerPath), ownerField.kind == .relation,
              ownerField.target?.tableName == owner.table else {
            throw ModelError.schemaMismatch("\(owner.table).\(name)")
        }
        var targetField: String?
        if let targetPath {
            guard targetPath != ownerPath, let column = schema.column(targetPath),
                  column.kind == .relation, column.target == target else {
                throw ModelError.schemaMismatch("\(owner.table).\(name)")
            }
            targetField = column.name
        }
        return .init(table: schema.table, owner_field: ownerField.name, target_field: targetField)
    }

    @MainActor
    func summaryColumn(owner: ModelSchema) throws -> ModelColumn? {
        guard let countPath else { return nil }
        guard let field = owner.column(countPath), [.integer, .number].contains(field.kind), !field.writable else {
            throw ModelError.schemaMismatch("\(owner.table).\(name) 需要只读计数字段")
        }
        return field
    }
}

/// 多关联的查询入口。只在显式执行读取时查询，不在父对象上保存 ID 列表或模型数组。
@MainActor
public struct ToMany<T: PebbleEntity> {
    let record: ModelRecord
    let name: String

    private func context() throws -> (Database, ModelCollection) {
        try record.check()
        guard let database = record.database,
              let collection = record.schema.collections.first(where: { $0.name == name && $0.target == T.self }) else {
            throw ModelError.invalidQuery("找不到关联 \(record.schema.table).\(name)")
        }
        try database.validate(T.self, scope: record.scope)
        try database.validate(collection.link, scope: record.scope)
        return (database, collection)
    }

    /// 根据本地可见的关联与目标构建查询，支持继续过滤、排序和分页。
    public func query() throws -> ModelQuery<T> {
        let (database, collection) = try context()
        var query = database.from(T.self)
        query.plan.membership = .init(
            owner_table: record.schema.table, owner_id: record.id,
            route: try collection.route(owner: record.schema))
        return query
    }

    /// 按页查询中间模型，包括角色、加入时间等关系属性。
    public func links<E: PebbleEntity>(through type: E.Type) throws -> ModelQuery<E> {
        let (database, collection) = try context()
        guard collection.link == E.self, collection.targetPath != nil else {
            throw ModelError.invalidQuery("需要该关联声明的中间模型")
        }
        let route = try collection.route(owner: record.schema)
        var query = database.from(type)
        query.plan.membership = .init(
            owner_table: record.schema.table, owner_id: record.id,
            route: .init(table: route.table, owner_field: route.owner_field, target_field: nil))
        return query
    }

    /// 创建一条待保存的中间记录。可设置关系属性后与其他模型一起提交。
    public func newLink<E: PebbleEntity>(through type: E.Type, to targetID: String) throws -> E.Draft {
        let (database, collection) = try context()
        guard collection.link == E.self, !targetID.isEmpty else {
            throw ModelError.invalidQuery("需要该关联声明的中间模型和有效目标 ID")
        }
        let route = try collection.route(owner: record.schema)
        guard let target = route.target_field,
              E.modelSchema.field(route.owner_field)?.writable == true,
              E.modelSchema.field(target)?.writable == true else {
            throw ModelError.invalidQuery("需要可写的中间关联字段")
        }
        let draft = try E.Draft(newIn: database)
        draft._record.cells[route.owner_field]?.raw = .string(record.id)
        draft._record.cells[target]?.raw = .string(targetID)
        draft._finishCreation()
        return draft
    }

    /// 只读本地副本中可查询的目标数量。
    public func localCount() async throws -> Int64 { try await query().count() }

    /// 优先读取配置的服务端计数快照，否则返回本地计数及其口径。
    public func count() async throws -> RelationCount {
        let (database, collection) = try context()
        if let column = try collection.summaryColumn(owner: record.schema) {
            let plan = summaryPlan(column)
            let rows = try await database.storage.read([.init(source: .plan(plan), scope: record.scope)], scope: record.scope)
            try record.check()
            return try serverCount(rows[0].first?[column.name])
        }
        return RelationCount(value: try await localCount(), source: localSource)
    }

    /// 快照计数，来自父对象的只读摘要字段或 withCount 查询。
    public var cachedCount: RelationCount? {
        guard record.valid, record.state == .available,
              let collection = record.schema.collections.first(where: { $0.name == name }) else { return nil }
        if let field = try? collection.summaryColumn(owner: record.schema) {
            let value = record.cells[field.name]?.raw
            let count: Int64?
            switch value {
            case .integer(let n) where n >= 0: count = n
            case .number(let n) where n >= 0: count = Int64(exactly: n)
            default: count = nil
            }
            return .init(value: count, source: .serverSnapshot)
        }
        return record.relationCounts[name].map { RelationCount(value: $0, source: localSource) }
    }

    /// 只观察计数结果。重复数值不会再次交付。
    public func watchCount() -> AsyncThrowingStream<RelationCount, Error> {
        AsyncThrowingStream(bufferingPolicy: .bufferingNewest(1)) { output in
            let task = Task {
                do {
                    let (database, collection) = try context()
                    let field = try collection.summaryColumn(owner: record.schema)
                    var plan: RowPlan
                    if let field {
                        plan = summaryPlan(field)
                    } else {
                        plan = try query().prepared()
                        plan.count = true
                    }
                    let stream = try await database.storage.observe(
                        .init(source: .plan(plan), scope: record.scope), scope: record.scope)
                    var previous: RelationCount?
                    for try await rows in stream {
                        try Task.checkCancellation()
                        try record.check()
                        let next: RelationCount
                        if let field {
                            next = try serverCount(rows.first?[field.name])
                        } else if case .integer(let value) = rows.first?["count"] {
                            next = .init(value: value, source: localSource)
                        } else {
                            next = .init(value: nil, source: localSource)
                        }
                        if previous != next {
                            output.yield(next)
                            previous = next
                        }
                    }
                    output.finish()
                } catch { output.finish(throwing: error) }
            }
            output.onTermination = { _ in task.cancel() }
        }
    }

    /// 检查本地是否至少有一个可见的关联对象。
    public func exists() async throws -> Bool { try await query().exists() }

    /// 检查指定对象在本地关联里是否可见。
    public func contains(id: String) async throws -> Bool { try await query().filterID([id]).exists() }

    /// 获取指定的可见关联对象。
    public func get(id: String) async throws -> T? { try await query().filterID([id]).first() }

    /// 从本地副本读取一页模型，每页最多 200 条。
    public func page(size: UInt32, after cursor: ModelCursor? = nil) async throws -> ModelPage<T> {
        try await query().after(cursor).page(size: size)
    }

    /// 从本地副本只取一页 ID，无需创建目标模型。
    public func ids(size: UInt32, after cursor: ModelCursor? = nil) async throws -> ModelIDPage {
        try await query().after(cursor).pageIDs(size: size)
    }

    private var localSource: RelationCount.Source { record.scope.storage == .synced ? .replica : .local }

    private func summaryPlan(_ field: ModelColumn) -> RowPlan {
        var plan = RowPlan(table: record.schema.table)
        plan.columns = field.name
        plan.filters = [.eq("id", .string(record.id))]
        return plan
    }

    private func serverCount(_ value: DatabaseValue?) throws -> RelationCount {
        let count: Int64?
        switch value {
        case nil, .some(.null): count = nil
        case .some(.integer(let n)) where n >= 0: count = n
        case .some(.real(let n)) where n >= 0: count = Int64(exactly: n)
        default: throw PebbleError.invalidResponse
        }
        return .init(value: count, source: .serverSnapshot)
    }
}

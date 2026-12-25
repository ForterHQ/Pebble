import Foundation

/// 类型化过滤表达式由 Rust 编译为参数化查询。
public struct ModelPredicate {
    let make: (Bool) throws -> RowFilter
    public static func && (l: Self, r: Self) -> Self { Self { .and(try [l.make($0), r.make($0)]) } }
    public static func || (l: Self, r: Self) -> Self { Self { .or(try [l.make($0), r.make($0)]) } }
    public static prefix func ! (expr: Self) -> Self { Self { .not(try expr.make($0)) } }
}

public struct QueryField<T>: Sendable {
    let name: String
    public init(_ name: String) { self.name = name }
    public var isNil: ModelPredicate { .init { _ in .is(name, .null) } }
    public var isNotNil: ModelPredicate { !isNil }
    func compare<V: Encodable>(_ op: String, _ value: V) -> ModelPredicate {
        .init { RowFilter(op: op, field: name, value: try ModelCodec.encode(value, local: $0)) }
    }
    /// 匹配含有指定成员的记录。
    public func contains<E: Encodable>(_ item: E) -> ModelPredicate where T == [E] { compare("contains", [item]) }
    /// 匹配包含全部给定成员的数组。
    public func containsAll<E: Encodable>(_ items: [E]) -> ModelPredicate where T == [E] { compare("contains", items) }
    /// 匹配与给定数组有交集的记录。
    public func containsAny<E: Encodable>(_ items: [E]) -> ModelPredicate where T == [E] { compare("overlaps", items) }
}

extension QueryField where T: Encodable {
    public static func == (lhs: Self, rhs: T) -> ModelPredicate { lhs.compare("eq", rhs) }
    public static func != (lhs: Self, rhs: T) -> ModelPredicate { lhs.compare("neq", rhs) }
    /// 任意候选值，空数组匹配零条。
    public func `in`(_ values: [T]) -> ModelPredicate {
        .init { local in .in(name, try values.map { try ModelCodec.encode($0, local: local) }) }
    }
}
extension QueryField where T: Encodable & Comparable {
    public static func > (lhs: Self, rhs: T) -> ModelPredicate { lhs.compare("gt", rhs) }
    public static func < (lhs: Self, rhs: T) -> ModelPredicate { lhs.compare("lt", rhs) }
    public static func >= (lhs: Self, rhs: T) -> ModelPredicate { lhs.compare("gte", rhs) }
    public static func <= (lhs: Self, rhs: T) -> ModelPredicate { lhs.compare("lte", rhs) }
    /// 包含两端的范围。
    public func between(_ lower: T, _ upper: T) -> ModelPredicate { self >= lower && self <= upper }
}
extension QueryField where T == String {
    /// 文本匹配，百分号和下划线按字面值处理。
    public func contains(_ text: String, caseSensitive: Bool = true) -> ModelPredicate {
        compare(caseSensitive ? "textContains" : "textContainsFolded", text)
    }
    /// 按字面值匹配开头。
    public func startsWith(_ text: String) -> ModelPredicate { compare("textPrefix", text) }
    /// 按字面值匹配结尾。
    public func endsWith(_ text: String) -> ModelPredicate { compare("textSuffix", text) }
    public var isEmpty: ModelPredicate { self == "" }
}

public struct RelationField<T: PebbleEntity>: Sendable {
    let name: String
    /// 供宏声明单关联字段。
    public init(_ name: String) { self.name = name }
    public var isNil: ModelPredicate {
        let field = QueryField<String>(name)
        return field.isNil || field.isEmpty
    }
    public var isNotNil: ModelPredicate { !isNil }
    /// 匹配关联目标中任意符合条件的记录。
    public func any(_ predicate: (T.Fields) -> ModelPredicate) -> ModelPredicate {
        let child = predicate(T.fields)
        return .init { RowFilter(op: "related", field: name, children: [try child.make($0)]) }
    }
    /// 匹配含有指定成员的记录。
    public func contains(_ item: T) -> ModelPredicate {
        QueryField<String>(name) == item.id
    }
    public static func == (lhs: Self, rhs: T) -> ModelPredicate { lhs.contains(rhs) }
}

public enum ModelOrder: Sendable { case ascending, descending }
public struct ModelCursor: Sendable {
    let owner: ObjectIdentifier
    let scope: RowScope
    let key: Data
    let values: [Value]
}
public struct ModelPage<M: PebbleEntity> {
    public let items: [M]
    public let nextCursor: ModelCursor?
    public let previousCursor: ModelCursor?
    public let hasMore: Bool
}

public struct ModelIDPage: Sendable {
    public let items: [String]
    public let nextCursor: ModelCursor?
    public let previousCursor: ModelCursor?
    public let hasMore: Bool
}

public struct ModelChanges<M: PebbleEntity> {
    public let items: [M]
    public let inserted: [String]
    public let updated: [String]
    public let deleted: [String]
    public let moved: [String]
}

@MainActor public struct ModelIncludes<M: PebbleEntity> {
    var paths: [[ModelColumn]] = []
    /// 声明需要批量加载的关联路径。
    public mutating func include<V>(_ path: KeyPath<M, V>) {
        if let field = M.modelSchema.column(path) { paths.append([field]) }
    }
}

/// 查询对象捕获账号代次，每次组合条件返回一个新的值。
@MainActor public struct ModelQuery<M: PebbleEntity> {
    let database: Database
    let scope: RowScope
    var plan: RowPlan
    var includes: [[ModelColumn]] = []
    var failure: Error?
    var cursor: ModelCursor?
    var reversePage = false

    init(database: Database, scope: RowScope) {
        self.database = database
        self.scope = scope
        plan = RowPlan(table: M.tableName)
        plan.model = true
        plan.columns = M.modelSchema.projection
        plan.blobs = M.modelSchema.fields.filter { $0.kind == .blob }.map(\.name)
        if scope.storage != .synced {
            for model in database.models.values.sorted(by: { $0.tableName < $1.tableName }) {
                for field in model.modelSchema.fields {
                    guard let target = field.target else { continue }
                    plan.relations.append(
                        .init(
                            field.name, from: model.tableName, field: field.name, to: target.tableName))
                }
            }
        }
    }
    func changing(_ body: (inout Self) throws -> Void) -> Self {
        var next = self
        do { try body(&next) } catch { next.failure = error }
        return next
    }
    func filterID(_ ids: [String]) -> Self {
        changing { $0.plan.filters.append(.init(op: "ids", field: "id", value: .array(ids.map(Value.string)))) }
    }
    /// 连续调用的条件按 AND 组合。
    public func filter(_ predicate: (M.Fields) -> ModelPredicate) -> Self {
        changing { $0.plan.filters.append(try predicate(M.fields).make(scope.storage != .synced)) }
    }
    func field<V>(_ path: KeyPath<M, V>) throws -> String {
        if path as AnyKeyPath == \M.id { return "id" }
        guard let field = M.modelSchema.column(path) else { throw ModelError.invalidQuery("属性未持久化") }
        return field.name
    }
    /// 按声明顺序排序。
    public func order<V>(_ path: KeyPath<M, V>, _ direction: ModelOrder = .ascending) -> Self {
        changing {
            $0.plan.order.append(.init(field: try field(path), ascending: direction == .ascending, nulls_first: nil))
        }
    }
    /// 限制本次查询最多返回的记录数。
    public func limit(_ n: UInt32) -> Self { changing { $0.plan.limit = n } }
    /// 跳过指定数量的记录。
    public func offset(_ n: UInt32) -> Self { changing { $0.plan.offset = n } }
    /// 预加载单关联。
    public func include<T: PebbleEntity>(_ path: KeyPath<M, ToOne<T>>) -> Self {
        changing {
            guard let column = M.modelSchema.column(path), column.target != nil else {
                throw ModelError.invalidQuery("需要关联字段")
            }
            $0.includes.append([column])
        }
    }
    /// 声明单关联的嵌套预加载路径。
    public func include<T: PebbleEntity>(_ path: KeyPath<M, ToOne<T>>, _ build: (inout ModelIncludes<T>) -> Void) -> Self {
        var links = ModelIncludes<T>()
        build(&links)
        return changing {
            guard let column = M.modelSchema.column(path), column.target == T.self else {
                throw ModelError.invalidQuery("关联类型错误")
            }
            $0.includes.append(contentsOf: links.paths.isEmpty ? [[column]] : links.paths.map { [column] + $0 })
        }
    }

    /// 在父对象查询的同一快照内读取本地关联计数。
    public func withCount<T: PebbleEntity>(_ path: KeyPath<M, ToMany<T>>) -> Self {
        changing {
            guard let relation = M.modelSchema.collections.first(where: { $0.path == path }) else {
                throw ModelError.invalidQuery("需要多关联属性")
            }
            if try relation.summaryColumn(owner: M.modelSchema) != nil { return }
            let route = try relation.route(owner: M.modelSchema)
            if !$0.plan.relation_counts.contains(where: { $0.name == relation.name }) {
                $0.plan.relation_counts.append(.init(name: relation.name, target_table: T.tableName, route: route))
            }
        }
    }

    /// 从上一页的末尾游标继续向后读取。
    public func after(_ cursor: ModelCursor?) -> Self {
        changing {
            $0.cursor = cursor
            $0.reversePage = false
        }
    }
    /// 从下一页的起始游标向前读取。
    public func before(_ cursor: ModelCursor?) -> Self {
        changing {
            $0.cursor = cursor
            $0.reversePage = true
        }
    }

    private var ordering: [RowPlan.Order] {
        plan.order.contains { $0.field == "id" }
            ? plan.order
            : plan.order + [.init(field: "id", ascending: plan.order.last?.ascending ?? true, nulls_first: nil)]
    }
    private func fingerprint() throws -> Data {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        var definition = plan
        definition.limit = nil
        definition.offset = nil
        return try encoder.encode(definition)
    }
    func prepared() throws -> RowPlan {
        if let failure { throw failure }
        try database.validate(M.self, scope: scope)
        var request = plan
        guard let cursor else { return request }
        guard cursor.owner == ObjectIdentifier(database), cursor.scope == scope,
            cursor.key == (try fingerprint()), cursor.values.count == ordering.count
        else {
            throw ModelError.invalidQuery("游标与数据库、账号或排序条件不匹配")
        }
        request.order = ordering.map {
            .init(field: $0.field, ascending: $0.ascending != reversePage, nulls_first: nil)
        }
        var groups: [RowFilter] = []
        var prefix: [RowFilter] = []
        for (key, value) in zip(request.order, cursor.values) {
            let after: RowFilter
            if value == .null {
                after = key.ascending ? .not(.is(key.field, .null)) : .in(key.field, [])
            } else {
                after = key.ascending ? .gt(key.field, value) : .or([.lt(key.field, value), .is(key.field, .null)])
            }
            groups.append(.and(prefix + [after]))
            prefix.append(.init(op: "same", field: key.field, value: value))
        }
        request.filters.append(.or(groups))
        return request
    }

    func rows(_ request: RowPlan) async throws -> [Row] {
        let result = try await database.storage.read([.init(source: .plan(request), scope: scope)], scope: scope)[0]
        try database.validate(M.self, scope: scope)
        return reversePage ? Array(result.reversed()) : result
    }
    func materialize(_ rows: [Row]) async throws -> [M] {
        try database.validate(M.self, scope: scope)
        let records = try rows.map { try database.readRecord(M.self, row: $0, scope: scope) }
        let items = records.map { database.register(M.self, record: $0) as! M }
        for path in includes {
            var owners = items.map { $0._record }
            for column in path {
                owners = try await database.load(owners, field: column)
            }
        }
        return items
    }
    /// 返回当前本地快照对应的实时对象。
    public func fetch() async throws -> [M] {
        let request = try prepared()
        try validateBound(request)
        return try await materialize(rows(request))
    }
    /// 无需注册实时对象，适合导出和批量计算。
    public func fetchSnapshots() async throws -> [M.Snapshot] {
        let request = try prepared()
        try validateBound(request)
        return try await rows(request).map { M._snapshot(try database.readRecord(M.self, row: $0, scope: scope)) }
    }
    /// 读取第一项，未命中时返回 nil。
    public func first() async throws -> M? { try await limit(Swift.min(1, plan.limit ?? 1)).fetch().first }
    /// 要求恰好匹配一条记录，否则抛出错误。
    public func single() async throws -> M {
        guard let result = try await maybeSingle() else { throw ModelError.recordNotFound }
        return result
    }
    /// 允许零条或一条，匹配多条时抛出错误。
    public func maybeSingle() async throws -> M? {
        let items = try await limit(Swift.min(2, plan.limit ?? 2)).fetch()
        guard items.count <= 1 else { throw PebbleError.unexpectedRows(items.count) }
        return items.first
    }
    /// 忽略分页，统计匹配记录总数。
    public func count() async throws -> Int64 {
        var query = try changing { $0.cursor = nil }.prepared()
        query.count = true
        let result = try await rows(query)
        if query.membership != nil && result.isEmpty { throw ModelError.recordNotFound }
        guard case .integer(let n) = result.first?["count"] else { throw PebbleError.invalidResponse }
        return n
    }
    /// 判断是否有符合条件的记录。
    public func exists() async throws -> Bool {
        var query = try prepared()
        query.limit = 1
        query.columns = "id"
        query.relation_counts = []
        return try await !rows(query).isEmpty
    }
    private func project<V: Decodable>(_ path: KeyPath<M, V>, op: String?) async throws -> [V] {
        var query = try prepared()
        let name = try field(path)
        query.columns = name
        query.aggregate = op
        query.relation_counts = []
        try validateBound(query)
        let kind = M.modelSchema.field(name)?.kind ?? .text
        return try await rows(query).map { row in
            guard let value = row.values.first else { throw PebbleError.invalidResponse }
            return try ModelCodec.decode(V.self, value.modelValue(kind: kind))
        }
    }
    /// 仅获取指定属性的值。
    public func values<V: Decodable>(_ path: KeyPath<M, V>) async throws -> [V] { try await project(path, op: nil) }
    /// 返回指定属性的去重值。
    public func distinct<V: Decodable>(_ path: KeyPath<M, V>) async throws -> [V] {
        try await project(path, op: "DISTINCT")
    }
    private func aggregate<V>(_ path: KeyPath<M, V>, _ op: String) async throws -> Value? {
        var q = try prepared()
        q.columns = try field(path)
        q.aggregate = op
        let value = try await rows(q).first?.values.first
        guard let value, value != .null else { return nil }
        return try value.modelValue(kind: M.modelSchema.column(path)?.kind ?? .text)
    }
    /// 对匹配记录的数值属性求和。
    public func sum<V: Numeric & Decodable>(_ field: KeyPath<M, V>) async throws -> V? {
        try await aggregate(field, "SUM").map { try ModelCodec.decode(V.self, $0) }
    }
    /// 计算匹配记录的算术平均值。
    public func average<V: Numeric>(_ field: KeyPath<M, V>) async throws -> Double? {
        try await aggregate(field, "AVG").map { try ModelCodec.decode(Double.self, $0) }
    }
    /// 读取指定属性的最小值。
    public func min<V: Decodable & Comparable>(_ field: KeyPath<M, V>) async throws -> V? {
        try await aggregate(field, "MIN").map { try ModelCodec.decode(V.self, $0) }
    }
    /// 读取指定属性的最大值。
    public func max<V: Decodable & Comparable>(_ field: KeyPath<M, V>) async throws -> V? {
        try await aggregate(field, "MAX").map { try ModelCodec.decode(V.self, $0) }
    }

    private func validateBound(_ request: RowPlan) throws {
        if request.membership != nil {
            guard let limit = request.limit, limit <= 200, request.offset == nil else {
                throw ModelError.invalidQuery("多关联查询请使用游标分页或指定最多 200 条记录")
            }
        }
    }

    /// 使用完整排序键与主键继续查询，避免相同排序值重复。
    public func page(size: UInt32) async throws -> ModelPage<M> {
        let result = try await pageRows(size: size, idsOnly: false)
        return try await .init(items: materialize(result.rows), nextCursor: result.next, previousCursor: result.previous,
                               hasMore: result.hasMore)
    }

    /// 只读取一页主键和游标使用的排序列。
    public func pageIDs(size: UInt32) async throws -> ModelIDPage {
        let result = try await pageRows(size: size, idsOnly: true)
        return try .init(items: result.rows.map { row in
            guard case .text(let id) = row["id"] else { throw PebbleError.invalidResponse }
            return id
        }, nextCursor: result.next, previousCursor: result.previous, hasMore: result.hasMore)
    }

    private func pageRows(size: UInt32, idsOnly: Bool) async throws -> (
        rows: [Row], next: ModelCursor?, previous: ModelCursor?, hasMore: Bool
    ) {
        guard size > 0, size <= 200, plan.offset == nil else {
            throw ModelError.invalidQuery("游标分页每页需要 1 至 200 条且不能指定 offset")
        }
        var q = try prepared()
        if cursor == nil { q.order = ordering }
        if idsOnly {
            q.columns = (["id"] + ordering.map(\.field).filter { $0 != "id" }).joined(separator: ",")
            q.relation_counts = []
        }
        q.limit = size + 1
        var data = try await rows(q)
        let more = data.count > size
        if more { data.remove(at: reversePage ? 0 : data.count - 1) }
        func cursorFor(_ row: Row) throws -> ModelCursor {
            let values = try ordering.map { try row[$0.field]?.modelValue(kind: .text) ?? .null }
            return .init(owner: ObjectIdentifier(database), scope: scope, key: try fingerprint(), values: values)
        }
        let hasNext = reversePage ? cursor != nil : more
        let hasPrevious = reversePage ? more : cursor != nil
        return try (data, hasNext ? data.last.map(cursorFor) : nil, hasPrevious ? data.first.map(cursorFor) : nil, more)
    }

    /// 首帧加载完整列表，随后根据已提交的快照刷新。
    public func watch() -> AsyncThrowingStream<[M], Error> {
        AsyncThrowingStream(bufferingPolicy: .bufferingNewest(1)) { output in
            let task = Task {
                do {
                    let request = try prepared()
                    try validateBound(request)
                    let source = try await database.storage.observe(
                        .init(source: .plan(request), scope: scope), scope: scope)
                    for try await rows in source {
                        try Task.checkCancellation()
                        output.yield(try await materialize(reversePage ? Array(rows.reversed()) : rows))
                    }
                    output.finish()
                } catch { output.finish(throwing: error) }
            }
            output.onTermination = { _ in task.cancel() }
        }
    }

    /// 按主键返回两次交付之间的插入、移除、更新和移动。
    public func watchChanges() -> AsyncThrowingStream<ModelChanges<M>, Error> {
        AsyncThrowingStream { output in
            let task = Task {
                var old: [String: (Int, [String: Value])] = [:]
                do {
                    for try await items in watch() {
                        var next: [String: (Int, [String: Value])] = [:]
                        var inserted: [String] = []
                        var updated: [String] = []
                        var moved: [String] = []
                        for (index, item) in items.enumerated() {
                            let raw = item._record.raw
                            next[item.id] = (index, raw)
                            guard let last = old[item.id] else {
                                inserted.append(item.id)
                                continue
                            }
                            if last.0 != index { moved.append(item.id) }
                            if last.1 != raw { updated.append(item.id) }
                        }
                        let deleted = old.keys.filter { next[$0] == nil }
                        output.yield(
                            .init(items: items, inserted: inserted, updated: updated, deleted: deleted, moved: moved))
                        old = next
                    }
                    output.finish()
                } catch { output.finish(throwing: error) }
            }
            output.onTermination = { _ in task.cancel() }
        }
    }
}

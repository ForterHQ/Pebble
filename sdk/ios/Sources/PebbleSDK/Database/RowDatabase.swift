import Foundation
internal import PebbleBindings

/// 原生数据值。原生 SQL 保留 SQLite 的整数、浮点、文本、二进制与空值。
public struct Row: Sendable, Equatable {
    public let columns: [String]
    public let values: [DatabaseValue]

    /// 按列名读取最后一个同名字段。字段不存在时返回 nil。
    public subscript(_ column: String) -> DatabaseValue? {
        columns.lastIndex(of: column).map { values[$0] }
    }
    /// 将 JSON 文本字段读取为 JSON 值，适用于关联、数组和 JSON 类型。
    public func json(_ column: String) throws -> Value? {
        guard let value = self[column], value != .null else { return nil }
        guard case .text(let text) = value else { throw PebbleError.invalidArgument("字段不是 JSON 文本：\(column)") }
        return try JSONDecoder().decode(Value.self, from: Data(text.utf8))
    }

}

/// 一次读写的结果。transactionID 表示本地同步队列事务。
public struct RowResult: Sendable {
    public let value: [Row]
    public let transactionID: Int64?
    public let changedRows: UInt64
}

/// 多步骤事务结果，返回顺序与输入步骤相同。
public struct RowTransactionResult: Sendable {
    public let results: [[Row]]
    public let transactionID: Int64?
    public let changedRows: UInt64
}

extension Value {
    /// 构造用于链式数据库操作的文本值。
    public static func text(_ value: String) -> Self { .string(value) }

    /// 构造与服务端排序格式一致的 UTC 日期文本。
    public static func date(_ value: Date) -> Self {
        .string(value.formatted(.iso8601.dateSeparator(.dash).timeSeparator(.colon).dateTimeSeparator(.space).time(includingFractionalSeconds: true)))
    }

    /// 构造设备库或账号库使用的 UTC 毫秒时间戳。
    public static func timestamp(_ value: Date) -> Self {
        let milliseconds = (value.timeIntervalSince1970 * 1000).rounded(.towardZero)
        return Int64(exactly: milliseconds).map(Self.integer) ?? .null
    }
}

/// 数据库筛选表达式，可用于嵌套组合。
public struct RowFilter: Encodable, Sendable {
    let op: String
    var field: String? = nil
    var value: Value? = nil
    var children: [Self] = []

    /// 匹配等值。
    public static func eq(_ field: String, _ value: Value) -> Self { .init(op: "eq", field: field, value: value) }
    /// 匹配不等值。
    public static func neq(_ field: String, _ value: Value) -> Self { .init(op: "neq", field: field, value: value) }
    /// 匹配比给定值大的字段。
    public static func gt(_ field: String, _ value: Value) -> Self { .init(op: "gt", field: field, value: value) }
    /// 匹配大于或等于给定值的字段。
    public static func gte(_ field: String, _ value: Value) -> Self { .init(op: "gte", field: field, value: value) }
    /// 匹配比给定值小的字段。
    public static func lt(_ field: String, _ value: Value) -> Self { .init(op: "lt", field: field, value: value) }
    /// 匹配小于或等于给定值的字段。
    public static func lte(_ field: String, _ value: Value) -> Self { .init(op: "lte", field: field, value: value) }
    /// 匹配数组中任一给定值。空数组匹配零行。
    public static func `in`(_ field: String, _ values: [Value]) -> Self { .init(op: "in", field: field, value: .array(values)) }
    /// 匹配 SQL 空值或明确的逻辑值。
    public static func `is`(_ field: String, _ value: Value) -> Self { .init(op: "is", field: field, value: value) }
    /// 匹配文本通配符。
    public static func like(_ field: String, _ pattern: String) -> Self { .init(op: "like", field: field, value: .text(pattern)) }
    /// 忽略 ASCII 大小写匹配文本通配符。
    public static func ilike(_ field: String, _ pattern: String) -> Self { .init(op: "ilike", field: field, value: .text(pattern)) }
    /// 匹配包含所有给定元素的数组。
    public static func contains(_ field: String, _ values: [Value]) -> Self { .init(op: "contains", field: field, value: .array(values)) }
    /// 匹配与给定数组有交集的数组。
    public static func overlaps(_ field: String, _ values: [Value]) -> Self { .init(op: "overlaps", field: field, value: .array(values)) }
    /// 匹配全部子条件。
    public static func and(_ filters: [Self]) -> Self { .init(op: "and", children: filters) }
    /// 匹配任一子条件。
    public static func or(_ filters: [Self]) -> Self { .init(op: "or", children: filters) }
    /// 对条件取反。
    public static func not(_ filter: Self) -> Self { .init(op: "not", children: [filter]) }
}

struct RowPlan: Encodable, Sendable {
    struct Order: Encodable, Sendable {
        let field: String
        let ascending: Bool
        let nulls_first: Bool?
    }

    let table: String
    var action = "select"
    var columns: String? = nil
    var filters: [RowFilter] = []
    var order: [Order] = []
    var limit: UInt32? = nil
    var offset: UInt32? = nil
    struct Cardinality: Encodable, Sendable {
        let min: Int
        let max: Int
    }

    var values: [[String: Value]] = []
    var cardinality: Cardinality? = nil
    var count: Bool? = nil
}

enum DataScope: Sendable, Equatable {
    case synced, device, account
}

struct RowScope: Sendable, Equatable {
    let storage: DataScope
    let generation: UInt64?
}

typealias RowsStream = AsyncThrowingStream<[Row], Error>

/// 一条可独立执行或加入事务的链式数据库操作。
public struct RowQuery: Sendable {
    let backend: RowStorage
    let scope: RowScope?
    var plan: RowPlan

    init(backend: RowStorage, scope: RowScope?, table: String) {
        self.backend = backend
        self.scope = scope
        self.plan = RowPlan(table: table)
    }

    private func changing(_ change: (inout Self) -> Void) -> Self {
        var result = self
        change(&result)
        return result
    }

    /// 指定投影字段。默认查询全部声明字段。
    public func select(_ columns: String = "*") -> Self {
        changing { $0.plan.columns = columns }
    }

    /// 新增单行，未提供 id 时由 Rust 分配。
    public func insert(_ values: [String: Value]) -> Self { insert([values]) }

    /// 一次新增多行，任一失败时整批回滚。
    public func insert(_ rows: [[String: Value]]) -> Self {
        changing { $0.plan.action = "insert"; $0.plan.values = rows }
    }

    /// 按业务提供的 id 新增或更新单行。
    public func upsert(_ values: [String: Value]) -> Self { upsert([values]) }

    /// 按各行的 id 新增或更新多行。
    public func upsert(_ rows: [[String: Value]]) -> Self {
        changing { $0.plan.action = "upsert"; $0.plan.values = rows }
    }

    /// 更新符合筛选条件的记录。只处理传入的字段。
    public func update(_ values: [String: Value]) -> Self {
        changing { $0.plan.action = "update"; $0.plan.values = [values] }
    }

    /// 删除符合筛选条件的记录。
    public func delete() -> Self { changing { $0.plan.action = "delete" } }

    /// 添加筛选条件，连续调用按 AND 组合。
    public func filter(_ filter: RowFilter) -> Self { changing { $0.plan.filters.append(filter) } }
    /// 添加相等条件。
    public func eq(_ field: String, value: Value) -> Self { filter(.eq(field, value)) }
    /// 添加不相等条件。
    public func neq(_ field: String, value: Value) -> Self { filter(.neq(field, value)) }
    /// 添加大于条件。
    public func gt(_ field: String, value: Value) -> Self { filter(.gt(field, value)) }
    /// 添加大于等于条件。
    public func gte(_ field: String, value: Value) -> Self { filter(.gte(field, value)) }
    /// 添加小于条件。
    public func lt(_ field: String, value: Value) -> Self { filter(.lt(field, value)) }
    /// 添加小于等于条件。
    public func lte(_ field: String, value: Value) -> Self { filter(.lte(field, value)) }
    /// 添加集合匹配条件。
    public func `in`(_ field: String, values: [Value]) -> Self { filter(.in(field, values)) }
    /// 添加空值或逻辑值条件。
    public func `is`(_ field: String, value: Value) -> Self { filter(.is(field, value)) }
    /// 添加文本匹配条件。
    public func like(_ field: String, pattern: String) -> Self { filter(.like(field, pattern)) }
    /// 添加忽略 ASCII 大小写的匹配条件。
    public func ilike(_ field: String, pattern: String) -> Self { filter(.ilike(field, pattern)) }
    /// 添加数组包含条件。
    public func contains(_ field: String, values: [Value]) -> Self { filter(.contains(field, values)) }
    /// 添加数组交集条件。
    public func overlaps(_ field: String, values: [Value]) -> Self { filter(.overlaps(field, values)) }
    /// 添加同时满足的分组条件。
    public func and(_ filters: [RowFilter]) -> Self { filter(.and(filters)) }
    /// 添加可任选一项的分组条件。
    public func or(_ filters: [RowFilter]) -> Self { filter(.or(filters)) }
    /// 添加取反分组条件。
    public func not(_ filter: RowFilter) -> Self { self.filter(.not(filter)) }

    /// 添加排序字段，可连续配置多列。
    public func order(_ field: String, ascending: Bool = true, nullsFirst: Bool? = nil) -> Self {
        changing { $0.plan.order.append(.init(field: field, ascending: ascending, nulls_first: nullsFirst)) }
    }

    /// 限制最大返回行数。
    public func limit(_ count: UInt32) -> Self { changing { $0.plan.limit = count } }

    /// 从零开始分页，范围包含首尾位置。
    public func range(from: UInt32, to: UInt32) -> Self {
        changing {
            $0.plan.offset = from
            $0.plan.limit = to >= from ? UInt32(clamping: UInt64(to) - UInt64(from) + 1) : 0
        }
    }

    /// 要求查询结果恰好一行。
    public func single() -> Self { changing { $0.plan.cardinality = .init(min: 1, max: 1) } }

    /// 允许零行或一行。
    public func maybeSingle() -> Self { changing { $0.plan.cardinality = .init(min: 0, max: 1) } }

    /// 执行一次。同步写入返回的是本地事务回执。
    @discardableResult
    public func execute() async throws -> RowResult {
        let scope = try checkedScope()
        if plan.action != "select" {
            let write = try await backend.write([statement()], scope: scope)
            return RowResult(value: write.results.first ?? [], transactionID: write.transactionID, changedRows: write.changedRows)
        }
        let rows = try await backend.read([statement()], scope: scope)[0]
        return RowResult(value: rows, transactionID: nil, changedRows: 0)
    }

    /// 统计当前筛选条件命中的行数。分页参数不参与计数。
    public func count() async throws -> Int64 {
        guard plan.action == "select" else { throw PebbleError.invalidArgument("只读查询支持 count") }
        let query = changing { $0.plan.count = true; $0.plan.cardinality = nil }
        let result = try await query.execute()
        guard case .integer(let count)? = result.value.first?["count"] else { throw PebbleError.invalidResponse }
        return count
    }

    /// 观察只读查询。取消迭代它的 Swift Task 可停止观察。
    public func watch() -> AsyncThrowingStream<[Row], Error> {
        AsyncThrowingStream(bufferingPolicy: .bufferingNewest(1)) { output in
            let task = Task {
                do {
                    let source = try await backend.observe(statement(), scope: checkedScope())
                    for try await rows in source {
                        try statement().checkCardinality(rows.count)
                        output.yield(rows)
                    }
                    output.finish()
                } catch { output.finish(throwing: translate(error)) }
            }
            output.onTermination = { _ in task.cancel() }
        }
    }

    /// 保留操作及所属账号，将它作为一个事务步骤提交。
    public func statement() -> DataStatement {
        DataStatement(source: .plan(plan), scope: scope)
    }

    private func checkedScope() throws -> RowScope {
        guard let scope else { throw PebbleError.invalidArgument("表未声明或当前没有可访问的账号：\(plan.table)") }
        return scope
    }
}

/// 批量事务中的一步，可使用原生 SQL 或链式操作。
public struct DataStatement: Sendable {
    enum Source: Sendable { case sql(DatabaseSQL), plan(RowPlan) }
    let source: Source
    let scope: RowScope?

    /// 使用单条带参数的 SQL 建立事务步骤。
    public static func sql(_ sql: String, parameters: [DatabaseValue] = []) -> Self {
        .init(source: .sql(DatabaseSQL(sql, args: parameters.map(\.native))), scope: nil)
    }

    func compile(replica: PebbleReplica?) throws -> DatabaseSQL {
        switch source {
        case .sql(let sql): return sql
        case .plan(let plan):
            return try compileRowQuery(input: JSONEncoder().encode(plan), replica: replica)
        }
    }

    func checkCardinality(_ count: Int) throws {
        if case .plan(let plan) = source, let rule = plan.cardinality, !(rule.min...rule.max).contains(count) {
            throw PebbleError.unexpectedRows(count)
        }
    }

    func nativeStep() throws -> DataStep {
        switch source {
        case .sql(let sql): return .sql(statement: sql)
        case .plan(let plan): return .query(plan: try JSONEncoder().encode(plan))
        }
    }
}

func rowsFromNative(_ rows: DatabaseQueryResult) -> [Row] {
    rows.rows.map { Row(columns: rows.columns, values: $0.map(DatabaseValue.init)) }
}

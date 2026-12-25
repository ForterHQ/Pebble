import Foundation

/// 同步数据库或本地数据库的直接访问入口。
@MainActor
public final class Database {
    let storage: RowStorage
    var closed = false
    var models: [String: any PebbleEntity.Type] = [:]
    var preloaded: [ObjectKey: any PebbleEntity] = [:]
    var preloadedOrder: [ObjectKey] = []
    var cache: [ObjectKey: WeakEntity] = [:]
    var subscriptions: [String: Task<Void,Never>] = [:]
    var pendingTables = Set<String>()
    var refreshTask: Task<Void,Never>?
    var statusTask: Task<Void,Never>?
    let transferStore = ModelTransfers()
    var transfers: [String: AssetTransfer] { transferStore.items }
    var statuses: [ObjectKey: ModelSyncState] = [:]
    var epoch: UInt64 = 0
    let identity: AccountView
    let kind: DataScope

    init(storage: RowStorage, identity: AccountView, kind: DataScope) {
        self.storage = storage
        self.identity = identity
        self.kind = kind
    }

    var scope: RowScope {
        RowScope(storage: kind, generation: kind == .device ? nil : identity.generation)
    }

    /// 选择数据表。构建的查询绑定当前账号和数据空间。
    func from(_ table: String) -> RowQuery {
        RowQuery(backend: storage, scope: scope, table: table)
    }

    /// 执行只读 SQL。零行或多行时抛出错误。
    func get(sql: String, parameters: [DatabaseValue] = []) async throws -> Row {
        let rows = try await query(sql, parameters: parameters)
        guard rows.count == 1 else { throw PebbleError.unexpectedRows(rows.count) }
        return rows[0]
    }

    /// 执行只读 SQL。没有结果时返回 nil，多行时抛出错误。
    func getOptional(sql: String, parameters: [DatabaseValue] = []) async throws -> Row? {
        let rows = try await query(sql, parameters: parameters)
        guard rows.count <= 1 else { throw PebbleError.unexpectedRows(rows.count) }
        return rows.first
    }

    /// 执行带绑定参数的只读 SQL，返回本地数据。
    func query(_ sql: String, parameters: [DatabaseValue] = []) async throws -> [Row] {
        try await readTransaction([.sql(sql, parameters: parameters)])[0]
    }

    /// 观察带绑定参数的 SQL。首帧为当前快照。
    func watch(sql: String, parameters: [DatabaseValue] = []) async throws -> AsyncThrowingStream<[Row], Error> {
        try await storage.observe(.sql(sql, parameters: parameters), scope: scope)
    }

    /// 执行一条 SQL 写入语句并返回本地事务回执。
    func executeSQL(_ sql: String, parameters: [DatabaseValue] = []) async throws -> RowTransactionResult {
        try await writeTransaction([.sql(sql, parameters: parameters)])
    }

    /// 以同一个 SQLite 快照执行多条只读语句。
    func readTransaction(_ statements: [DataStatement]) async throws -> [[Row]] {
        try await storage.read(statements, scope: scope)
    }

    /// 在同一个 SQLite 事务执行多条语句。失败时整笔回滚。
    func writeTransaction(_ statements: [DataStatement]) async throws -> RowTransactionResult {
        try await storage.write(statements, scope: scope)
    }
    /// 收集多表写入，交给 Rust 在一个 SQLite 事务中执行。
    @discardableResult
    func transaction(@TransactionBuilder _ build: (Database) throws -> [DataStatement]) async throws -> RowTransactionResult {
        try await writeTransaction(build(self))
    }
}

/// 在事务闭包中按顺序收集链式操作或参数化 SQL。
@resultBuilder
enum TransactionBuilder {
    static func buildExpression(_ query: RowQuery) -> [DataStatement] { [query.statement()] }
    static func buildExpression(_ sql: DataStatement) -> [DataStatement] { [sql] }
    static func buildBlock(_ steps: [DataStatement]...) -> [DataStatement] { steps.flatMap { $0 } }
    static func buildArray(_ steps: [[DataStatement]]) -> [DataStatement] { steps.flatMap { $0 } }
    static func buildOptional(_ steps: [DataStatement]?) -> [DataStatement] { steps ?? [] }
    static func buildEither(first steps: [DataStatement]) -> [DataStatement] { steps }
    static func buildEither(second steps: [DataStatement]) -> [DataStatement] { steps }
}

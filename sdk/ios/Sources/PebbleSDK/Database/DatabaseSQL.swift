import Foundation
internal import PebbleBindings

/// 参数化 SQL 的值，保留 64 位整数和二进制精度。
public enum DatabaseValue: Sendable, Equatable {
    case null
    case integer(value: Int64)
    case real(value: Double)
    case text(value: String)
    case blob(value: Data)

    init(_ value: SqlValue) {
        switch value {
        case .null: self = .null
        case .integer(let v): self = .integer(value: v)
        case .real(let v): self = .real(value: v)
        case .text(let v): self = .text(value: v)
        case .blob(let v): self = .blob(value: v)
        }
    }

    var native: SqlValue {
        switch self {
        case .null: return .null
        case .integer(let v): return .integer(value: v)
        case .real(let v): return .real(value: v)
        case .text(let v): return .text(value: v)
        case .blob(let v): return .blob(value: v)
        }
    }
}

typealias DatabaseSQL = SqlStatement
typealias DatabaseQueryResult = SqlRowSet

extension SqlStatement {
    init(_ sql: String, args: [SqlValue] = []) {
        self.init(sql: sql, arguments: args)
    }
}

public struct SyncColumn: Codable, Sendable {
    public enum ColumnType: String, Codable, Sendable { case text, integer, real, json }
    public let name: String
    public let type: ColumnType
    public let logicalType: String?
    public let writable: Bool?
    var target: String?
    var required: Bool?
    var defaultValue: Value?

    /// 普通文本或富文本。
    public static func text(_ name: String, required: Bool = false) -> Self {
        var column = Self(name: name, type: .text)
        column.required = required
        return column
    }
    /// 富文本字段。
    public static func editor(_ name: String) -> Self { .text(name) }
    /// 邮箱字段。
    public static func email(_ name: String) -> Self { .text(name) }
    /// URL 字段。
    public static func url(_ name: String) -> Self { .text(name) }
    /// 有符号 64 位整数。
    public static func integer(_ name: String) -> Self { .init(name: name, type: .integer) }
    /// 双精度数值。
    public static func number(_ name: String) -> Self { .init(name: name, type: .real) }
    /// 布尔值，可为新建记录声明默认值。
    public static func bool(_ name: String, default value: Bool? = nil) -> Self {
        var column = Self(name: name, type: .integer, logicalType: "bool")
        column.defaultValue = value.map(Value.bool)
        return column
    }
    /// UTC 日期时间。
    public static func date(_ name: String) -> Self { .init(name: name, type: .text, logicalType: "date") }
    /// 服务端自动维护的只读日期。
    public static func autoDate(_ name: String) -> Self { .init(name: name, type: .text, logicalType: "date", writable: false) }
    /// 任意 JSON 文档。
    public static func json(_ name: String) -> Self { .init(name: name, type: .json, logicalType: "json") }
    /// 地理位置。
    public static func geoPoint(_ name: String) -> Self { .init(name: name, type: .json, logicalType: "geo") }
    /// 服务端维护的单个或多个文件引用。
    public static func file(_ name: String, multiple: Bool = false) -> Self {
        .init(name: name, type: multiple ? .json : .text, logicalType: multiple ? "file_array" : nil, writable: false)
    }
    /// 声明目标表，使用字段名直接选择关联对象。
    public static func relation(_ name: String, to target: String, multiple: Bool = false) -> Self {
        var column = Self(name: name, type: multiple ? .json : .text, logicalType: multiple ? "relation_array" : "relation")
        column.target = target
        return column
    }

    /// 声明与服务端投影一致的 SQLite 类型、逻辑类型和写权限。
    public init(name: String, type: ColumnType, logicalType: String? = nil, writable: Bool? = nil) {
        self.name = name
        self.type = type
        self.logicalType = logicalType
        self.writable = writable
    }

    /// 声明选择字段。整数和文本编码各支持单选和多选。
    public static func select(_ name: String, type values: SelectionValueType, multiple: Bool = false) -> Self {
        let logical = "enum_" + values.rawValue + (multiple ? "_array" : "")
        return .init(name: name, type: !multiple && values == .int ? .integer : .text, logicalType: logical)
    }

    /// 管理后台选择字段的值类型。
    public enum SelectionValueType: String, Sendable { case int, text }

    enum CodingKeys: String, CodingKey { case name, type, writable, target, required; case defaultValue = "default"; case logicalType = "logical_type" }
}

public struct SyncTable: Codable, Sendable {
    public let name: String
    public let columns: [SyncColumn]
    var indexes: [[String]]?
    /// 声明一张同步表，可选本地复合索引。
    public static func table(_ name: String, columns: [SyncColumn], indexes: [[String]] = []) -> Self {
        var table = Self(name: name, columns: columns)
        table.indexes = indexes
        return table
    }
    /// 声明同步表及字段。id 随同步投影自动生成。
    public init(name: String, columns: [SyncColumn]) { self.name = name; self.columns = columns }
}

struct SyncManifest: Codable {
    let tables: [SyncTable]
    var indexes: [Schema.Index] = []
    var relations: [Schema.Relation] = []

    init(tables: [SyncTable]) { self.tables = tables }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        tables = try c.decode([SyncTable].self, forKey: .tables)
        indexes = try c.decodeIfPresent([Schema.Index].self, forKey: .indexes) ?? []
        relations = try c.decodeIfPresent([Schema.Relation].self, forKey: .relations) ?? []
    }
}

public struct DatabaseSyncError: Decodable, Equatable, Sendable {
    public let status: Int
    public let message: String
    public let retryable: Bool
}

public struct DatabaseSyncStatus: Equatable, Sendable {
    public let lastSyncedAt: Date?
    public let syncEnabled: Bool
    public let connected: Bool
    public let connecting: Bool
    public let retrying: Bool
    public let queuedTransactions: Int64
    public let failedTransactions: Int64
    public let uploadError: DatabaseSyncError?
    public let downloadError: DatabaseSyncError?
}

extension DatabaseValue: ExpressibleByStringLiteral, ExpressibleByBooleanLiteral, ExpressibleByIntegerLiteral, ExpressibleByFloatLiteral {
    public init(stringLiteral value: String) { self = .text(value: value) }
    public init(booleanLiteral value: Bool) { self = .integer(value: value ? 1 : 0) }
    public init(integerLiteral value: Int64) { self = .integer(value: value) }
    public init(floatLiteral value: Double) { self = .real(value: value) }
    /// 本地日期以 UTC 毫秒数传给 SQLite。
    public static func date(_ date: Date) -> Self {
        let millis = (date.timeIntervalSince1970 * 1000).rounded(.towardZero)
        guard let value = Int64(exactly: millis) else { return .null }
        return .integer(value: value)
    }
}

import Foundation
import Observation

/// 生成实时对象、独立可编辑草稿、不可变快照和类型安全查询字段。
@attached(member, names: arbitrary)
@attached(memberAttribute)
@attached(extension, conformances: PebbleEntity)
public macro PebbleModel(_ table: String, indexes: [[String]] = []) =
    #externalMacro(module: "PebbleMacros", type: "ModelMacro")

@attached(accessor, names: named(get))
public macro _PebbleStored() = #externalMacro(module: "PebbleMacros", type: "PropertyMacro")

/// 声明后台字段名、编码以及约束。
@attached(peer)
public macro Field(
    _ name: String? = nil, kind: ModelKind? = nil, required: Bool = false,
    min: Double? = nil, max: Double? = nil, fieldID: String? = nil,
    integerOnly: Bool = false, choices: [Value] = [], deleteRule: DeleteRule = .nullify
) = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")
/// 在本机为此属性建立单列索引。
@attached(peer)
public macro Index() = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")
/// 关联到另一个已注册的模型。
@attached(peer)
public macro Relation(_ name: String? = nil) = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")
/// 从目标模型的正向关联创建反向查询。
@attached(peer)
public macro Backlink<T: PebbleEntity, O: PebbleEntity>(_ field: KeyPath<T, ToOne<O>>, count: AnyKeyPath? = nil) = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")
/// 从包含两个单关联的中间模型查询关联目标。
@attached(peer)
public macro Through<E: PebbleEntity, O: PebbleEntity, T: PebbleEntity>(
    _ owner: KeyPath<E, ToOne<O>>, target: KeyPath<E, ToOne<T>>, count: AnyKeyPath? = nil
) = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")
/// 使用 Rust 管理的附件存储。
@attached(peer)
public macro File(_ name: String? = nil) = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")
/// 将 Codable 属性存储为一个 JSON 文档。
@attached(peer)
public macro JSON(_ name: String? = nil) = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")
/// 服务端自动填写的创建日期。
@attached(peer)
public macro CreatedAt(_ name: String = "created") = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")
/// 服务端自动填写的修改日期。
@attached(peer)
public macro UpdatedAt(_ name: String = "updated") = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")
/// 从可写草稿中排除此字段。
@attached(peer)
public macro ReadOnly() = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")
/// 仅保留在 Swift 对象上。
@attached(peer)
public macro Transient() = #externalMacro(module: "PebbleMacros", type: "MarkerMacro")

public struct GeoPoint: Codable, Sendable, Equatable {
    public var lon: Double
    public var lat: Double
    /// 以经度和纬度创建坐标。
    public init(lon: Double, lat: Double) {
        self.lon = lon
        self.lat = lat
    }
}

public enum DeleteRule: String, Sendable { case nullify, cascade, deny }

public enum ModelKind: String, Sendable {
    case text, number, integer, bool, date, json, geo, blob
    case enumInt = "enum_int"
    case enumText = "enum_text"
    case enumIntArray = "enum_int_array"
    case enumTextArray = "enum_text_array"
    case relation
    case file
    case fileArray = "file_array"

    var storage: SyncColumn.ColumnType {
        switch self {
        case .integer, .enumInt, .bool: return .integer
        case .number: return .real
        case .json, .geo, .fileArray: return .json
        default: return .text
        }
    }
    var local: String {
        switch self {
        case .bool, .date, .blob: return rawValue
        case .enumIntArray, .enumTextArray: return "json"
        default: return storage.rawValue
        }
    }
    var logical: String? {
        switch self {
        case .integer, .text, .number, .blob: return nil
        default: return rawValue
        }
    }
    var json: Bool { storage == .json || self == .enumIntArray || self == .enumTextArray }
    var file: Bool { self == .file || self == .fileArray }
}

/// 宏生成的字段描述，读写路径共用同一份映射。
public struct ModelColumn: @unchecked Sendable {
    let path: AnyKeyPath
    let name: String
    let kind: ModelKind
    let required: Bool
    let writable: Bool
    let indexed: Bool
    var optional = true
    var min: Double?
    var max: Double?
    var fieldID: String?
    var integerOnly = false
    var choices: [Value] = []
    var deleteRule: DeleteRule = .nullify
    var target: (any PebbleEntity.Type)?
    var decode: ((Value) throws -> Any)?

    /// 描述一个带编解码器的普通属性。
    public static func column<M, V: Codable>(
        _ path: KeyPath<M, V>, name: String, kind: ModelKind,
        required: Bool, writable: Bool, indexed: Bool, optional: Bool, min: Double? = nil,
        max: Double? = nil, fieldID: String? = nil, integerOnly: Bool = false,
        choices: [Value] = [], deleteRule: DeleteRule = .nullify
    ) -> Self {
        Self(
            path: path, name: name, kind: kind, required: required, writable: writable, indexed: indexed,
            optional: optional, min: min, max: max, fieldID: fieldID, integerOnly: integerOnly,
            choices: choices, deleteRule: deleteRule, decode: { try ModelCodec.decode(V.self, $0) })
    }

    /// 描述模型之间的关联。
    public static func link<M, V, T: PebbleEntity>(
        _ path: KeyPath<M, V>, name: String, kind: ModelKind,
        required: Bool, writable: Bool, indexed: Bool, to: T.Type, min: Double? = nil,
        max: Double? = nil, fieldID: String? = nil, deleteRule: DeleteRule = .nullify
    ) -> Self {
        Self(
            path: path, name: name, kind: kind, required: required, writable: writable, indexed: indexed, min: min,
            max: max, fieldID: fieldID, deleteRule: deleteRule, target: to)
    }

    /// 描述一个同步附件字段。
    public static func attachment<M, V>(
        _ path: KeyPath<M, V>, name: String, kind: ModelKind,
        required: Bool, writable: Bool, indexed: Bool, min: Double? = nil,
        max: Double? = nil, fieldID: String? = nil
    ) -> Self {
        Self(
            path: path, name: name, kind: kind, required: required, writable: writable, indexed: indexed, min: min,
            max: max, fieldID: fieldID)
    }

    var syncColumn: SyncColumn {
        var c = SyncColumn(name: name, type: kind.storage, logicalType: kind.logical, writable: writable)
        c.required = required && writable
        c.target = target?.tableName
        return c
    }
}

public struct ModelSchema: Sendable {
    let table: String
    let fields: [ModelColumn]
    let indexes: [[String]]
    let collections: [ModelCollection]
    public init(table: String, fields: [ModelColumn], indexes: [[String]], collections: [ModelCollection] = []) {
        self.table = table
        self.fields = fields
        self.indexes = indexes + fields.filter { $0.indexed || $0.kind == .relation }.map { [$0.name] }
        self.collections = collections
    }
    func column(_ path: AnyKeyPath) -> ModelColumn? { fields.first { $0.path == path } }
    func field(_ name: String) -> ModelColumn? { fields.first { $0.name == name } }

    var projection: String { (["id"] + fields.map(\.name)).joined(separator: ",") }

    func syncTable(adding indexes: [[String]]) -> SyncTable {
        .table(table, columns: fields.map(\.syncColumn), indexes: mergedIndexes(indexes))
    }

    func mergedIndexes(_ extra: [[String]]) -> [[String]] {
        (indexes + extra).reduce(into: []) { result, columns in
            if !result.contains(columns) { result.append(columns) }
        }
    }

    func localTable(adding indexes: [[String]]) -> LocalSchema.Table {
        .table(
            table,
            columns: fields.map {
                .init(
                    name: $0.name, type: $0.kind.local, required: !$0.optional && $0.writable,
                    value: nil, fieldID: $0.fieldID, target: $0.target?.tableName,
                    deleteRule: $0.target == nil ? nil : $0.deleteRule.rawValue)
            }, indexes: mergedIndexes(indexes))
    }
}

enum ModelCodec {
    static func encode<T: Encodable>(_ value: T, local: Bool) throws -> Value {
        if let text = value as? String { return .string(text) }
        if let number = value as? Int64 { return .integer(number) }
        if let flag = value as? Bool { return .bool(flag) }
        if let date = value as? Date { return local ? .timestamp(date) : .date(date) }
        return try JSONDecoder().decode(Value.self, from: JSONEncoder().encode(value))
    }

    static func decode<T: Decodable>(_ type: T.Type, _ value: Value) throws -> T {
        switch value {
        case .string(let text) where text as? T != nil: return text as! T
        case .integer(let number) where number as? T != nil: return number as! T
        case .bool(let flag) where flag as? T != nil: return flag as! T
        default: break
        }
        let decoder = JSONDecoder()
        if T.self == Date.self || T.self == Date?.self {
            decoder.dateDecodingStrategy = .custom { input in
                let box = try input.singleValueContainer()
                if let ms = try? box.decode(Int64.self) { return Date(timeIntervalSince1970: Double(ms) / 1000) }
                let text = try box.decode(String.self).replacingOccurrences(of: " ", with: "T")
                if let date = try? Date(text, strategy: .iso8601.time(includingFractionalSeconds: true)) { return date }
                return try Date(text, strategy: .iso8601)
            }
        }
        return try decoder.decode(T.self, from: JSONEncoder().encode(value))
    }
}

import Foundation

/// 初始化时加载的同步投影及额外的本地索引。
struct Schema: Sendable {
    let manifest: Data
    let indexes: [Index]
    let relations: [Relation]

    /// 从应用资源中加载服务端导出的同步投影。
    static func load(resource: String, bundle: Bundle = .main) throws -> Self {
        guard let url = bundle.url(forResource: resource, withExtension: "json") else {
            throw PebbleError.invalidArgument("找不到 Schema 文件：" + resource)
        }
        return try Self(manifest: Data(contentsOf: url))
    }

    /// 读取随 App 打包的后端同步 Schema，并配置本地索引或额外关联。
    init(manifest: Data, indexes: [Index] = [], relations: [Relation] = []) {
        self.manifest = manifest
        self.indexes = indexes
        self.relations = relations
    }

    /// 根据一组同步表声明建立 Schema。
    init(tables: [SyncTable], indexes: [Index] = [], relations: [Relation] = []) throws {
        self.init(manifest: try JSONEncoder().encode(SyncManifest(tables: tables)), indexes: indexes, relations: relations)
    }

    /// 映射一张表上的关联 ID 字段到同步库里的目标表。
    struct Relation: Codable, Sendable {
        let name: String
        let source: String
        let field: String
        let target: String
        let array: Bool

        /// 声明单值或多值关联。select 中使用 name 返回嵌套资料。
        init(_ name: String, from source: String, field: String, to target: String, many: Bool = false) {
            self.name = name
            self.source = source
            self.field = field
            self.target = target
            self.array = many
        }
    }

    func prepared() throws -> Data {
        var schema = try JSONDecoder().decode(SyncManifest.self, from: manifest)
        schema.indexes.append(contentsOf: indexes)
        for table in schema.tables {
            schema.indexes += (table.indexes ?? []).map { .index(on: table.name, columns: $0) }
            for column in table.columns {
                if let target = column.target {
                    schema.relations.append(.init(column.name, from: table.name, field: column.name, to: target,
                                                  many: column.logicalType == "relation_array"))
                }
            }
        }
        schema.relations.append(contentsOf: relations)
        return try JSONEncoder().encode(schema)
    }

    /// 同步表的本地查询索引。
    struct Index: Codable, Sendable {
        let table: String
        let columns: [String]

        /// 对一张同步表声明从左至右排列的索引字段。
        static func index(on table: String, columns: [String]) -> Self {
            .init(table: table, columns: columns)
        }
    }
}

/// 设备数据库或账号数据库的本地 Schema。
struct LocalSchema: Encodable, Sendable {
    let version: UInt32
    let tables: [Table]
    let migrations: [Migration]

    /// 使用从 1 开始的版本和本地表定义创建 Schema。
    init(version: UInt32 = 1, tables: [Table] = [], migrations: [Migration] = []) {
        self.version = version
        self.tables = tables
        self.migrations = migrations
    }

    /// 从上一版本升级至指定版本的一组 SQLite 语句。
    struct Migration: Encodable, Sendable {
        let to: UInt32
        let statements: [String]

        /// 声明逐版升级。每项数组元素为一条 SQL，整个升级在一个事务中执行。
        init(to version: UInt32, statements: [String]) {
            to = version
            self.statements = statements
        }
    }

    /// 具有自动文本主键 `id` 的本地表。
    struct Table: Encodable, Sendable {
        let name: String
        let columns: [Column]
        let indexes: [[String]]

        /// 声明本地表、字段和索引。主键由 SDK 添加。
        static func table(_ name: String, columns: [Column], indexes: [[String]] = []) -> Self {
            .init(name: name, columns: columns, indexes: indexes)
        }
    }

    /// 本地字段的存储类型、必填约束和默认值。
    struct Column: Encodable, Sendable {
        let name: String
        let type: String
        let required: Bool
        let value: Value?
        var fieldID: String?
        var target: String?
        var deleteRule: String?

        enum CodingKeys: String, CodingKey {
            case name, type, required, target
            case value = "default"
            case fieldID = "field_id"
            case deleteRule = "delete_rule"
        }

        /// 声明文本字段。
        static func text(_ name: String, required: Bool = false, default value: String? = nil) -> Self {
            .init(name: name, type: "text", required: required, value: value.map(Value.string))
        }

        /// 声明 64 位整数字段。
        static func integer(_ name: String, required: Bool = false, default value: Int64? = nil) -> Self {
            .init(name: name, type: "integer", required: required, value: value.map(Value.integer))
        }

        /// 声明浮点字段。
        static func real(_ name: String, required: Bool = false, default value: Double? = nil) -> Self {
            .init(name: name, type: "real", required: required, value: value.map(Value.number))
        }

        /// 声明布尔字段。
        static func bool(_ name: String, required: Bool = false, default value: Bool? = nil) -> Self {
            .init(name: name, type: "bool", required: required, value: value.map(Value.bool))
        }

        /// 声明以 UTC 毫秒保存的日期。
        static func date(_ name: String, required: Bool = false) -> Self {
            .init(name: name, type: "date", required: required, value: nil)
        }

        /// 声明 JSON 字段。
        static func json(_ name: String, required: Bool = false, default value: Value? = nil) -> Self {
            .init(name: name, type: "json", required: required, value: value)
        }

        /// 声明二进制字段，可通过原生 SQL 绑定 Data。
        static func blob(_ name: String, required: Bool = false) -> Self {
            .init(name: name, type: "blob", required: required, value: nil)
        }
    }
}


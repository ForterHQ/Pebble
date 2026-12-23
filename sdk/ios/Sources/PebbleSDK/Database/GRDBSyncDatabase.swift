import Foundation
import GRDB
import PebbleSync

/// Runs application SQL against the same WAL database as the Go sync engine.
struct GRDBSyncDatabase {
    enum WatchedTable: Hashable {
        case managed(String)
        case raw(String)
    }

    struct Revisions {
        let tables: [WatchedTable: Int64]
        let schemaVersion: Int64
        let schema: [String]
        let crudSequence: Int64
    }

    private let pool: DatabasePool
    private let writer: DatabaseQueue

    var reader: any DatabaseReader { AnyDatabaseReader(pool) }

    func close() throws {
        defer { try? writer.close() }
        try pool.close()
    }

    init(url: URL) throws {
        var configuration = Configuration()
        configuration.busyMode = .timeout(10)
        configuration.foreignKeysEnabled = false
        configuration.prepareDatabase { db in
            db.add(function: DatabaseFunction("pebble_diff", argumentCount: 2, pure: true) { args in
                guard case .string(let before) = args[0].storage,
                      case .string(let after) = args[1].storage else {
                    throw PebbleError.database("Row snapshots must be JSON text to capture a local update")
                }
                let diff: String = try cInput(before) { old in
                    try cInput(after) { new in try bridgeValue(PebbleSyncDiffJSON(old, new)) }
                }
                return diff
            })
            db.add(function: DatabaseFunction("pebble_json_merge", pure: true) { args in
                let objects = try args.compactMap { arg -> String? in
                    guard case .string(let value) = arg.storage, value.first == "{", value.last == "}" else {
                        throw PebbleError.database("Expected a JSON object")
                    }
                    return value.count == 2 ? nil : String(value.dropFirst().dropLast())
                }
                return "{" + objects.joined(separator: ",") + "}"
            })
            db.add(function: DatabaseFunction("pebble_strip_subtype", argumentCount: 1, pure: true) { $0[0] })
        }
        pool = try DatabasePool(path: url.path, configuration: configuration)
        // Deliver committed table revisions once for both SDK and Go writes.
        // A separate write connection avoids also firing GRDB's update hook.
        writer = try DatabaseQueue(path: url.path, configuration: configuration)
        try writer.write { db in
            try db.execute(sql: """
                CREATE TABLE IF NOT EXISTS pebble_sync_sync_settings (
                    id INTEGER PRIMARY KEY CHECK (id = 1),
                    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1))
                )
                """)
            try db.execute(sql: """
                CREATE TABLE IF NOT EXISTS pebble_user_profiles (
                  id TEXT PRIMARY KEY, profile TEXT NOT NULL, checked INTEGER NOT NULL,
                  avatar_version TEXT, avatar BLOB
                )
                """)
        }
    }

    func userProfiles(_ ids: [String]) throws -> [String: CachedUserProfile] {
        guard !ids.isEmpty else { return [:] }
        let placeholders = Array(repeating: "?", count: ids.count).joined(separator: ",")
        return try pool.read { db in
            let rows = try Row.fetchAll(db, sql: "SELECT profile, checked FROM pebble_user_profiles WHERE id IN (\(placeholders))",
                                        arguments: StatementArguments(ids))
            return try Dictionary(uniqueKeysWithValues: rows.map { row in
                let json: String = row["profile"]
                let profile = try JSONDecoder().decode(UserProfile.self, from: Data(json.utf8))
                return (profile.id, CachedUserProfile(profile: profile, checked: row["checked"]))
            })
        }
    }

    func storeUserProfiles(_ profiles: [UserProfile], removing ids: [String], checked: Int64) throws {
        try writer.write { db in
            for id in ids { try db.execute(sql: "DELETE FROM pebble_user_profiles WHERE id=?", arguments: [id]) }
            for profile in profiles {
                let json = String(decoding: try JSONEncoder().encode(profile), as: UTF8.self)
                try db.execute(sql: """
                    INSERT INTO pebble_user_profiles(id, profile, checked, avatar_version) VALUES (?,?,?,?)
                    ON CONFLICT(id) DO UPDATE SET profile=excluded.profile, checked=excluded.checked,
                      avatar=CASE WHEN avatar_version IS excluded.avatar_version THEN avatar END,
                      avatar_version=excluded.avatar_version
                    """, arguments: [profile.id, json, checked, profile.avatarVersion])
            }
        }
    }

    func userAvatar(id: String, version: String, cutoff: Int64) throws -> Data? {
        try pool.read { db in
            try Data.fetchOne(db, sql: "SELECT avatar FROM pebble_user_profiles WHERE id=? AND avatar_version=? AND checked>?",
                              arguments: [id, version, cutoff])
        }
    }

    func storeUserAvatar(_ data: Data, id: String, version: String) throws {
        try writer.write { db in
            try db.execute(sql: "UPDATE pebble_user_profiles SET avatar=? WHERE id=? AND avatar_version=?", arguments: [data, id, version])
        }
    }

    func syncEnabled() throws -> Bool {
        try pool.read { db in
            try Bool.fetchOne(db, sql: "SELECT enabled FROM pebble_sync_sync_settings WHERE id=1") ?? false
        }
    }

    func setSyncEnabled(_ enabled: Bool) throws -> Bool {
        try writer.write { db in
            try db.execute(sql: """
                INSERT INTO pebble_sync_sync_settings(id,enabled) SELECT 1, ? WHERE ? OR EXISTS (SELECT 1 FROM pebble_sync_sync_settings)
                ON CONFLICT(id) DO UPDATE SET enabled=excluded.enabled WHERE enabled<>excluded.enabled
                """, arguments: [enabled, enabled])
            return db.changesCount > 0
        }
    }

    func write(_ statements: [DatabaseSQL]) throws -> Int64 {
        let (_, transaction) = try capture { db in
            for input in statements {
                let cursor = try db.allStatements(sql: input.sql, arguments: arguments(input))
                while let statement = try cursor.next() {
                    try validate(statement)
                    try statement.execute()
                }
            }
        }
        return transaction
    }

    /// Raw table mutations use the caller's SQL and its installed capture triggers.
    func mutate(table: String, id: String, operation: String, values: [String: JSONValue]) throws -> Int64 {
        guard table.range(of: #"\A[A-Za-z][A-Za-z0-9_]{0,63}\z"#, options: .regularExpression) != nil,
              !id.isEmpty, id.utf8.count <= 255, !values.keys.contains(where: { $0.lowercased() == "id" }) else {
            throw PebbleError.database("无效的集合、字段或记录 ID")
        }
        if operation == "DELETE" && !values.isEmpty {
            throw PebbleError.database("删除操作不能附带字段")
        }
        let values = try values.mapValues { value -> JSONValue in
            switch value {
            case .array, .object: return try .sqliteJSON(value)
            case .bool(let flag): return .integer(flag ? 1 : 0)
            default: return value
            }
        }
        let (_, transaction) = try capture { db in
            let relation = try String.fetchOne(db, sql: """
                SELECT COALESCE(NULLIF(json_extract(definition,'$.view_name'),''),name)
                FROM pebble_sync_managed_schema WHERE name=?
                """, arguments: [table])
            if let relation {
                try writeManaged(db, relation: relation, id: id, operation: operation, values: values)
            } else {
                if try Bool.fetchOne(db, sql: "SELECT EXISTS(SELECT 1 FROM pebble_sync_raw_schema WHERE name=?)",
                                     arguments: [table]) == true {
                    throw PebbleError.database("请使用 writeTransaction 写入 raw table")
                }
                try writeUnmanaged(db, table: table, id: id, operation: operation, values: values)
            }
        }
        return transaction
    }

    private func writeManaged(_ db: Database, relation: String, id: String, operation: String,
                              values: [String: JSONValue]) throws {
        let table = identifier(relation)
        let fields = values.sorted { $0.key < $1.key }
        let bindings = fields.map(\.value)
        let columns = fields.map { identifier($0.key) }
        let sql: String
        switch operation {
        case "PUT":
            let names = (columns + ["id"]).joined(separator: ",")
            let placeholders = Array(repeating: "?", count: columns.count + 1).joined(separator: ",")
            sql = "INSERT INTO \(table)(\(names)) VALUES (\(placeholders))"
        case "PATCH":
            let assignments = columns.isEmpty ? "id=id" : columns.map { $0 + "=?" }.joined(separator: ",")
            sql = "UPDATE \(table) SET \(assignments) WHERE id=?"
        default:
            sql = "DELETE FROM \(table) WHERE id=?"
        }
        try db.execute(sql: sql, arguments: arguments(DatabaseSQL(sql, args: bindings + [.string(id)])))
    }

    private func writeUnmanaged(_ db: Database, table: String, id: String, operation: String,
                                values: [String: JSONValue]) throws {
        let json = String(decoding: try JSONEncoder().encode(values), as: UTF8.self)
        if operation == "PUT" {
            try db.execute(sql: "INSERT INTO pebble_sync_data(object_type,id,data,kind) VALUES (?,?,?,'PUT')", arguments: [table, id, json])
            return
        }
        guard try Bool.fetchOne(db, sql: "SELECT EXISTS(SELECT 1 FROM pebble_sync_rows WHERE object_type=? AND id=?)",
                                arguments: [table, id]) == true else {
            throw PebbleError.database("本地记录不存在")
        }
        if operation == "PATCH" {
            try db.execute(sql: "UPDATE pebble_sync_data SET data=? WHERE object_type=? AND id=?", arguments: [json, table, id])
        } else {
            try db.execute(sql: "DELETE FROM pebble_sync_data WHERE object_type=? AND id=?", arguments: [table, id])
        }
    }

    private func identifier(_ name: String) -> String {
        "\"" + name.replacingOccurrences(of: "\"", with: "\"\"") + "\""
    }

    func query(_ input: DatabaseSQL) throws -> (rows: [[String: JSONValue]], transaction: Int64, isReadOnly: Bool) {
        let readOnly = try pool.read { try $0.makeStatement(sql: input.sql).isReadonly }
        let fetch = { (db: Database) in
            let statement = try db.makeStatement(sql: input.sql)
            try validate(statement)
            return try Row.fetchAll(statement, arguments: arguments(input)).map { row in
                var result: [String: JSONValue] = [:]
                for (column, value) in row {
                    switch value.storage {
                    case .null: result[column] = .null
                    case .int64(let value): result[column] = .integer(value)
                    case .double(let value): result[column] = .number(value)
                    case .string(let value): result[column] = .string(value)
                    case .blob(let value): result[column] = .string(value.base64EncodedString())
                    }
                }
                return result
            }
        }
        if readOnly {
            return (try pool.read(fetch), 0, true)
        }
        let (rows, transaction) = try capture(fetch)
        return (rows, transaction, false)
    }

    func revisions(since previous: Revisions? = nil) throws -> Revisions {
        try pool.read { db in
            let rows = try Row.fetchAll(db, sql: """
                SELECT name,version,1 AS managed FROM pebble_sync_managed_versions
                UNION ALL SELECT name,version,0 FROM pebble_sync_query_versions
                """)
            let tables = Dictionary(uniqueKeysWithValues: rows.map { row -> (WatchedTable, Int64) in
                let name: String = row["name"]
                return ((row["managed"] as Bool) ? .managed(name) : .raw(name), row["version"])
            })
            let version = try Int64.fetchOne(db, sql: "PRAGMA main.schema_version") ?? 0
            let schema: [String]
            if let previous, previous.schemaVersion == version {
                schema = previous.schema
            } else {
                schema = try String.fetchAll(db, sql: """
                    SELECT sql FROM main.sqlite_schema WHERE sql IS NOT NULL
                    AND NOT (type='trigger' AND name GLOB 'pebble_sync_watch_*') ORDER BY type,name
                    """)
            }
            let crud = try Int64.fetchOne(db, sql: "SELECT seq FROM sqlite_sequence WHERE name='pebble_sync_crud'") ?? 0
            return Revisions(tables: tables, schemaVersion: version, schema: schema, crudSequence: crud)
        }
    }

    func watchDependencies(_ input: DatabaseSQL) throws -> Set<WatchedTable> {
        let dependencies = try pool.read { db in
            let statement = try db.makeStatement(sql: input.sql)
            guard statement.isReadonly else { throw PebbleError.database("watch 只支持读取 SQL") }
            let managed = try Row.fetchAll(db, sql: Self.managedStorageSQL)
            let names = Dictionary(uniqueKeysWithValues: managed.map { row -> (String, String) in
                (row["storage"], row["name"])
            })
            let tables = try Row.fetchAll(db, sql: "SELECT name,type FROM pragma_table_list WHERE schema='main'")
            let region = statement.databaseRegion
            return try Set(tables.compactMap { row -> WatchedTable? in
                let name: String = row["name"]
                guard region.isModified(byEventsOfKind: .insert(tableName: name)) else { return nil }
                if let collection = names[name] { return .managed(collection) }
                let type: String = row["type"]
                if type == "view" { return nil } // The prepared statement also reports the view's underlying tables.
                guard type == "table", !name.hasPrefix("sqlite_"), !name.hasPrefix("pebble_sync_") else {
                    throw PebbleError.database("watch 无法监听 SQLite 表 \(name)")
                }
                return .raw(name)
            })
        }
        let raw = dependencies.compactMap { dependency -> String? in
            if case .raw(let name) = dependency { return name }
            return nil
        }
        if !raw.isEmpty {
            try pool.write { db in
                for table in raw { try installWatchTriggers(db, table: table) }
            }
        }
        return dependencies
    }

    // Go and other SDK instances commit through separate SQLite connections.
    func notifyObservers(tables: Set<WatchedTable>, schemaChanged: Bool) throws {
        guard schemaChanged || !tables.isEmpty else { return }
        try pool.write { db in
            if schemaChanged {
                try db.notifyChanges(in: .fullDatabase)
                try db.notifyChanges(in: Table("sqlite_master"))
                return
            }
            let managed = try Row.fetchAll(db, sql: Self.managedStorageSQL)
            let storage = Dictionary(uniqueKeysWithValues: managed.map { ($0["name"] as String, $0["storage"] as String) })
            let physical = tables.compactMap { table -> String? in
                switch table {
                case .managed(let name): return storage[name]
                case .raw(let name): return name
                }
            }
            let region = try physical.reduce(DatabaseRegion()) { region, name in
                try region.union(Table(name).databaseRegion(db))
            }
            try db.notifyChanges(in: region)
        }
    }

    func trackApplicationTables() throws {
        let tables = try pool.read { db in
            try String.fetchAll(db, sql: """
                SELECT name FROM pragma_table_list AS source
                WHERE schema='main' AND type='table'
                    AND name NOT GLOB 'sqlite_*' AND name NOT GLOB 'pebble_sync_*'
                    AND name NOT IN (SELECT storage FROM (\(Self.managedStorageSQL)))
                    AND NOT EXISTS (
                        SELECT 1 FROM sqlite_schema
                        WHERE type='trigger' AND name='pebble_sync_watch_' || source.name || '_update'
                    )
                """)
        }
        guard !tables.isEmpty else { return }
        try pool.write { db in
            for name in tables { try installWatchTriggers(db, table: name) }
        }
    }

    private static let managedStorageSQL = """
        SELECT name, CASE
            WHEN json_extract(definition,'$.direct') THEN name
            WHEN json_extract(definition,'$.local_only') THEN 'pebble_sync_data_local__' || name
            ELSE 'pebble_sync_data__' || name END AS storage
        FROM pebble_sync_managed_schema
        """

    private func installWatchTriggers(_ db: Database, table: String) throws {
        let trigger = "pebble_sync_watch_" + table
        if try Bool.fetchOne(db, sql: "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=? AND type='trigger')",
                             arguments: [trigger + "_update"]) == true { return }
        let literal = "'" + table.replacingOccurrences(of: "'", with: "''") + "'"
        for operation in ["insert", "update", "delete"] {
            try db.execute(sql: """
                CREATE TRIGGER IF NOT EXISTS \(identifier(trigger + "_" + operation))
                AFTER \(operation) ON \(identifier(table)) BEGIN
                    INSERT INTO pebble_sync_query_versions VALUES (\(literal),1)
                    ON CONFLICT(name) DO UPDATE SET version=version+1;
                END
                """)
        }
    }

    private func capture<Value>(_ body: (Database) throws -> Value) throws -> (Value, Int64) {
        try writer.write { db in
            let capture = try Int64.fetchOne(db, sql: """
                SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name='pebble_sync_transactions'),0)+1
                """) ?? 1
            try db.execute(sql: "UPDATE pebble_sync_state SET capture_tx=?", arguments: [capture])
            let value = try body(db)
            let queued = try Bool.fetchOne(db, sql: "SELECT EXISTS(SELECT 1 FROM pebble_sync_crud WHERE tx_id=?)",
                                           arguments: [capture]) ?? false
            if queued {
                let upload = try String.fetchOne(db, sql: """
                    SELECT json_object('client_id',(SELECT client_id FROM pebble_sync_identity),'transaction',CAST(? AS TEXT),
                        'mutations',json_group_array(json_object('action',kind,'collection',object_type,'row_id',object_id,
                            'values',json(CASE WHEN kind<>'DELETE' THEN data END),
                            'previous',json(old_values),'metadata',metadata)))
                    FROM (SELECT * FROM pebble_sync_crud WHERE tx_id=? ORDER BY id)
                    """, arguments: [capture, capture]) ?? ""
                try cInput(upload) { try bridgeError(PebbleSyncValidateUpload($0)) }
                try db.execute(sql: "INSERT INTO pebble_sync_transactions(id) VALUES(?)", arguments: [capture])
            }
            try db.execute(sql: "UPDATE pebble_sync_state SET capture_tx=0")
            return (value, queued ? capture : 0)
        }
    }

    private func arguments(_ statement: DatabaseSQL) throws -> StatementArguments {
        StatementArguments(try statement.args.map { value -> (any DatabaseValueConvertible)? in
            switch value {
            case .null: return nil
            case .string(let value): return value
            case .bool(let value): return value
            case .integer(let value): return value
            case .number(let value):
                if let integer = Int64(exactly: value) { return integer }
                return value
            case .object, .array:
                throw PebbleError.database("SQLite arguments must be scalar values")
            }
        })
    }

    private func validate(_ statement: Statement) throws {
        // GRDB owns the transaction that captures CRUD. Use the prepared SQL
        // so leading comments cannot hide transaction control statements.
        let command = statement.sql.replacingOccurrences(
            of: #"\A(?:[;\s]+|--[^\n]*(?:\n|$)|/\*[\s\S]*?\*/)*"#, with: "", options: .regularExpression
        ).prefix(while: { $0.isLetter }).uppercased()
        if ["BEGIN", "COMMIT", "END", "ROLLBACK", "SAVEPOINT", "RELEASE"].contains(command) {
            throw PebbleError.database("Use writeTransaction to group SQLite changes")
        }
    }
}

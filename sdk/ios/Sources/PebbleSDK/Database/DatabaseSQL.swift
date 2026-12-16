import Foundation

public struct DatabaseSQL: Encodable, Sendable {
    public let sql: String
    public let args: [JSONValue]

    public init(_ sql: String, args: [JSONValue] = []) {
        self.sql = sql
        self.args = args
    }
}

public struct DatabaseRawTable: Encodable, Sendable {
    public struct PendingStatement: Encodable, Sendable {
        public enum Parameter: Encodable, Sendable {
            case id
            case row
            case column(String)
            case rest

            public func encode(to encoder: any Encoder) throws {
                let source: String
                var field: String?
                switch self {
                case .id: source = "id"
                case .row: source = "record"
                case .column(let name):
                    source = "field"
                    field = name
                case .rest: source = "remaining"
                }
                var binding = encoder.container(keyedBy: BindingKeys.self)
                try binding.encode(source, forKey: .source)
                try binding.encodeIfPresent(field, forKey: .field)
            }

            private enum BindingKeys: String, CodingKey {
                case source, field
            }
        }

        public let sql: String
        public let params: [Parameter]

        private enum CodingKeys: String, CodingKey {
            case sql
            case params = "bindings"
        }

        public init(_ sql: String, params: [Parameter]) {
            self.sql = sql
            self.params = params
        }
    }

    public let name: String
    public let tableName: String?
    public let syncedColumns: [String]?
    public let put: PendingStatement?
    public let delete: PendingStatement?
    public let clear: String?

    public init(
        name: String,
        tableName: String? = nil,
        syncedColumns: [String]? = nil,
        put: PendingStatement? = nil,
        delete: PendingStatement? = nil,
        clear: String? = nil
    ) {
        (self.name, self.tableName, self.syncedColumns) = (name, tableName, syncedColumns)
        (self.put, self.delete, self.clear) = (put, delete, clear)
    }

    private enum CodingKeys: String, CodingKey {
        case name, put, delete, clear
        case tableName = "table_name"
        case syncedColumns = "synced_columns"
    }
}

public struct DatabaseSyncError: Decodable, Equatable, Sendable {
    public let status: Int
    public let message: String
    public let retryable: Bool
}

public struct DatabaseSyncStatus: Equatable, Sendable {
    public let syncEnabled: Bool
    public let connected: Bool
    public let connecting: Bool
    public let retrying: Bool
    public let uploading: Bool
    public let queuedTransactions: Int64
    public let failedTransactions: Int64
    public let uploadError: DatabaseSyncError?
    public let downloadError: DatabaseSyncError?
    public let downloadProgress: DatabaseSyncDownloadProgress?
    public let priorities: [DatabaseSyncPriority]
    public let streams: [DatabaseSyncStreamStatus]
}

public struct DatabaseSyncPriority: Decodable, Equatable, Sendable {
    public let priority: Int
    public let publishedAt: Int64

    private enum CodingKeys: String, CodingKey {
        case priority
        case publishedAt = "published_at"
    }
}

public struct DatabaseSyncStreamStatus: Decodable, Equatable, Sendable {
    public let name: String
    public let parameters: [String: JSONValue]?
    public let priority: Int?
    public let active: Bool
    public let isDefault: Bool
    public let hasExplicitSubscription: Bool
    public let expiresAt: Int64?
    public let lastSyncedAt: Int64?

    private enum CodingKeys: String, CodingKey {
        case name, parameters, priority, active
        case isDefault = "automatic"
        case hasExplicitSubscription = "requested"
        case expiresAt = "deadline_at"
        case lastSyncedAt = "last_publication_at"
    }
}

public struct DatabaseSyncDownloadProgress: Decodable, Equatable, Sendable {
    public struct PriorityProgress: Decodable, Equatable, Sendable {
        public let priority: Int
        public let downloaded: Int64
        public let total: Int64

        private enum CodingKeys: String, CodingKey {
            case priority
            case downloaded = "since_last"
            case total = "target_count"
        }
    }

    public let buckets: [String: PriorityProgress]
}

import Foundation

/// Build-selected Pebble environment. Debug applications target Development;
/// optimized applications target Production.
public enum PebbleEnvironment: String, Codable, Sendable {
    case development
    case production

    public static var current: PebbleEnvironment {
        #if DEBUG
        .development
        #else
        .production
        #endif
    }
}

public enum JSONValue: Codable, Sendable, Equatable {
    case string(String), integer(Int64), number(Double), bool(Bool), null
    case array([JSONValue]), object([String: JSONValue])
    /// Encodes a JSON document for a synchronized SQLite TEXT column. Use bare
    /// `.null` for SQL NULL and `try .sqliteJSON(.null)` for the JSON document null.
    public static func sqliteJSON(_ document: JSONValue) throws -> JSONValue {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        return .string(String(decoding: try encoder.encode(document), as: UTF8.self))
    }

    public init(from decoder: Decoder) throws {
        if var sequence = try? decoder.unkeyedContainer() {
            var elements: [JSONValue] = []
            elements.reserveCapacity(sequence.count ?? 0)
            while !sequence.isAtEnd {
                elements.append(try sequence.decode(JSONValue.self))
            }
            self = .array(elements)
            return
        }
        let scalar = try decoder.singleValueContainer()
        if scalar.decodeNil() {
            self = .null
            return
        }
        let decoders: [() -> JSONValue?] = [
            { (try? scalar.decode(Bool.self)).map(Self.bool) },
            { (try? scalar.decode(Int64.self)).map(Self.integer) },
            { (try? scalar.decode(Double.self)).map(Self.number) },
            { (try? scalar.decode(String.self)).map(Self.string) }
        ]
        if let value = decoders.lazy.compactMap({ $0() }).first {
            self = value
        } else {
            self = .object(try scalar.decode([String: JSONValue].self))
        }
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        switch self {
        case .null: try c.encodeNil()
        case .string(let x): try c.encode(x)
        case .integer(let x): try c.encode(x)
        case .number(let x): try c.encode(x)
        case .bool(let x): try c.encode(x)
        case .array(let x): try c.encode(x)
        case .object(let x): try c.encode(x)
        }
    }
}

public struct DatabaseSubscription: Codable, Sendable, Equatable {
    public let stream: String
    public let parameters: [String: JSONValue]?
    public let priority: Int?
    public let ttl: Int64?

    public init(stream: String, parameters: [String: JSONValue]? = nil, priority: Int? = nil, ttl: Int64? = nil) {
        self.stream = stream
        self.parameters = parameters
        self.priority = priority
        self.ttl = ttl
    }

    enum CodingKeys: String, CodingKey {
        case stream, parameters, ttl
        case priority = "override_priority"
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(stream, forKey: .stream)
        try container.encode(parameters, forKey: .parameters)
        try container.encode(priority, forKey: .priority)
        try container.encodeIfPresent(ttl, forKey: .ttl)
    }
}
public struct DatabaseMutation: Codable, Sendable {
    public let requestID: String
    public let collection: String
    public let operation: String
    public let id: String?
    public let data: [String: JSONValue]?
    public init(collection: String, operation: String, id: String? = nil, data: [String: JSONValue]? = nil, requestID: String = UUID().uuidString) {
        self.collection = collection; self.operation = operation; self.id = id
        self.data = data; self.requestID = requestID
    }
    enum CodingKeys: String, CodingKey {
        case collection, operation, id, data
        case requestID = "request_id"
    }
}
public struct MutationResult: Codable, Sendable {
    public let id: String
    public let collection: String
    public let operation: String
    public let replayed: Bool
    public var payload: [String:JSONValue]? = nil
}
public struct DatabaseSyncSummary: Sendable {
    public let upserts: Int
    public let deletes: Int
}
public enum DatabaseEvent: Sendable {
    /// Managed SQLite collection names with committed changes.
    case tablesChanged(Set<String>)
    /// Automatic sync is retrying a connection, upload, or credential refresh.
    case connectionRetrying(Bool)
    case applied(DatabaseSyncSummary)
    case failed(String)
}

func isRetryableSyncConnectionError(_ error: Error) -> Bool {
    if let response = error as? AuthAPIError {
        return response.status == 408 || response.status == 429 || (500..<600).contains(response.status)
    }
    guard let network = error as? URLError else { return false }
    switch network.code {
    case .timedOut, .cannotFindHost, .cannotConnectToHost, .networkConnectionLost,
         .dnsLookupFailed, .notConnectedToInternet, .internationalRoamingOff,
         .callIsActive, .dataNotAllowed, .resourceUnavailable:
        return true
    default:
        return false
    }
}
public enum PebbleError: Error {
    case invalidResponse
    case server(status: Int, body: Data)
    case database(String)
    case accountMismatch
    case unauthenticated
    case syncPaused
    case invalidSchema(String)
    case operationInProgress
    case catchUpPageLimitReached
    // A successful HTTP response was received but local application failed.
    case committedButNotApplied(requestID: String, reason: String)
    // The server may have committed before a transport failure. Retry the same
    // DatabaseMutation and requestID; the SDK never queues it for later execution.
    case outcomeUnknown(requestID: String, reason: String)
}

extension PebbleError: LocalizedError {
    public var errorDescription: String? {
        switch self {
        case .server(let status, let body):
            let json = (try? JSONSerialization.jsonObject(with: body)) as? [String: Any]
            if let fields = json?["data"] as? [String: Any] {
                let translations = ["validation_required": "不能为空", "validation_invalid_email": "邮箱格式不正确", "validation_length_out_of_range": "长度不符合要求", "validation_not_unique": "已被使用", "validation_invalid_credentials": "邮箱或密码不正确"]
                let names = ["email": "邮箱", "password": "密码", "passwordConfirm": "确认密码", "identity": "邮箱"]
                let messages = fields.keys.sorted().compactMap { key -> String? in
                    guard let item = fields[key] as? [String: Any], let code = item["code"] as? String else { return nil }
                    return "\(names[key] ?? key)：\(translations[code] ?? (item["message"] as? String ?? code))"
                }
                if !messages.isEmpty { return messages.joined(separator: "；") }
            }
            if let message = json?["message"] as? String { return message }
            if let message = String(data:body,encoding:.utf8), !message.isEmpty { return message }
            return "服务端请求失败（\(status)）。"
        case .invalidResponse: return "服务端返回了无法识别的数据。"
        case .database(let message): return "本地数据库错误：\(message)"
        case .accountMismatch: return "本地缓存属于其他账号。"
        case .unauthenticated: return "登录后才能打开同步数据库。"
        case .syncPaused: return "同步已关闭。"
        case .invalidSchema(let message): return "同步结构无效：\(message)"
        case .operationInProgress: return "同步正在进行，请稍后重试。"
        case .catchUpPageLimitReached: return "待同步变更较多，已保存当前进度，请再次同步以继续。"
        case .committedButNotApplied(let id, _): return "服务端已处理，请重试请求 \(id) 以恢复本地同步。"
        case .outcomeUnknown(let id, _): return "请求结果未知，请使用原请求号 \(id) 重试。"
        }
    }
}

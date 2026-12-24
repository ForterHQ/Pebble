import Foundation
internal import PebbleBindings

/// 所有业务错误保留稳定的错误码、服务端消息及字段详情。
public struct PebbleError: LocalizedError, Sendable, Equatable {
    public enum Category: Sendable { case auth, network, database, sync, functions, storage, configuration, authorization, internalError }
    public struct Code: RawRepresentable, Equatable, Hashable, Sendable {
        public let rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }
        public static let otpExpired = Self(rawValue: "OTP_EXPIRED")
        public static let otpInvalid = Self(rawValue: "OTP_INVALID")
        public static let otpAlreadyUsed = Self(rawValue: "OTP_ALREADY_USED")
        public static let otpAttemptsExceeded = Self(rawValue: "OTP_ATTEMPTS_EXCEEDED")
        public static let otpRateLimited = Self(rawValue: "RATE_LIMITED")
        public static let accountNotFound = Self(rawValue: "ACCOUNT_NOT_FOUND")
        public static let alreadyRegistered = Self(rawValue: "ALREADY_REGISTERED")
        public static let registrationDisabled = Self(rawValue: "REGISTRATION_DISABLED")
        public static let methodDisabled = Self(rawValue: "METHOD_DISABLED")
        public static let invalidCredentials = Self(rawValue: "LOGIN_FAILED")
        public static let sessionRevoked = Self(rawValue: "SESSION_REVOKED")
        public static let accountDisabled = Self(rawValue: "ACCOUNT_INACTIVE")
        public static let identityAlreadyLinked = Self(rawValue: "IDENTITY_ALREADY_LINKED")
        public static let weakPassword = Self(rawValue: "WEAK_PASSWORD")
        public static let reauthenticationRequired = Self(rawValue: "REVERIFY_REQUIRED")
        public static let secureStorageUnavailable = Self(rawValue: "SECURE_STORAGE_UNAVAILABLE")
        public static let invalidArgument = Self(rawValue: "INVALID_ARGUMENT")
        public static let accountMismatch = Self(rawValue: "ACCOUNT_MISMATCH")
        public static let unauthenticated = Self(rawValue: "AUTH_REQUIRED")
        public static let syncPaused = Self(rawValue: "SYNC_PAUSED")
        public static let invalidResponse = Self(rawValue: "INVALID_RESPONSE")
        public static let database = Self(rawValue: "DATABASE")

    }
    public let category: Category
    public let code: Code
    public let message: String
    public let status: Int?
    public let fields: [APIFieldIssue]
    public let retryAfter: TimeInterval?
    public let requestID: String?
    public var errorDescription: String? { message }
    public var isRetryable: Bool { category == .network || status == 429 || (status ?? 0) >= 500 }

    init(_ category: Category, _ code: Code, _ message: String, status: Int? = nil, fields: [APIFieldIssue] = [], retryAfter: TimeInterval? = nil, requestID: String? = nil) {
        self.category = category
        self.code = code
        self.message = message
        self.status = status
        self.fields = fields
        self.retryAfter = retryAfter
        self.requestID = requestID
    }

    static let unauthenticated = Self(.auth, .unauthenticated, "请先登录")
    static let accountMismatch = Self(.auth, .accountMismatch, "当前账号已切换")
    static let invalidResponse = Self(.internalError, .invalidResponse, "服务端响应格式无效")
    static let syncPaused = Self(.sync, .syncPaused, "同步已暂停")
    static func database(_ message: String) -> Self { Self(.database, .database, message) }
    static func invalidArgument(_ message: String) -> Self { Self(.configuration, .invalidArgument, message) }
    static func unexpectedRows(_ count: Int) -> Self { .database("实际返回行数不符合要求（\(count) 行）") }
}

func translate(_ error: Error, context: PebbleError.Category = .auth) -> Error {
    if let local = error as? LocalDatabaseError {
        switch local {
        case .InvalidArgument(let reason): return PebbleError.invalidArgument(reason)
        case .Database(let reason): return PebbleError.database(reason)
        case .AccountMismatch: return PebbleError.accountMismatch
        case .Cancelled, .Closed: return CancellationError()
        case .UnsupportedFormat: return PebbleError.database("本地数据库格式不受支持")
        }
    }
    guard case ServiceError.Request(let failure) = error else { return error }
    switch failure.code {
    case "AUTH_REQUIRED": return PebbleError.unauthenticated
    case "INVALID_ARGUMENT": return PebbleError.invalidArgument(failure.message)
    case "ACCOUNT_MISMATCH": return PebbleError.accountMismatch
    case "SYNC_PAUSED": return PebbleError.syncPaused
    case "DATABASE", "UNSUPPORTED_FORMAT": return PebbleError.database(failure.message)
    case "CANCELLED": return CancellationError()
    default:
        let fields = (try? JSONDecoder().decode([APIFieldIssue].self, from: Data(failure.fieldsJson.utf8))) ?? []
        let category: PebbleError.Category
        switch failure.code {
        case "NETWORK", "TIMEOUT": category = .network
        case "SECURE_STORAGE_UNAVAILABLE": category = .storage
        case "INVALID_RESPONSE": category = .internalError
        default: category = context
        }
        return PebbleError(category, .init(rawValue: failure.code), failure.message,
                           status: failure.status == 0 ? nil : Int(failure.status), fields: fields,
                           retryAfter: failure.retryAfter.map { TimeInterval($0) }, requestID: failure.requestId)
    }
}

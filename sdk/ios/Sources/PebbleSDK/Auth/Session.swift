import Foundation

/// 会话摘要，认证凭证由 SDK 管理。
public struct Session: Equatable, Sendable {
    public let id: String
    public let userID: String
    public let expiresAt: Date
    public let isAnonymous: Bool
}

/// 可通过资料接口更新的用户信息。
public enum UserUpdate: Sendable {
    case profile(name: String? = nil, extra: [String: Value]? = nil)
    case avatar(Data)
    case removeAvatar
}

/// 登录状态流中的事件。
public enum AuthEvent: Sendable {
    case initialSession(Session?)
    case signedIn(Session)
    case signedOut(SignOutReason)
    case tokenRefreshed
    case userUpdated
    case identityChanged
}

/// 结束登录的原因。
public enum SignOutReason: Sendable {
    case userRequested, sessionExpired, sessionRevoked, accountDisabled, credentialsInvalid
}

struct AuthSnapshot: Equatable {
    let generation: UInt64
    let session: Session
    let record: UserPayload

    init(data: Data) throws {
        struct Metadata: Decodable {
            let sessionID: String
            let expiresAt: Int64
            let accountGeneration: String
        }
        let decoder = JSONDecoder()
        let meta = try decoder.decode(Metadata.self, from: data)
        record = try decoder.decode(UserPayload.self, from: data)
        guard let number = UInt64(meta.accountGeneration) else { throw PebbleError.invalidResponse }
        generation = number
        session = Session(id: meta.sessionID, userID: record.id, expiresAt: Date(timeIntervalSince1970: Double(meta.expiresAt)), isAnonymous: record.accountType == "anonymous")
    }
}

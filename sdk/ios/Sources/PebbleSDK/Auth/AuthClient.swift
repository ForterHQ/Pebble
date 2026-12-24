import Foundation

struct UserPayload: Codable, Sendable, Equatable {
    let id: String
    let collectionId: String
    let name: String
    var avatarURL: String? = nil
    let email: String?
    let phone: String?
    let accountType: String
    let status: String
    let extra: [String: Value]
    var updated: String? = nil
    enum CodingKeys: String, CodingKey { case id, collectionId, name, email, phone, status, extra, updated; case accountType = "account_type", avatarURL = "avatar_url" }

}

public struct UserIdentity: Decodable, Sendable, Identifiable {
    public let id: String
    public let provider: String
    public let subject: String
    public let verifiedAt: Int64?
    enum CodingKeys: String, CodingKey { case id, provider, subject; case verifiedAt = "verified_at" }
}
public struct AuthDevice: Decodable, Sendable, Identifiable {
    public let id: String
    public let platform: String
    public let name: String?
    public let model: String
    public let osVersion: String
    public let appVersion: String
    public let appBuild: String
    public let firstSeenAt: Int64
    public let lastSeenAt: Int64
    public let lastIP: String
    public let userAgent: String
    public let sessionCount: Int
    enum CodingKeys: String, CodingKey {
        case id, platform, name, model, userAgent = "user_agent", osVersion = "os_version"
        case appVersion = "app_version", appBuild = "app_build", firstSeenAt = "first_seen_at"
        case lastSeenAt = "last_seen_at", lastIP = "last_ip", sessionCount = "session_count"
    }
}
public struct DeviceSession: Decodable, Sendable, Identifiable {
    public let id: String
    public let deviceID: String
    public let createdAt: Int64
    public let lastSeenAt: Int64
    public let refreshedAt: Int64
    public let revokedAt: Int64?
    enum CodingKeys: String, CodingKey {
        case id, revokedAt = "revoked_at", deviceID = "device_id", createdAt = "created_at"
        case lastSeenAt = "last_seen_at", refreshedAt = "refreshed_at"
    }
}

struct OAuthChallenge: Decodable, Sendable {
    public let challengeID: String
    public let provider: String
    public let nonce: String
    public let state: String
    public let authorizationURL: String
    public let redirectURI: String
    public let clientID: String
    enum CodingKeys: String, CodingKey { case provider, nonce, state; case challengeID = "challenge_id", authorizationURL = "authorization_url", redirectURI = "redirect_uri", clientID = "client_id" }
}
public struct APIFieldIssue: Decodable, Sendable, Equatable {
    public let path: String
    public let code: String
    public let message: String
    public let expected: String?
    public let actual: String?
    public let limit: Int?
}
internal import PebbleBindings

private final class CredentialListener: SessionListener, @unchecked Sendable {
    weak var auth: AuthClient?
    func credentialsChanged(credentials: Data?) {
        Task { [weak auth] in await auth?.updateSession() }
    }
}

/// 认证、账号安全与当前用户资料。
public actor AuthClient {
    private let listener: CredentialListener
    private let notificationLanguage: @Sendable () -> NotificationLanguage
    private let native: PebbleService
    private let account: AccountView
    private var isClosed = false
    private var observers: [UUID: AsyncStream<AuthEvent>.Continuation] = [:]
    private var snapshot: AuthSnapshot?
    private var signingOut = false
    private let authorization: OAuthAuthorization?

    init(native: PebbleService, account: AccountView, authorization: OAuthAuthorization?,
         notificationLanguage: @escaping @Sendable () -> NotificationLanguage) {
        self.authorization = authorization
        self.native = native
        self.account = account
        self.notificationLanguage = notificationLanguage
        let listener = CredentialListener()
        self.listener = listener
        listener.auth = self
        native.setSessionListener(listener: listener)
    }

    func service() throws -> PebbleService {
        guard !isClosed else { throw CancellationError() }
        return native
    }

    func setForeground(_ active: Bool) async throws {
        do { try await service().setForeground(active: active) }
        catch { throw translate(error) }
    }

    func close() async {
        guard !isClosed else { return }
        isClosed = true
        snapshot = nil
        for observer in observers.values { observer.finish() }
        observers.removeAll()
        native.shutdown()
        await account.close()
        try? await flushSession()
    }

    func updateSession() async {
        guard !isClosed else { return }
        let next = try? readSnapshot()
        let previous = snapshot
        snapshot = next
        await account.synchronize(next, service: native)
        guard !isClosed, previous != next, snapshot == next else { return }
        if let next {
            if previous?.generation != next.generation { publish(.signedIn(next.session)) }
            else if previous?.record != next.record { publish(.userUpdated) }
            else { publish(.tokenRefreshed) }
        } else {
            let reason: SignOutReason
            switch native.signOutReason() {
            case "SESSION_EXPIRED", "SESSION_INACTIVE": reason = .sessionExpired
            case "ACCOUNT_INACTIVE": reason = .accountDisabled
            case "REFRESH_INVALID", "REFRESH_REPLAY": reason = .credentialsInvalid
            default: reason = signingOut ? .userRequested : .sessionRevoked
            }
            publish(.signedOut(reason))
        }
    }

    func activeGeneration() throws -> UInt64 {
        guard let generation = try service().currentGeneration() else { throw PebbleError.unauthenticated }
        return generation
    }

    func restoreBytes(_ raw: Data) async throws {
        let client = try service()
        do { try await Task.detached { try client.restoreSession(credentials: raw) }.value }
        catch { throw translate(error) }
        await updateSession()
        try await flushSession()
    }

    private func readSnapshot() throws -> AuthSnapshot? {
        guard let data = try service().currentUser() else { return nil }
        return try AuthSnapshot(data: data)
    }

    private func session() throws -> Session {
        guard let value = try readSnapshot() else { throw PebbleError.unauthenticated }
        return value.session
    }

    /// 观察初始登录状态、登录退出、资料更新与会话刷新。
    public var authStateChanges: AsyncStream<AuthEvent> {
        let key = UUID()
        let (stream, continuation) = AsyncStream<AuthEvent>.makeStream()
        observers[key] = continuation
        continuation.yield(.initialSession(snapshot?.session))
        continuation.onTermination = { [weak self] _ in Task { await self?.removeObserver(key) } }
        if isClosed { continuation.finish() }
        return stream
    }

    private func removeObserver(_ key: UUID) { observers.removeValue(forKey: key) }

    private func publish(_ event: AuthEvent) {
        for observer in observers.values { observer.yield(event) }
    }

    /// 使用邮箱和密码登录。
    @discardableResult
    public func signInWithPassword(email: String, password: String) async throws -> Session {
        try await login(.init(channel: "email", target: email, password: password))
    }

    /// 使用国际区号开头的手机号和密码登录。
    @discardableResult
    public func signInWithPassword(phone: String, password: String) async throws -> Session {
        try await login(.init(channel: "phone", target: phone, password: password))
    }

    private func login(_ input: LoginInput) async throws -> Session {
        do { try await service().login(input: input) }
        catch { throw translate(error) }
        try await sessionChanged()
        return try session()
    }

    /// 创建并登录匿名账号。
    @discardableResult
    public func signInAnonymously() async throws -> Session {
        do { try await service().loginAnonymously() }
        catch { throw translate(error) }
        try await sessionChanged()
        return try session()
    }

    /// 刷新当前登录会话。SDK 也会在需要时自动刷新。
    @discardableResult
    public func refreshSession() async throws -> Session {
        do { try await service().refreshSession() }
        catch { throw translate(error) }
        try await sessionChanged()
        return try session()
    }

    /// 退出当前账号并从设备清除其登录凭证。
    public func signOut() async throws {
        let client = try service()
        signingOut = true
        defer { signingOut = false }
        do { try await client.logout() } catch {
            try await sessionChanged()
            throw translate(error)
        }
        try await sessionChanged()
    }

    private func flushSession() async throws {
        do { try await native.flushSession() }
        catch { throw translate(error) }
    }

    private func sessionChanged() async throws {
        await updateSession()
        try await flushSession()
    }

    func raw(_ operation: String, _ fields: [String: Value] = [:]) async throws -> Data {
        let client = try service()
        do {
            let result = try await client.call(operation: operation, input: JSONEncoder().encode(fields))
            try await sessionChanged()
            return result
        } catch { throw translate(error) }
    }

    private func call(_ operation: String, _ fields: [String: String] = [:]) async throws -> Data {
        try await raw(operation, fields.mapValues(Value.string))
    }

    /// 请求指定用途的验证码，返回的凭据只适用于本次验证。
    public func sendOTP<P>(to destination: OTPDestination, purpose: OTPPurpose<P>) async throws -> OTPChallenge<P> {
        let language = notificationLanguage()
        let email: String?
        let phone: String?
        switch destination {
        case .email(let value): (email, phone) = (value, nil)
        case .phone(let value): (email, phone) = (nil, value)
        }
        do {
            let result = try await service().sendOtp(email: email, phone: phone, purpose: purpose.native,
                                                    locale: language.locale, region: language.region)
            return OTPChallenge(native: result, purpose: purpose)
        } catch { throw translate(error) }
    }

    private func finish<P>(_ challenge: OTPChallenge<P>, code: String, password: String? = nil, name: String? = nil) async throws -> Data {
        do {
            let data = try await service().finishOtp(challenge: challenge.native, purpose: challenge.purpose.native,
                                                     code: code, password: password, name: name)
            try await sessionChanged()
            return data
        } catch { throw translate(error) }
    }

    /// 校验登录验证码，账号不存在时由服务端返回明确错误。
    @discardableResult
    public func verifyOTP(_ challenge: OTPChallenge<SignIn>, code: String) async throws -> Session {
        _ = try await finish(challenge, code: code)
        return try session()
    }

    /// 一次完成验证码校验、注册和登录，密码和昵称可选。
    @discardableResult
    public func signUp(_ challenge: OTPChallenge<SignUp>, code: String, password: String? = nil, name: String? = nil) async throws -> Session {
        _ = try await finish(challenge, code: code, password: password, name: name)
        return try session()
    }

    /// 消费找回密码验证码并设置新密码，成功后重新登录。
    public func resetPassword(_ challenge: OTPChallenge<Recovery>, code: String, newPassword: String) async throws {
        _ = try await finish(challenge, code: code, password: newPassword)
    }

    /// 使用当前密码验证敏感操作，返回验证有效期。
    @discardableResult
    public func reauthenticate(password: String) async throws -> Reauthentication {
        try Reauthentication(data: await call("reverify", ["password": password]))
    }

    /// 使用已绑定联系方式的验证码重新验证当前会话。
    @discardableResult
    public func reauthenticate(_ challenge: OTPChallenge<Reverify>, code: String) async throws -> Reauthentication {
        try Reauthentication(data: await finish(challenge, code: code))
    }

    /// 在最近一次重新验证的有效期内修改密码，服务端将轮换会话。
    public func changePassword(_ newPassword: String) async throws {
        _ = try await call("changePassword", ["password": newPassword])
    }

    /// 查询当前账号已绑定的登录身份。
    public func getIdentities() async throws -> [UserIdentity] {
        try JSONDecoder().decode([UserIdentity].self, from: await call("identities"))
    }

    /// 查询当前账号的设备。
    public func getDevices() async throws -> [AuthDevice] {
        try JSONDecoder().decode([AuthDevice].self, from: await call("devices"))
    }

    /// 查询当前账号的会话。
    public func getSessions() async throws -> [DeviceSession] {
        try JSONDecoder().decode([DeviceSession].self, from: await call("sessions"))
    }

    /// 撤销指定登录会话。
    public func revokeSession(_ id: String) async throws { _ = try await call("revokeSession", ["session_id": id]) }

    /// 撤销设备上的所有会话，使用服务端返回的设备记录 ID。
    public func revokeDevice(_ id: String) async throws { _ = try await call("revokeDevice", ["device_id": id]) }

    /// 通过验证码绑定手机号或邮箱。
    @discardableResult
    public func linkIdentity(_ challenge: OTPChallenge<LinkIdentity>, code: String) async throws -> UserIdentity {
        let identity = try JSONDecoder().decode(UserIdentity.self, from: await finish(challenge, code: code))
        publish(.identityChanged)
        return identity
    }

    /// 解除指定身份绑定，需通过近期安全验证。成功后需要重新登录。
    public func unlinkIdentity(_ id: String) async throws {
        _ = try await call("unbind", ["identity_id": id])
        publish(.identityChanged)
    }

    private func oauth(_ provider: OAuthProvider, linking: Bool) async throws -> Data {
        do {
            let native = try service()
            let handle = try await native.beginOauth(provider: provider.rawValue, binding: linking)
            let challenge = try JSONDecoder().decode(OAuthChallenge.self, from: handle.request())
            let result = try await authorize(provider, challenge: challenge, custom: authorization)
            try Task.checkCancellation()
            let data = try await native.finishOauth(authorization: handle, code: result.code, state: result.state)
            try await sessionChanged()
            return data
        } catch { throw translate(error) }
    }

    /// 展示系统授权界面，完成第三方登录。
    @discardableResult
    public func signInWithOAuth(provider: OAuthProvider) async throws -> Session {
        _ = try await oauth(provider, linking: false)
        return try session()
    }

    /// 绑定第三方身份并更新当前会话。
    @discardableResult
    public func linkIdentity(provider: OAuthProvider) async throws -> UserIdentity {
        let identity = try JSONDecoder().decode(UserIdentity.self, from: await oauth(provider, linking: true))
        publish(.identityChanged)
        return identity
    }

    private func current() async throws -> CurrentUser {
        guard let user = await account.user else { throw PebbleError.unauthenticated }
        return user
    }

    /// 从服务端刷新当前用户，保留已观察对象的引用。
    @discardableResult
    public func getUser() async throws -> CurrentUser {
        _ = try await raw("me")
        return try await current()
    }

    /// 更新用户昵称、扩展资料或头像。修改密码请使用 changePassword。
    @discardableResult
    public func updateUser(_ update: UserUpdate) async throws -> CurrentUser {
        switch update {
        case .profile(let name, let extra):
            do { try await service().updateProfile(name: name, extra: JSONEncoder().encode(extra ?? [:])) }
            catch { throw translate(error) }
            try await sessionChanged()
        case .avatar(let data):
            do { _ = try await service().uploadAvatar(jpeg: data) }
            catch { throw translate(error) }
            try await sessionChanged()
        case .removeAvatar:
            _ = try await raw("updateProfile", ["remove_avatar": .bool(true)])
        }
        return try await current()
    }
}

import Foundation

struct UserPayload: Codable, Sendable, Equatable {
    let id: String
    let collectionId: String
    let name: String
    var avatar: String?
    let accountType: String
    let status: String
    let extra: [String: JSONValue]
    var updated: String? = nil
    var principal: String { "\(collectionId):\(id)" }
    enum CodingKeys: String, CodingKey { case id, collectionId, name, avatar, status, extra, updated; case accountType = "account_type" }

    func hasSameProfile(as other: Self) -> Bool {
        principal == other.principal && name == other.name && avatar == other.avatar
            && accountType == other.accountType && status == other.status && extra == other.extra
    }
}
public struct AuthSession: Codable, Sendable {
    public let accessToken: String
    public let refreshToken: String
    public let sessionID: String
    public let keyID: String
    public let signingKey: String
    public let expiresAt: Int64
    var user: UserPayload
    enum CodingKeys: String, CodingKey {
        case accessToken = "access_token", refreshToken = "refresh_token", sessionID = "session_id", keyID = "key_id", signingKey = "signing_key", expiresAt = "expires_at", user = "record"
    }
}
public struct LoginMethod: Decodable, Sendable, Identifiable {
    public var id: String { key }
    public let key: String
    public let enabled: Bool
    public let ready: Bool
    public let config: [String: JSONValue]
    public var passwordEnabled: Bool { config["password"] == .bool(true) }
    public var codeEnabled: Bool { config["code"] == .bool(true) }
}
public struct AuthCapabilities: Decodable, Sendable {
    public let methods: [LoginMethod]
    public let registrationEnabled: Bool
    public let productName: String
    public let mode: String
    enum CodingKeys: String, CodingKey { case methods, mode; case registrationEnabled = "registration_enabled", productName = "product_name" }
    public func available(_ key: String) -> Bool { methods.contains { $0.key == key && $0.enabled && $0.ready } }
}
public struct VerificationChallenge: Codable, Sendable {
    public let challengeID: String
    public let expiresAt: Int64
    public let retryAfter: Int
    public let locale: String?
    enum CodingKeys: String, CodingKey { case challengeID = "challenge_id", expiresAt = "expires_at", retryAfter = "retry_after", locale }
}
public struct BoundIdentity: Decodable, Sendable, Identifiable {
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

public struct OAuthChallenge: Codable, Sendable {
    public let challengeID: String
    public let provider: String
    public let nonce: String
    public let state: String
    public let authorizationURL: String
    public let redirectURI: String
    public let clientID: String
    enum CodingKeys: String, CodingKey { case provider, nonce, state; case challengeID = "challenge_id", authorizationURL = "authorization_url", redirectURI = "redirect_uri", clientID = "client_id" }
}
public struct AuthAPIError: LocalizedError, Sendable {
    public let code: String
    public let message: String
    public let status: Int
    public var errorDescription: String? { message }
}
private extension AuthAPIError {
    var requiresAccessRefresh: Bool { status == 401 && (code == "ACCESS_EXPIRED" || code == "INVALID_TOKEN") }

    var endsSession: Bool {
        guard status == 401 else { return false }
        switch code {
        case "SESSION_NOT_FOUND", "SESSION_REVOKED", "ACCOUNT_INACTIVE", "SESSION_EXPIRED",
             "SESSION_INACTIVE", "REFRESH_INVALID", "REFRESH_REPLAY":
            return true
        default:
            return false
        }
    }
}

private struct ErrorBody: Decodable { let code: String?; let message: String? }

public enum AuthEvent: Sendable, Equatable {
    case initialSession
    case signedIn
    case tokenRefreshed
    case userUpdated
    case signedOut
}

/// Owns credentials, serializes refreshes and signs HTTP requests.
public actor AuthClient {
    public let baseURL: URL
    private let session: URLSession
    private let storage: SessionStore?
    private let notificationLanguage: @Sendable () -> NotificationLanguage
    private var refreshTask: Task<AuthSession, Error>?
    private var generation = 0
    private var eventStreamTask: Task<Void, Never>?
    private var eventStreamID: UUID?
    private var eventsEnabled = false
    private weak var userModel: User?
    private var eventListeners: [UUID: AsyncStream<AuthEvent>.Continuation] = [:]
    struct DatabaseSession: Equatable, Sendable {
        let principal: String
        let generation: UInt64
    }

    private var databaseGeneration: UInt64 = 0
    public private(set) var currentSession: AuthSession? {
        didSet {
            if oldValue?.user.principal != currentSession?.user.principal {
                databaseGeneration &+= 1
            }
        }
    }

    var databaseSession: DatabaseSession? {
        currentSession.map { DatabaseSession(principal: $0.user.principal, generation: databaseGeneration) }
    }
    init(baseURL: URL, session: URLSession? = nil, storage: SessionStore? = nil, notificationLanguage: @escaping @Sendable () -> NotificationLanguage = { .current }) {
        self.notificationLanguage = notificationLanguage
        self.baseURL = baseURL; self.storage = storage
        self.session = session ?? URLSession(configuration: .ephemeral, delegate: NoAuthRedirects(), delegateQueue: nil)
    }
    public func restoreSession() async throws {
        guard currentSession == nil, let stored = try storage?.load() else { return }
        resetSessionTasks()
        let version = generation
        currentSession = stored
        await updateUserModel(stored.user)
        guard version == generation else { return }
        connectEvents()
        publish(.initialSession)
    }
    public func restore(_ credentials: AuthSession) async throws {
        try save(credentials)
        resetSessionTasks()
        let version = generation
        await updateUserModel(credentials.user)
        guard version == generation else { return }
        connectEvents()
        publish(.signedIn)
    }

    private func updateUserModel(_ user: UserPayload) async {
        guard let model = userModel else { return }
        if model.principal == user.principal {
            await model.apply(user)
        } else {
            userModel = nil
            await model.applySignedOut()
        }
    }

    public func events() -> AsyncStream<AuthEvent> {
        let id = UUID()
        return AsyncStream(bufferingPolicy: .bufferingNewest(16)) { continuation in
            eventListeners[id] = continuation
            if currentSession != nil { continuation.yield(.initialSession) }
            continuation.onTermination = { [weak self] _ in Task { await self?.removeEventListener(id) } }
        }
    }
    private func removeEventListener(_ id: UUID) { eventListeners[id] = nil }
    private func publish(_ event: AuthEvent) { for listener in eventListeners.values { listener.yield(event) } }

    private func save(_ credentials: AuthSession) throws { try storage?.save(credentials); currentSession = credentials }
    private func request(_ path: String, _ body: [String: String]? = nil) throws -> URLRequest {
        var req = URLRequest(url: baseURL.appendingPathComponent("api/auth/v1/" + path))
        req.timeoutInterval = 30
        req.setValue(notificationLanguage().acceptLanguage, forHTTPHeaderField: "Accept-Language")
        req.setValue(PebbleEnvironment.current.rawValue, forHTTPHeaderField: "X-Sync-Environment")
        let bundle = Bundle.main
        let appName = bundle.object(forInfoDictionaryKey: "CFBundleDisplayName") as? String
            ?? bundle.object(forInfoDictionaryKey: "CFBundleName") as? String
            ?? "Pebble"
        let appVersion = bundle.infoDictionary?["CFBundleShortVersionString"] as? String ?? "1.0"
        req.setValue("\(appName.replacingOccurrences(of: "/", with: "-"))/\(appVersion)", forHTTPHeaderField: "User-Agent")
        if let body { req.httpMethod = "POST"; req.setValue("application/json", forHTTPHeaderField: "Content-Type"); req.httpBody = try JSONEncoder().encode(body) }
        return req
    }
    private func transport(_ request: URLRequest) async throws -> Data {
        let started = Date()
        let trace = UUID()
        PebbleLogger.httpRequest(request, trace: trace)
        let (data, response): (Data, URLResponse)
        do {
            (data, response) = try await session.data(for: request)
        } catch {
            PebbleLogger.log("HTTP", "transport failed trace=\(trace) type=\(type(of: error))")
            throw error
        }
        guard let http = response as? HTTPURLResponse else { throw PebbleError.invalidResponse }
        PebbleLogger.httpResponse(http, data: data, trace: trace, elapsed: Date().timeIntervalSince(started))
        guard (200..<300).contains(http.statusCode) else {
            let error = try? JSONDecoder().decode(ErrorBody.self, from: data)
            throw AuthAPIError(code: error?.code ?? "HTTP_ERROR", message: error?.message ?? "服务请求失败（\(http.statusCode)）", status: http.statusCode)
        }
        return data
    }
    private func call(_ path: String, _ body: [String: String]? = nil, signed: Bool = false) async throws -> Data {
        let req = try request(path, body)
        return try await (signed ? send(req) : transport(req))
    }
    private func loginCall(_ path: String, fields: [String: String]) async throws -> AuthSession {
        var payload = try InstallationDevice.requestFields()
        payload.merge(fields) { _, new in new }
        return try await sessionCall(path, payload)
    }
    private func sessionCall(_ path: String, _ body: [String: String], signed: Bool = false) async throws -> AuthSession {
        let version = generation
        let replacingPrincipal = signed ? currentSession?.user.principal : nil
        let data = try await call(path, body, signed: signed)
        guard version == generation else { throw PebbleError.accountMismatch }
        let credentials = try JSONDecoder().decode(AuthSession.self, from: data)
        if let replacingPrincipal, credentials.user.principal != replacingPrincipal { throw PebbleError.accountMismatch }
        try await restore(credentials)
        return credentials
    }
    private struct ExtraBody: Encodable { let extra: [String: JSONValue] }
    public var currentUser: User? {
        get async { try? await user() }
    }

    public func user() async throws -> User {
        while let record = currentSession?.user {
            if let userModel { return userModel }
            let version = generation
            let model = await User(auth: self, record: record)
            guard version == generation, currentSession?.user == record else { continue }
            if let userModel { return userModel }
            userModel = model
            return model
        }
        throw AuthAPIError(code: "AUTH_REQUIRED", message: "请先登录", status: 401)
    }

    func fetchUserProfile(for user: User) async throws {
        try await applyUserResponse(for: user, request("me"))
    }
    private struct ProfileBody: Encodable {
        let name: String?
        let avatarJPEG: Data?
        let extra: [String: JSONValue]?
        enum CodingKeys: String, CodingKey { case name, extra; case avatarJPEG = "avatar_jpeg" }
    }

    func updateUserProfile(for user: User, name: String?, avatarJPEG: Data?, extra: [String: JSONValue]?) async throws {
        var req = try request("me/profile")
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try JSONEncoder().encode(ProfileBody(name: name, avatarJPEG: avatarJPEG, extra: extra))
        try await applyUserResponse(for: user, req)
    }

    func fetchUserAvatar(for user: User) async throws -> Data {
        try await sendUserRequest(request("me/avatar"), for: user)
    }

    func updateUserExtra(_ extra: [String: JSONValue], for user: User) async throws {
        var req = try request("me/extra")
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.httpBody = try JSONEncoder().encode(ExtraBody(extra: extra))
        try await applyUserResponse(for: user, req)
    }
    private func applyUserResponse(for user: User, _ request: URLRequest) async throws {
        let previous = currentSession?.user
        let data = try await sendUserRequest(request, for: user)
        guard userModel === user else { throw PebbleError.accountMismatch }
        try await applyServerUser(JSONDecoder().decode(UserPayload.self, from: data), previously: previous)
    }

    private func sendUserRequest(_ request: URLRequest, for user: User) async throws -> Data {
        guard userModel === user, currentSession != nil else { throw PebbleError.accountMismatch }
        let version = generation
        let data = try await send(request, generation: version)
        guard version == generation else { throw PebbleError.accountMismatch }
        return data
    }

    public func methods() async throws -> AuthCapabilities { try JSONDecoder().decode(AuthCapabilities.self, from: await call("methods")) }
    public func requestCode(channel: String = "email", target: String, purpose: String = "login", locale: String? = nil, region: String? = nil) async throws -> VerificationChallenge {
        let language = notificationLanguage()
        let signed = purpose == "bind" || purpose == "reverify"
        let data = try await call(signed ? "me/challenges" : "challenges", ["channel":channel,"target":target,"purpose":purpose,"locale":locale ?? language.locale,"region":region ?? language.region], signed: signed)
        return try JSONDecoder().decode(VerificationChallenge.self, from: data)
    }
    @discardableResult public func verifyCode(_ challenge: VerificationChallenge, channel: String = "email", target: String, code: String, purpose: String = "login", password: String = "", name: String = "") async throws -> AuthSession {
        try await loginCall("verify", fields: ["challenge_id":challenge.challengeID,"channel":channel,"target":target,"code":code,"purpose":purpose,"password":password,"name":name])
    }
    @discardableResult public func login(channel: String = "email", target: String, password: String) async throws -> AuthSession {
        try await loginCall("password/login", fields: ["channel":channel,"target":target,"password":password])
    }
    @discardableResult public func loginAnonymously() async throws -> AuthSession { try await loginCall("anonymous", fields: [:]) }
    public func resetPassword(_ challenge: VerificationChallenge, channel: String, target: String, code: String, password: String) async throws {
        _ = try await call("password/reset", ["challenge_id":challenge.challengeID,"channel":channel,"target":target,"code":code,"password":password,"purpose":"reset"])
    }
    public func reverify(password: String) async throws { _ = try await call("me/reverify", ["password":password], signed:true) }
    public func reverify(_ challenge: VerificationChallenge, channel: String, target: String, code: String) async throws {
        _ = try await call("me/reverify", ["challenge_id":challenge.challengeID,"channel":channel,"target":target,"code":code], signed:true)
    }
    public func identities() async throws -> [BoundIdentity] { try JSONDecoder().decode([BoundIdentity].self, from: await call("me/identities", signed:true)) }
    public func devices() async throws -> [AuthDevice] { try JSONDecoder().decode([AuthDevice].self, from: await call("me/devices", signed:true)) }
    public func sessions() async throws -> [DeviceSession] { try JSONDecoder().decode([DeviceSession].self, from: await call("me/sessions", signed:true)) }
    public func revokeSession(_ sessionID: String) async throws { _ = try await call("me/sessions/revoke", ["session_id":sessionID], signed:true) }
    public func revokeDevice(_ deviceID: String) async throws { _ = try await call("me/devices/revoke", ["device_id":deviceID], signed:true) }
    @discardableResult public func bind(_ challenge: VerificationChallenge, channel: String, target: String, code: String, password: String = "") async throws -> AuthSession {
        try await sessionCall("me/bind", ["challenge_id":challenge.challengeID,"channel":channel,"target":target,"code":code,"password":password,"purpose":"bind"], signed:true)
    }
    public func unbind(identityID: String) async throws {
        let version = generation
        _ = try await call("me/unbind", ["identity_id":identityID], signed:true)
        guard version == generation else { throw PebbleError.accountMismatch }
        try await clearLocalSession()
    }
    @discardableResult public func changePassword(_ password: String) async throws -> AuthSession {
        try await sessionCall("me/password", ["password":password], signed:true)
    }
    public func prepareOAuth(provider: String, binding: Bool = false) async throws -> OAuthChallenge {
        try JSONDecoder().decode(OAuthChallenge.self, from: await call(binding ? "me/oauth/prepare" : "oauth/prepare", ["provider":provider], signed:binding))
    }
    @discardableResult public func completeOAuth(_ challenge: OAuthChallenge, state: String, code: String, binding: Bool = false) async throws -> AuthSession {
        guard state == challenge.state else { throw PebbleError.invalidResponse }
        var fields = try InstallationDevice.requestFields()
        fields.merge(["challenge_id":challenge.challengeID,"state":state,"code":code]) { _, new in new }
        return try await sessionCall(binding ? "me/oauth/complete" : "oauth/complete", fields, signed:binding)
    }
    /// Authorizes an HTTP request to the configured server.
    public func authorize(_ original: URLRequest) async throws -> URLRequest {
        guard let scheme = baseURL.scheme?.lowercased(), ["http", "https"].contains(scheme),
              original.url?.scheme?.lowercased() == scheme,
              original.url?.host == baseURL.host, original.url?.port == baseURL.port else {
            throw PebbleError.invalidResponse
        }
        let version = generation
        if let c = currentSession, c.expiresAt <= Int64(Date().timeIntervalSince1970) { _ = try await refresh() }
        guard version == generation else { throw PebbleError.accountMismatch }
        guard let credentials = currentSession else { throw AuthAPIError(code:"AUTH_REQUIRED",message:"请先登录",status:401) }
        var request = original; request.setValue("Bearer " + credentials.accessToken, forHTTPHeaderField:"Authorization")
        return try RequestSigner.sign(request, credentials:credentials)
    }
    /// Refreshes once if the server rejects the access token.
    public func send(_ original: URLRequest) async throws -> Data {
        try await send(original, generation: generation)
    }

    func sendProfileRequest(_ path: String, body: Data? = nil, account: DatabaseSession) async throws -> Data {
        guard databaseSession == account else { throw PebbleError.accountMismatch }
        var request = try self.request(path)
        if let body {
            request.httpMethod = "POST"
            request.httpBody = body
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        return try await send(request, generation: generation)
    }

    private func send(_ original: URLRequest, generation version: Int) async throws -> Data {
        let request = try await authorize(original)
        guard version == generation else { throw PebbleError.accountMismatch }
        do {
            return try await sendAuthorized(request, generation: version)
        } catch let error as AuthAPIError where error.requiresAccessRefresh {
            guard version == generation else { throw PebbleError.accountMismatch }
            if request.value(forHTTPHeaderField: "Authorization") == currentSession.map({ "Bearer " + $0.accessToken }) {
                _ = try await refresh()
            }
            guard version == generation else { throw PebbleError.accountMismatch }
            let retry = try await authorize(original)
            return try await sendAuthorized(retry, generation: version)
        }
    }

    private func sendAuthorized(_ request: URLRequest, generation version: Int) async throws -> Data {
        guard version == generation else { throw PebbleError.accountMismatch }
        do {
            let data = try await transport(request)
            guard version == generation else { throw PebbleError.accountMismatch }
            return data
        } catch let error as AuthAPIError {
            if error.endsSession { await endSession(generation: version) }
            throw error
        }
    }

    @discardableResult public func refresh() async throws -> AuthSession {
        if let task = refreshTask { return try await task.value }
        guard let existing = currentSession else { throw AuthAPIError(code: "AUTH_REQUIRED", message: "请先登录", status: 401) }
        let version = generation
        let task = Task { try await self.performRefresh(existing, generation: version) }
        refreshTask = task
        defer { if version == generation { refreshTask = nil } }
        return try await task.value
    }

    private func performRefresh(_ existing: AuthSession, generation version: Int) async throws -> AuthSession {
        let request = try self.request("refresh", ["refresh_token": existing.refreshToken])
        let signed = try RequestSigner.sign(request, credentials: existing)
        let data = try await sendAuthorized(signed, generation: version)
        guard version == generation else { throw PebbleError.accountMismatch }
        var updated = try JSONDecoder().decode(AuthSession.self, from:data)
        guard let current = currentSession?.user, updated.user.principal == current.principal else { throw PebbleError.accountMismatch }
        if !acceptsUser(updated.user, over: current, previously: existing.user) {
            updated.user = current
        }
        try save(updated)
        await updateUserModel(updated.user)
        guard version == generation else { throw PebbleError.accountMismatch }
        publish(.tokenRefreshed)
        return updated
    }

    private func acceptsUser(_ record: UserPayload, over current: UserPayload, previously: UserPayload?) -> Bool {
        // The server serializes UTC timestamps with fixed precision.
        if let updated = record.updated, let latest = current.updated, updated != latest {
            return updated > latest
        }
        // Equal timestamps can occur within one millisecond. An HTTP response
        // may have been overtaken by a profile received while it was in flight.
        return previously == nil || previously == current
    }

    func applyServerUser(_ record: UserPayload, previously: UserPayload? = nil) async throws {
        guard var existing = currentSession, existing.user.principal == record.principal else { throw PebbleError.accountMismatch }
        guard existing.user != record, acceptsUser(record, over: existing.user, previously: previously) else { return }
        let changed = !existing.user.hasSameProfile(as: record)
        existing.user = record
        try save(existing)
        let version = generation
        await updateUserModel(record)
        if changed, version == generation, currentSession?.user.hasSameProfile(as: record) == true { publish(.userUpdated) }
    }
    private func endSession(generation version: Int) async {
        guard version == generation, currentSession != nil else { return }
        do { try await clearLocalSession() }
        catch { PebbleLogger.log("Auth", "Could not remove stored session type=\(type(of: error))") }
    }

    public func clearLocalSession() async throws {
        resetSessionTasks()
        let version = generation
        currentSession = nil
        let model = userModel
        userModel = nil
        let deletion = Result { try storage?.delete() }
        await model?.applySignedOut()
        if version == generation { publish(.signedOut) }
        _ = try deletion.get()
    }

    private func resetSessionTasks() {
        generation += 1
        refreshTask?.cancel()
        refreshTask = nil
        disconnectEvents()
    }

    func startEvents() {
        eventsEnabled = true
        connectEvents()
    }

    func stopEvents() {
        eventsEnabled = false
        disconnectEvents()
    }

    private func connectEvents() {
        guard eventsEnabled, currentSession != nil, eventStreamTask == nil else { return }
        let id = UUID()
        eventStreamID = id
        eventStreamTask = Task { [weak self] in
            await self?.runEvents(id)
        }
    }

    private func disconnectEvents() {
        eventStreamID = nil
        eventStreamTask?.cancel()
        eventStreamTask = nil
    }

    private func runEvents(_ id: UUID) async {
        var retrySeconds = 1
        while eventStreamID == id, !Task.isCancelled {
            let version = generation
            do {
                var original = try request("events")
                original.setValue("text/event-stream", forHTTPHeaderField: "Accept")
                let request = try await authorize(original)
                guard eventStreamID == id, !Task.isCancelled else { return }
                let (bytes, response) = try await session.bytes(for: request, delegate: NoAuthRedirects())
                defer { bytes.task.cancel() }
                guard let http = response as? HTTPURLResponse else { throw PebbleError.invalidResponse }
                guard http.statusCode == 200 else {
                    var body = Data()
                    for try await byte in bytes {
                        guard body.count < 4096 else { break }
                        body.append(byte)
                    }
                    let error = try? JSONDecoder().decode(ErrorBody.self, from: body)
                    let failure = AuthAPIError(code: error?.code ?? "HTTP_ERROR",
                                               message: error?.message ?? "事件连接失败", status: http.statusCode)
                    if failure.requiresAccessRefresh {
                        guard eventStreamID == id, !Task.isCancelled else { return }
                        if request.value(forHTTPHeaderField: "Authorization") == currentSession.map({ "Bearer " + $0.accessToken }) {
                            _ = try await refresh()
                        }
                    } else {
                        throw failure
                    }
                    try await Task.sleep(for: .seconds(1))
                    continue
                }
                guard http.mimeType == "text/event-stream" else { throw PebbleError.invalidResponse }
                var event = ""
                var data: [String] = []
                var lineBytes = Data()
                for try await byte in bytes {
                    if byte != 10 {
                        lineBytes.append(byte)
                        continue
                    }
                    guard eventStreamID == id, !Task.isCancelled else { return }
                    if lineBytes.last == 13 { lineBytes.removeLast() }
                    let line = String(decoding: lineBytes, as: UTF8.self)
                    lineBytes.removeAll(keepingCapacity: true)
                    if line.isEmpty {
                        if event == "user.updated", !data.isEmpty {
                            let record = try JSONDecoder().decode(UserPayload.self, from: Data(data.joined(separator: "\n").utf8))
                            try await applyServerUser(record)
                            retrySeconds = 1
                        } else if event == "session.ended" {
                            let body = try JSONDecoder().decode(ErrorBody.self, from: Data(data.joined(separator: "\n").utf8))
                            if let code = body.code, AuthAPIError(code: code, message: "", status: 401).endsSession {
                                await endSession(generation: version)
                                return
                            }
                        }
                        event = ""
                        data.removeAll(keepingCapacity: true)
                    } else if line.hasPrefix("event:") {
                        event = String(line.dropFirst(line.hasPrefix("event: ") ? 7 : 6))
                    } else if line.hasPrefix("data:") {
                        data.append(String(line.dropFirst(line.hasPrefix("data: ") ? 6 : 5)))
                    }
                }
            } catch let error as AuthAPIError where error.endsSession {
                guard eventStreamID == id, !Task.isCancelled else { return }
                await endSession(generation: version)
                return
            } catch {
                guard eventStreamID == id, !Task.isCancelled else { return }
                PebbleLogger.log("Auth", "Event stream interrupted type=\(type(of: error))")
            }
            guard eventStreamID == id, !Task.isCancelled else { return }
            try? await Task.sleep(for: .milliseconds(retrySeconds * 1000 + Int.random(in: 0...250)))
            retrySeconds = min(retrySeconds * 2, 30)
        }
    }

    public func logout() async throws {
        let previous = currentSession
        defer { if let previous { revokeInBackground(previous) } }
        try await clearLocalSession()
    }

    private func revokeInBackground(_ previous: AuthSession) {
        Task {
            do {
                let request = try self.request("logout", ["refresh_token": previous.refreshToken])
                let signed = try RequestSigner.sign(request, credentials: previous)
                _ = try await self.transport(signed)
            } catch {
                PebbleLogger.log("Auth", "Remote logout interrupted type=\(type(of: error))")
            }
        }
    }
}

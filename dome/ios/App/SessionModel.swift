import AuthenticationServices
import Network
import Observation
import OSLog
import SwiftUI
import PebbleSDK

@MainActor
@Observable
final class SessionModel {
    private(set) var user: User?
    private(set) var restoring = true
    var working: Bool { performing || loggingOut }
    private var performing = false
    private var loggingOut = false
    var errorMessage: String?

    #if DEBUG
    private(set) var endpoint = UserDefaults.standard.string(forKey: "sync.endpoint") ?? "http://127.0.0.1:8090"
    #else
    private let endpoint = Bundle.main.object(forInfoDictionaryKey: "SyncServerURL") as? String ?? ""
    #endif

    @ObservationIgnored private var pebble: Pebble?
    @ObservationIgnored private var auth: AuthClient?
    @ObservationIgnored private var userObservation: UserObservation?
    @ObservationIgnored private var realtimeClient: RealtimeClient?
    @ObservationIgnored private var realtimeTransitionTask: Task<Void, Never>?
    @ObservationIgnored private var realtimeGeneration = 0
    @ObservationIgnored private var realtimeDesired = false
    @ObservationIgnored private var sceneIsActive = true
    @ObservationIgnored private let networkMonitor = NWPathMonitor()
    @ObservationIgnored private let networkQueue = DispatchQueue(label: "SyncDemo.NetworkMonitor")
    @ObservationIgnored private let apple = AppleSignInPresenter()
    private static let logger = Logger(subsystem: "SyncDemo", category: "Session")

    init() {
        networkMonitor.pathUpdateHandler = { [weak self] path in
            guard path.status == .satisfied else { return }
            Task { @MainActor [weak self] in
                self?.restartRealtimeSync()
            }
        }
        networkMonitor.start(queue: networkQueue)
    }

    deinit {
        networkMonitor.cancel()
    }

    func restore() async {
        guard restoring else { return }
        defer { restoring = false }
        do {
            try await restoreSession()
        } catch {
            Self.logger.error("Session restore failed: \(error.localizedDescription, privacy: .private)")
        }
    }

    func login(email: String, password: String) async {
        await perform {
            let auth = try client()
            _ = try await auth.login(target: email, password: password)
            installUser(try await auth.user())
        }
    }

    func sendCode(email: String, purpose: String) async -> VerificationChallenge? {
        var challenge: VerificationChallenge?
        await perform {
            challenge = try await client().requestCode(target: email, purpose: purpose)
        }
        return challenge
    }

    func verify(
        _ challenge: VerificationChallenge,
        email: String,
        code: String,
        purpose: String,
        password: String
    ) async {
        await perform {
            let auth = try client()
            _ = try await auth.verifyCode(
                challenge,
                target: email,
                code: code,
                purpose: purpose,
                password: password
            )
            installUser(try await auth.user())
        }
    }

    func loginWithApple() async {
        await perform {
            let auth = try client()
            let challenge = try await auth.prepareOAuth(provider: "apple")
            let credential = try await apple.authorize(nonce: challenge.nonce, state: challenge.state)
            _ = try await auth.completeAppleLogin(challenge, credential: credential)
            installUser(try await auth.user())
        }
    }

    func saveProfile(name: String?, avatarJPEG: Data?, extra: [String: JSONValue]?) async -> Bool {
        var saved = false
        await perform {
            guard let editingUser = user else { return }
            try await editingUser.update(name: name, avatarJPEG: avatarJPEG, extra: extra)
            guard self.user === editingUser else { return }
            saved = true
        }
        return saved
    }

    func logout() async {
        guard user != nil else { return }
        loggingOut = true
        defer { loggingOut = false }
        errorMessage = nil
        clearUser()
        do {
            try await auth?.logout()
        } catch {
            Self.logger.error("Session removal failed: \(error.localizedDescription, privacy: .private)")
        }
    }

    #if DEBUG
    func updateEndpoint(_ value: String) async throws {
        let base = try serverURL(value)
        guard !working, !restoring, base.absoluteString != endpoint else { return }

        performing = true
        defer { performing = false }
        errorMessage = nil
        clearUser()
        auth = nil
        pebble = nil
        endpoint = base.absoluteString
        UserDefaults.standard.set(endpoint, forKey: "sync.endpoint")

        do {
            try await restoreSession()
        } catch {
            errorMessage = error.localizedDescription
        }
    }
    #endif

    func setSceneActive(_ active: Bool) {
        guard sceneIsActive != active else { return }
        sceneIsActive = active
        if active, let user {
            startRealtimeSync(for: user)
        } else {
            stopRealtimeSync()
        }
    }

    private func restoreSession() async throws {
        let auth = try client()
        try await auth.restoreSession()
        guard let cachedUser = await auth.currentUser else { return }
        installUser(cachedUser)
    }

    private func client() throws -> AuthClient {
        if let auth { return auth }
        return try platform().auth
    }

    func database() throws -> DatabaseClient {
        try platform().database
    }

    func platform() throws -> Pebble {
        if let pebble { return pebble }
        let client = Pebble(url: try serverURL(endpoint))
        pebble = client
        auth = client.auth
        return client
    }

    private func installUser(_ newUser: User) {
        guard user !== newUser else {
            startRealtimeSync(for: newUser)
            return
        }

        stopRealtimeSync()
        userObservation?.cancel()
        userObservation = nil
        user = newUser
        userObservation = newUser.observeChanges { [weak self, weak newUser] change in
            guard let self, let newUser, self.user === newUser else { return }
            self.handle(change)
        }
        startRealtimeSync(for: newUser)
    }

    private func handle(_ change: UserChange) {
        switch change {
        case .updated:
            // The Pebble User is itself @Observable; views read its fields directly.
            return
        case .signedOut:
            let observation = userObservation
            userObservation = nil
            user = nil
            errorMessage = nil
            stopRealtimeSync()
            // User publishes callbacks from its observer collection. Cancel after publication
            // returns so removing this token cannot mutate that collection while it is iterated.
            Task { @MainActor in observation?.cancel() }
        }
    }

    private func clearUser() {
        let observation = userObservation
        userObservation = nil
        user = nil
        stopRealtimeSync()
        observation?.cancel()
    }

    private func startRealtimeSync(for user: User) {
        guard sceneIsActive, self.user === user else { return }
        setRealtimeActive(true)
    }

    private func restartRealtimeSync() {
        guard sceneIsActive, user != nil else { return }
        setRealtimeActive(true, forceRestart: true)
    }

    private func stopRealtimeSync() {
        setRealtimeActive(false)
    }

    private func setRealtimeActive(_ active: Bool, forceRestart: Bool = false) {
        let oldClient = realtimeClient
        let targetClient: RealtimeClient?

        if active {
            guard sceneIsActive, user != nil else { return }
            do {
                let platform = try self.platform()
                _ = try client()
                targetClient = platform.realtime
            } catch {
                Self.logger.error("Realtime start failed: \(error.localizedDescription, privacy: .private)")
                return
            }
            if !forceRestart, realtimeDesired, oldClient != nil { return }
            realtimeClient = targetClient
        } else {
            guard realtimeDesired || oldClient != nil else { return }
            targetClient = oldClient
            realtimeClient = nil
        }

        realtimeDesired = active
        realtimeGeneration &+= 1
        let generation = realtimeGeneration
        let principal = user?.principal
        let previousTransition = realtimeTransitionTask

        realtimeTransitionTask = Task { [weak self] in
            await previousTransition?.value
            guard let self, self.realtimeGeneration == generation else { return }

            if forceRestart, let oldClient {
                await oldClient.stop()
            }
            guard self.realtimeGeneration == generation else { return }

            guard active, let targetClient else {
                if let targetClient { await targetClient.stop() }
                return
            }
            guard self.sceneIsActive, self.user?.principal == principal else { return }

            do {
                try await targetClient.start()
            } catch {
                guard self.realtimeGeneration == generation else { return }
                Self.logger.error("Realtime start failed: \(error.localizedDescription, privacy: .private)")
            }
        }
    }

    private func serverURL(_ input: String) throws -> URL {
        let value = input.trimmingCharacters(in: .whitespacesAndNewlines)
        #if !DEBUG
        guard !value.isEmpty else { throw DemoError.message("此版本尚未配置生产服务地址。") }
        #endif
        guard var parts = URLComponents(string: value),
              let host = parts.host?.lowercased(), !host.isEmpty,
              let scheme = parts.scheme?.lowercased(), ["http", "https"].contains(scheme),
              parts.user == nil, parts.password == nil, parts.query == nil, parts.fragment == nil,
              parts.port.map({ (1...65535).contains($0) }) ?? true else {
            throw DemoError.message("请输入完整的 HTTP 或 HTTPS 服务地址，不含账号、查询参数或片段。")
        }
        #if !DEBUG && !targetEnvironment(simulator)
        if ["127.0.0.1", "localhost", "::1", "[::1]"].contains(host) {
            throw DemoError.message("真机请填写电脑的局域网 IP，回环地址指向手机自身。")
        }
        #endif
        parts.scheme = scheme
        parts.host = host
        if parts.percentEncodedPath == "/" { parts.path = "" }
        guard let url = parts.url else { throw DemoError.message("服务地址无效。") }
        return url
    }

    private func perform(_ operation: () async throws -> Void) async {
        guard !working, !restoring else { return }
        errorMessage = nil
        performing = true
        defer { performing = false }
        let activeUser = user

        do {
            try await operation()
        } catch let error as ASAuthorizationError where error.code == .canceled {
            return
        } catch is CancellationError {
            return
        } catch {
            if user === activeUser { errorMessage = error.localizedDescription }
        }
    }
}

enum DemoError: LocalizedError {
    case message(String)

    var errorDescription: String? {
        switch self {
        case .message(let text): text
        }
    }
}

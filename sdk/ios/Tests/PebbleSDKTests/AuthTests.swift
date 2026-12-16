import XCTest
import Foundation
import Observation
@testable import PebbleSDK

final class AuthTests: XCTestCase {
    private func client(storage: SessionStore? = nil) -> AuthClient {
        let config = URLSessionConfiguration.ephemeral;config.protocolClasses = [StubProtocol.self]
        return AuthClient(baseURL:URL(string:"https://example.test")!,session:URLSession(configuration:config), storage: storage)
    }
    func testVerifiedRegistrationAndSignedIdentityRequest() async throws {
        let auth = client();let credentials = fixtureCredentials()
        StubProtocol.handler = { request in
            switch request.url!.path {
            case "/api/auth/v1/challenges": return (200,Data("{\"challenge_id\":\"challenge\",\"expires_at\":1700000300,\"retry_after\":60}".utf8))
            case "/api/auth/v1/verify": return (200,try JSONEncoder().encode(credentials))
            case "/api/auth/v1/me/identities":
                XCTAssertEqual(request.value(forHTTPHeaderField:"Authorization"),"Bearer token")
                XCTAssertNotNil(request.value(forHTTPHeaderField:"Signature"))
                XCTAssertNotNil(request.value(forHTTPHeaderField:"Content-Digest"))
                return (200,Data("[]".utf8))
            default: XCTFail("Unexpected old route: \(request.url!)");return (404,Data())
            }
        }
        let challenge = try await auth.requestCode(target:"a@example.test",purpose:"register")
        try await auth.verifyCode(challenge,target:"a@example.test",code:"123456",purpose:"register",password:"Strong password with random 4287!")
        let user = try await auth.user()
        XCTAssertEqual(user.principal,"users-id:alice")
        let identities = try await auth.identities();XCTAssertTrue(identities.isEmpty)
    }
    func testRefreshIsSharedAcrossConcurrentRequests() async throws {
        let auth = client();try await auth.restore(fixtureCredentials(expiry:1))
        let lock = NSLock();var refreshes = 0
        StubProtocol.handler = { request in
            if request.url!.path.hasSuffix("/refresh") {
                lock.lock();refreshes += 1;lock.unlock()
                XCTAssertNotNil(request.value(forHTTPHeaderField:"Signature"))
                return (200,try JSONEncoder().encode(fixtureCredentials(token:"renewed")))
            }
            XCTAssertEqual(request.value(forHTTPHeaderField:"Authorization"),"Bearer renewed")
            return (200,Data("[]".utf8))
        }
        async let one = auth.identities();async let two = auth.devices()
        _ = try await (one,two)
        XCTAssertEqual(refreshes,1)
    }
    @MainActor
    func testPebbleFacadePublishesUserUpdatesWithoutRegressingProfile() async throws {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubProtocol.self]
        let pebble = Pebble(url: URL(string: "https://example.test")!, session: URLSession(configuration: config), persistSession: false)
        try await pebble.auth.restore(fixtureCredentials())
        let user = try await pebble.auth.user()
        let events = await pebble.auth.events()
        var iterator = events.makeAsyncIterator()
        let initialEvent = await iterator.next()
        XCTAssertEqual(initialEvent, .initialSession)

        let profile = fixtureCredentials().user
        let observation = expectation(description: "User.name Observation notification")
        withObservationTracking {
            _ = user.name
        } onChange: {
            observation.fulfill()
        }
        let updated = UserPayload(id: profile.id, collectionId: profile.collectionId, name: "Updated elsewhere", avatar: profile.avatar, accountType: profile.accountType, status: profile.status, extra: profile.extra, updated: "2026-01-02 00:00:00.000Z")
        try await pebble.auth.applyServerUser(updated)
        XCTAssertEqual(user.name, "Updated elsewhere")
        XCTAssertEqual(XCTWaiter.wait(for: [observation], timeout: 0), .completed)
        let updateEvent = await iterator.next()
        XCTAssertEqual(updateEvent, .userUpdated)

        var stale = profile
        stale.updated = "2026-01-01 00:00:00.000Z"
        try await pebble.auth.applyServerUser(stale)
        XCTAssertEqual(user.name, updated.name)
        let persisted = await pebble.auth.currentSession?.user
        XCTAssertEqual(persisted, updated)
    }

    private var testSessionDefaults: UserDefaults?

    private func temporarySessionStore() throws -> SessionStore {
        let id = UUID().uuidString
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(id)
        let defaults = try XCTUnwrap(UserDefaults(suiteName: id))
        testSessionDefaults = defaults
        addTeardownBlock {
            defaults.removePersistentDomain(forName: id)
            try? FileManager.default.removeItem(at: directory)
        }
        return SessionStore(endpoint: URL(string: "https://example.test")!, directory: directory, defaultsSuite: id)
    }

    func testFailedRefreshKeepsLocalSession() async throws {
        let auth = client()
        try await auth.restore(fixtureCredentials(expiry: 1))
        StubProtocol.handler = { _ in throw URLError(.networkConnectionLost) }
        do {
            _ = try await auth.refresh()
            XCTFail("Expected a transport failure")
        } catch let error as URLError {
            XCTAssertEqual(error.code, .networkConnectionLost)
        }
        let retained = await auth.currentSession
        XCTAssertEqual(retained?.refreshToken, fixtureCredentials().refreshToken)
        StubProtocol.handler = { _ in (200, try JSONEncoder().encode(fixtureCredentials(token: "replacement"))) }
        let updated = try await auth.refresh()
        XCTAssertEqual(updated.accessToken, "replacement")
    }

    func testTerminalRefreshClearsStoredSession() async throws {
        let store = try temporarySessionStore()
        let auth = client(storage: store)
        try await auth.restore(fixtureCredentials(expiry: 1))
        StubProtocol.handler = { _ in (401, Data(#"{"code":"SESSION_REVOKED"}"#.utf8)) }
        do {
            _ = try await auth.refresh()
            XCTFail("Expected the server to reject the revoked session")
        } catch let error as AuthAPIError {
            XCTAssertEqual(error.code, "SESSION_REVOKED")
        }
        let current = await auth.currentSession
        XCTAssertNil(current)
        XCTAssertNil(try store.load())
    }

    @MainActor
    func testCachedSessionRestoresWithoutNetworkAndIsInvalidatedWithoutMarker() async throws {
        let store = try temporarySessionStore()
        try store.save(fixtureCredentials(expiry: 1))
        StubProtocol.handler = { _ in
            XCTFail("Restoring a cached session should make no request")
            throw URLError(.notConnectedToInternet)
        }
        let auth = client(storage: store)
        try await auth.restoreSession()
        let user = try await auth.user()
        XCTAssertEqual(user.id, fixtureCredentials().user.id)

        let defaults = try XCTUnwrap(testSessionDefaults)
        defaults.removeObject(forKey: SessionStore.installationMarker)
        XCTAssertNil(try store.load())
    }

    func testInvalidSignatureDoesNotRefreshOrSignOut() async throws {
        let auth = client();try await auth.restore(fixtureCredentials());var calls = 0
        StubProtocol.handler = { _ in calls += 1;return (401,Data("{\"code\":\"INVALID_SIGNATURE\",\"message\":\"invalid\"}".utf8)) }
        do {_ = try await auth.identities();XCTFail("invalid signature accepted")}catch let e as AuthAPIError{XCTAssertEqual(e.code,"INVALID_SIGNATURE")}
        XCTAssertEqual(calls,1)
    }
    @MainActor
    func testClearingRevokedSessionNotifiesUserSignedOut() async throws {
        let auth = client()
        try await auth.restore(fixtureCredentials())
        let user = try await auth.user()
        var changes: [UserChange] = []
        let observation = user.observeChanges { changes.append($0) }

        try await auth.clearLocalSession()

        XCTAssertFalse(user.isAuthenticated)
        XCTAssertEqual(changes, [.signedOut])
        let session = await auth.currentSession
        XCTAssertNil(session)
        withExtendedLifetime(observation) {}
    }

    @MainActor
    func testObservableUserProfileAndNonSwiftUIChangeCallback() async throws {
        let auth = client()
        try await auth.restore(fixtureCredentials())
        let profile = fixtureCredentials().user
        let updated = UserPayload(
            id: profile.id,
            collectionId: profile.collectionId,
            name: "Alicia",
            avatar: "avatar-key",
            accountType: profile.accountType,
            status: profile.status,
            extra: ["plan": .string("pro")]
        )
        StubProtocol.handler = { request in
            XCTAssertNotNil(request.value(forHTTPHeaderField: "Signature"))
            switch request.url!.path {
            case "/api/auth/v1/me":
                return (200, try JSONEncoder().encode(profile))
            case "/api/auth/v1/me/profile":
                return (200, try JSONEncoder().encode(updated))
            default:
                XCTFail("Unexpected user route: \(request.url!)")
                return (404, Data())
            }
        }

        let user = try await auth.user()
        XCTAssertEqual(user.name, "")
        var changes: [UserChange] = []
        let observation = user.observeChanges { changes.append($0) }
        try await user.update(name: "Alicia", extra: ["plan": .string("pro")])

        XCTAssertEqual(user.name, "Alicia")
        XCTAssertEqual(user.extra["plan"], .string("pro"))
        XCTAssertEqual(changes, [.updated])
        let current = try await auth.user()
        XCTAssertTrue(current === user)
        try await auth.clearLocalSession()
        XCTAssertFalse(user.isAuthenticated)
        XCTAssertEqual(changes, [.updated, .signedOut])
        observation.cancel()
    }

    func testRealServerSessionRefresh() async throws {
        let env = ProcessInfo.processInfo.environment
        guard let base = env["SYNC_E2E_URL"], let raw = env["SYNC_E2E_CREDENTIALS"] else {throw XCTSkip("Run scripts/e2e.py")}
        let auth = AuthClient(baseURL:URL(string:base)!)
        _ = raw
        guard let password = env["SYNC_E2E_PASSWORD"] else {throw XCTSkip("Missing E2E login")}
        var stale = try await auth.login(target:"swift@example.test",password:password)
        stale = AuthSession(accessToken:stale.accessToken,refreshToken:stale.refreshToken,sessionID:stale.sessionID,keyID:stale.keyID,signingKey:stale.signingKey,expiresAt:1,user:stale.user)
        try await auth.restore(stale)
        let devices = try await auth.devices();XCTAssertFalse(devices.isEmpty)
        let fresh = await auth.currentSession
        XCTAssertNotEqual(stale.refreshToken,fresh?.refreshToken)
        XCTAssertEqual(stale.user.id,fresh?.user.id)
        try await auth.logout()
    }

    @MainActor
    func testRealServerProfileEventsAcrossDevices() async throws {
        let env = ProcessInfo.processInfo.environment
        guard let base = env["SYNC_E2E_URL"], let raw = env["SYNC_E2E_EVENTS_CREDENTIALS"],
              let password = env["SYNC_E2E_PASSWORD"] else { throw XCTSkip("Run scripts/e2e.py") }
        let url = try XCTUnwrap(URL(string: base))
        var credentials = try JSONDecoder().decode(AuthSession.self, from: Data(raw.utf8))
        let original = credentials.user
        credentials.user = UserPayload(
            id: original.id, collectionId: original.collectionId, name: "过期的本地资料",
            avatar: original.avatar, accountType: original.accountType, status: original.status,
            extra: original.extra, updated: original.updated
        )
        let reader = Pebble(url: url, persistSession: false)
        try await reader.auth.restore(credentials)
        let writer = Pebble(url: url, persistSession: false)
        let writerSession = try await writer.auth.login(target: "swift@example.test", password: password)
        XCTAssertNotEqual(writerSession.sessionID, credentials.sessionID)
        let receivingUser = try await reader.auth.user()
        let writingUser = try await writer.auth.user()
        let onlineName = "在线更新 " + UUID().uuidString
        let offlineName = "重连快照 " + UUID().uuidString
        let initial = expectation(description: "Profile snapshot arrived before the next write")
        let online = expectation(description: "Second device received the committed profile")
        let offline = expectation(description: "Second device received the latest profile on reconnect")
        let revoked = expectation(description: "Revoked connection signed out")
        let observer = receivingUser.observeChanges { change in
            switch change {
            case .signedOut: revoked.fulfill()
            case .updated:
                if receivingUser.name == original.name { initial.fulfill() }
                if receivingUser.name == onlineName { online.fulfill() }
                if receivingUser.name == offlineName { offline.fulfill() }
            }
        }
        defer { observer.cancel() }
        do {
            try await reader.realtime.start()
            await fulfillment(of: [initial], timeout: 5)
            try await writingUser.update(name: onlineName)
            await fulfillment(of: [online], timeout: 5)
            XCTAssertEqual(receivingUser.name, onlineName)

            await reader.realtime.stop()
            try await writingUser.update(name: offlineName)
            XCTAssertEqual(receivingUser.name, onlineName)
            try await reader.realtime.start()
            await fulfillment(of: [offline], timeout: 5)
            let reused = try await reader.auth.user()
            XCTAssertTrue(reused === receivingUser)

            try await writer.auth.revokeSession(credentials.sessionID)
            // Update from the surviving device to wake the revoked connection.
            try await writingUser.update(name: "会话撤销 " + UUID().uuidString)
            await fulfillment(of: [revoked], timeout: 5)
            XCTAssertFalse(receivingUser.isAuthenticated)
        } catch {
            await reader.realtime.stop()
            throw error
        }
        await reader.realtime.stop()
    }

    func testSharedSignatureVector() throws {
        var root = URL(fileURLWithPath:#filePath);for _ in 0..<5 {root.deleteLastPathComponent()}
        let v = try JSONDecoder().decode(Vector.self,from:Data(contentsOf:root.appendingPathComponent("testdata/request-signature-v1.json")))
        var request = URLRequest(url:URL(string:v.url)!);request.httpMethod = "POST";request.httpBody = Data(v.body.utf8)
        request.setValue(v.authorization,forHTTPHeaderField:"Authorization");request.setValue(v.content_type,forHTTPHeaderField:"Content-Type")
        let signed = try RequestSigner.sign(request,credentials:fixtureCredentials(token:"abc"),now:Date(timeIntervalSince1970:TimeInterval(v.created)),nonce:v.nonce)
        XCTAssertEqual(signed.value(forHTTPHeaderField:"Signature-Input"),v.signature_input)
        XCTAssertEqual(signed.value(forHTTPHeaderField:"Signature"),v.signature)
        XCTAssertEqual(signed.value(forHTTPHeaderField:"Content-Digest"),v.content_digest)
    }
}
private struct Vector: Decodable {let url,body,authorization,content_type,content_digest,signature_input,signature,nonce:String;let created:Int64}

extension AuthTests {
    func testCurrentAppLanguageIsSentAndCanBeOverridden() async throws {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [StubProtocol.self]
        let auth = AuthClient(baseURL: URL(string:"https://example.test")!, session: URLSession(configuration:configuration), notificationLanguage: { NotificationLanguage(languages:["zh-Hant", "en-US"], region:"TW") })
        var count = 0
        StubProtocol.handler = { request in
            count += 1
            XCTAssertEqual(request.value(forHTTPHeaderField:"Accept-Language"), "zh-Hant, en-US;q=0.9")
            var body = request.httpBody
            if body == nil, let stream = request.httpBodyStream {
                stream.open(); defer { stream.close() }
                var data = Data(); var buffer = [UInt8](repeating:0,count:1024)
                while stream.hasBytesAvailable { let n = stream.read(&buffer,maxLength:buffer.count); if n <= 0 { break }; data.append(contentsOf:buffer.prefix(n)) }
                body = data
            }
            let json = try JSONSerialization.jsonObject(with:XCTUnwrap(body)) as! [String:String]
            XCTAssertEqual(json["locale"], count == 1 ? "zh-Hant" : "ja-JP")
            XCTAssertEqual(json["region"], count == 1 ? "TW" : "JP")
            return (200,Data("{\"challenge_id\":\"challenge\",\"expires_at\":1700000300,\"retry_after\":60,\"locale\":\"zh-TW\"}".utf8))
        }
        let challenge = try await auth.requestCode(target:"a@example.test")
        XCTAssertEqual(challenge.locale,"zh-TW")
        _ = try await auth.requestCode(target:"b@example.test",locale:"ja-JP",region:"JP")
        XCTAssertEqual(count,2)
    }

    func testNotificationLanguageUsesSystemDefaults() {
        let context = NotificationLanguage.current
        XCTAssertEqual(context.languages,Locale.preferredLanguages)
        XCTAssertEqual(context.region,Locale.current.region?.identifier ?? "")
        XCTAssertFalse(context.acceptLanguage.isEmpty)
    }
}

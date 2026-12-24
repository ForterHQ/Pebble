import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers
import XCTest
@testable import PebbleSDK

@MainActor
final class AuthTests: XCTestCase {
    func testRestoresProtectedSessionWithoutNetwork() async throws {
        let path = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: path) }
        let endpoint = URL(string: "https://example.test")!
        let store = TestStorage()
        let first = try await testClient(endpoint: endpoint, directory: path, store: store)
        try await first.auth.restoreBytes(fixtureCredentials())
        await first.close()

        store.simulateReadFailure("session")
        do {
            let unexpected = try await testClient(endpoint: endpoint, directory: path, store: store)
            await unexpected.close()
            XCTFail("读取失败应提示重试")
        } catch let error as PebbleError {
            XCTAssertEqual(error.code, .secureStorageUnavailable)
        }
        store.simulateReadFailure(nil)
        let client = try await testClient(endpoint: endpoint, directory: path, store: store)
        let user = try XCTUnwrap(client.currentUser())
        XCTAssertEqual(user.id, "alice")
        XCTAssertTrue(user === client.currentUser())
        await client.close()
        XCTAssertFalse(user.isAuthenticated)

        store.write(key: "preferences", bytes: nil)
        let reinstalled = try await testClient(endpoint: endpoint, directory: path, store: store)
        XCTAssertNil(reinstalled.currentUser())
        await reinstalled.close()
    }

    func testProfileCannotContainPassword() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let client = try await testClient(endpoint: URL(string: "https://example.test")!, directory: root)
        do {
            try await client.auth.updateUser(.profile(extra: ["password": "forbidden"]))
            XCTFail("扩展资料必须拒绝密码")
        } catch let error as PebbleError {
            XCTAssertEqual(error.code, .invalidArgument)
        }
        await client.close()
    }

    #if os(macOS)
    func testRealServerRegistrationAndDedicatedPasswordChange() async throws {
        let endpoint = try testEndpointOrSkip()
        let mailbox = try XCTUnwrap(ProcessInfo.processInfo.environment["SYNC_E2E_MAILBOX"])
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let store = TestStorage()
        let client = try await PebbleClient.open(.init(url: endpoint, environment: .development,
            storage: .init(directory: root), notificationLanguage: { .init(languages: ["zh-CN"], region: "CN") }), storage: store)
        defer { Task { await client.close(); try? FileManager.default.removeItem(at: root) } }
        let email = "signup-sdk@example.test"
        let password = UUID().uuidString
        let nextPassword = UUID().uuidString
        let challenge = try await client.auth.sendOTP(to: .email(email), purpose: .signUp)
        XCTAssertGreaterThan(challenge.retryAfter, 0)
        let code = try String(contentsOfFile: mailbox, encoding: .utf8)
        let session = try await client.auth.signUp(challenge, code: code, password: password, name: "注册测试")
        XCTAssertEqual(client.currentUser()?.email, email)
        XCTAssertEqual(client.currentUser()?.id, session.userID)
        try await client.auth.updateUser(.profile(name: "资料修改"))
        do {
            try await client.auth.changePassword(nextPassword)
            XCTFail("修改密码需要近期验证")
        } catch let error as PebbleError {
            XCTAssertEqual(error.code, .reauthenticationRequired)
        }
        try await client.auth.reauthenticate(password: password)
        try await client.auth.changePassword(nextPassword)
        try await client.auth.signOut()
        let loggedIn = try await client.auth.signInWithPassword(email: email, password: nextPassword)
        XCTAssertEqual(session.userID, loggedIn.userID)
        store.simulateReadFailure("installation")
        do {
            try await client.auth.signOut()
            XCTFail("退出时安全存储异常应报告给应用")
        } catch let error as PebbleError {
            XCTAssertEqual(error.code, .secureStorageUnavailable)
        }
        XCTAssertNil(client.currentUser())
        await client.close()
        store.simulateReadFailure(nil)
        let reopened = try await testClient(endpoint: endpoint, directory: root, store: store)
        XCTAssertNil(reopened.currentUser())
        await reopened.close()
    }
    #endif

    func testRealServerSessionRefresh() async throws {
        let endpoint = try testEndpointOrSkip()
        let raw = try XCTUnwrap(ProcessInfo.processInfo.environment["SYNC_E2E_CREDENTIALS"])
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let client = try await testClient(endpoint: endpoint, directory: root)
        defer { Task { await client.close(); try? FileManager.default.removeItem(at: root) } }
        try await client.auth.restoreBytes(Data(raw.utf8))
        let before = try XCTUnwrap(client.currentUser())
        try await client.auth.refreshSession()
        XCTAssertTrue(before === client.currentUser())
    }

    func testRealServerProfileEventsAcrossDevices() async throws {
        let endpoint = try testEndpointOrSkip()
        let raw = try XCTUnwrap(ProcessInfo.processInfo.environment["SYNC_E2E_EVENTS_CREDENTIALS"])
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let first = try await testClient(endpoint: endpoint, directory: root.appending(path: "a"))
        let second = try await testClient(endpoint: endpoint, directory: root.appending(path: "b"))
        defer { Task { await first.close(); await second.close(); try? FileManager.default.removeItem(at: root) } }
        try await first.auth.restoreBytes(Data(raw.utf8))
        let current = try XCTUnwrap(first.currentUser())
        let profile = try first.users.get(current.id)
        XCTAssertTrue(profile === (try first.users.getMany([current.id, current.id]))[current.id])
        let password = try XCTUnwrap(ProcessInfo.processInfo.environment["SYNC_E2E_PASSWORD"])
        try await second.auth.signInWithPassword(email: "swift@example.test", password: password)
        let name = "iOS " + UUID().uuidString.prefix(8)
        try await second.auth.updateUser(.profile(name: String(name)))
        try await second.auth.updateUser(.avatar(jpeg()))
        try await waitFor { current.name == name && profile.name == name && profile.avatarURL != nil && current.avatarURL != nil }
        XCTAssertTrue(current === first.currentUser())
        let url = try XCTUnwrap(profile.avatarURL)
        let (body, response) = try await URLSession.shared.data(from: url)
        XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 200)
        XCTAssertEqual(Array(body.prefix(2)), [0xff, 0xd8])
        try await first.auth.signOut()
        XCTAssertNil(first.currentUser())
        XCTAssertFalse(current.isAuthenticated)
        XCTAssertNil(current.email)
        XCTAssertNil(current.phone)
        XCTAssertNil(current.avatarURL)
        XCTAssertTrue(current.extra.isEmpty)
        XCTAssertEqual(profile.state, .invalidated)
        let (_, revoked) = try await URLSession.shared.data(from: url)
        XCTAssertEqual((revoked as? HTTPURLResponse)?.statusCode, 404)
    }

    private func jpeg() throws -> Data {
        let imageContext = try XCTUnwrap(CGContext(data: nil, width: 32, height: 32, bitsPerComponent: 8, bytesPerRow: 0,
                                                  space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue))
        imageContext.setFillColor(red: 0.2, green: 0.4, blue: 0.7, alpha: 1)
        imageContext.fill(CGRect(x: 0, y: 0, width: 32, height: 32))
        let bytes = NSMutableData()
        let destination = try XCTUnwrap(CGImageDestinationCreateWithData(bytes, UTType.jpeg.identifier as CFString, 1, nil))
        CGImageDestinationAddImage(destination, try XCTUnwrap(imageContext.makeImage()), nil)
        XCTAssertTrue(CGImageDestinationFinalize(destination))
        return bytes as Data
    }
}

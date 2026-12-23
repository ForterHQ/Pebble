import XCTest
import Foundation
@testable import PebbleSDK

final class UsersTests: XCTestCase {
    func testSignedLookupCacheAndLocalObservation() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubProtocol.self]
        let pebble = Pebble(url: URL(string: "https://example.test")!, session: URLSession(configuration: config),
                            persistSession: false, databaseDirectory: directory)
        try await pebble.auth.restore(fixtureCredentials())
        defer { StubProtocol.handler = nil }

        let lookup = "/api/auth/v1/users/lookup"
        let body = Data("""
            {"users":[{"id":"bob","status":"updated","profile":{"id":"bob","name":"Bob","version":"original"}}]}
            """.utf8)
        StubProtocol.handler = { request in
            XCTAssertEqual(request.url?.path, lookup)
            XCTAssertEqual(request.httpMethod, "POST")
            XCTAssertNotNil(request.value(forHTTPHeaderField: "Signature"))
            return (200, body)
        }
        let remote = try await pebble.users.get("bob", policy: .remoteOnly)
        XCTAssertEqual(remote?.name, "Bob")
        let uncached = try await pebble.users.get("bob", policy: .localOnly)
        XCTAssertNil(uncached)

        let initial = expectation(description: "Initial local snapshot")
        let saved = expectation(description: "Saved profile snapshot")
        let cleared = expectation(description: "Removed profile snapshot")
        let observation = await pebble.users.watch("bob")
        let watcher = Task {
            var names: [String?] = []
            for try await profile in observation {
                names.append(profile?.name)
                if names.count == 1 { initial.fulfill() }
                if names.count == 2 { saved.fulfill() }
                if names.count == 3 { cleared.fulfill(); break }
            }
            return names
        }
        defer { watcher.cancel() }
        await fulfillment(of: [initial], timeout: 3)

        _ = try await pebble.users.get("bob", policy: .remoteAndStore)
        let cached = try await pebble.users.get("bob", policy: .localOnly)
        XCTAssertEqual(cached?.name, "Bob")
        await fulfillment(of: [saved], timeout: 3)

        StubProtocol.handler = { _ in
            (200, Data(#"{"users":[{"id":"bob","status":"unavailable"}]}"#.utf8))
        }
        let removed = try await pebble.users.get("bob", policy: .remoteAndStore)
        XCTAssertNil(removed)
        let after = try await pebble.users.get("bob", policy: .localOnly)
        XCTAssertNil(after)
        await fulfillment(of: [cleared], timeout: 3)
        watcher.cancel()
        let names = try await watcher.value
        XCTAssertEqual(names, [nil, "Bob", nil])
    }
}

import Foundation
import XCTest
import PebbleBindings

final class TestStorage: PlatformStorage, @unchecked Sendable {
    private let lock = NSLock()
    private var values: [String: Data] = [:]

    private var unavailableKey: String?

    func simulateReadFailure(_ key: String?) {
        lock.withLock { unavailableKey = key }
    }

    func read(key: String) -> StorageRead {
        lock.withLock {
            if key == unavailableKey { return .failed(reason: "安全存储暂时不可用") }
            return values[key].map { .data(bytes: $0) } ?? .missing
        }
    }

    @discardableResult
    func write(key: String, bytes: Data?) -> String? {
        lock.withLock { values[key] = bytes }
        return nil
    }
}

@testable import PebbleSDK

func fixtureCredentials(id: String = "alice") throws -> Data {
    try JSONSerialization.data(withJSONObject: [
        "access_token": "test", "refresh_token": "test", "session_id": "session-" + id, "key_id": "test",
        "signing_key": "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE", "expires_at": 1,
        "record": ["id": id, "collectionId": "users", "name": "Test", "account_type": "registered", "status": "active", "extra": [:]]
    ])
}

func testEndpointOrSkip() throws -> URL {
    guard let raw = ProcessInfo.processInfo.environment["SYNC_E2E_URL"], let endpoint = URL(string: raw) else {
        throw XCTSkip("Run make test-e2e to launch the isolated server")
    }
    return endpoint
}

@MainActor
func testClient(endpoint: URL, directory: URL, store: TestStorage = TestStorage(), schema: Schema? = nil, local: PebbleClient.LocalStoreConfiguration = .init()) async throws -> PebbleClient {
    try await PebbleClient.open(.init(
        url: endpoint, environment: .development, database: .init(schema: schema ?? Schema(tables: [])),
        localStore: local, storage: .init(directory: directory),
        sync: .init(enabledByDefault: false)
    ), storage: store)
}

@MainActor
func waitFor(_ test: () async throws -> Bool) async throws {
    for _ in 0..<60 {
        if try await test() { return }
        try await Task.sleep(for: .milliseconds(150))
    }
    XCTFail("未收到预期的数据更新")
}

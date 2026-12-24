import Foundation
import XCTest
@testable import PebbleSDK
import PebbleBindings

final class LocalDatabaseTests: XCTestCase {
    func testServiceErrorMakesItAcrossTheBridge() async throws {
        let service = try await PebbleService.open(
            endpoint: "https://example.test",
            environment: "development",
            userAgent: "PebbleTest/1.0",
            acceptLanguage: "en",
            allowInsecureHttp: false,
            deviceJson: Data(), databaseDirectory: FileManager.default.temporaryDirectory.path, streamsJson: Data()
        )
        do {
            _ = try await service.call(operation: "listFunctions", input: Data())
            XCTFail("Expected an authentication error")
        } catch ServiceError.Request(let failure) {
            XCTAssertEqual(failure.status, 401)
            XCTAssertEqual(failure.code, "AUTH_REQUIRED")
            XCTAssertEqual(failure.fieldsJson, "[]")
        }
        do {
            _ = try await service.activeReplica()
            XCTFail("Expected an authentication error opening a replica")
        } catch ServiceError.Request(let failure) {
            XCTAssertEqual(failure.code, "AUTH_REQUIRED")
        }
    }

    func testRustLibraryRoundTrip() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let database = try await LocalDatabase.open(path: directory.appendingPathComponent("test.sqlite").path, owner: "test")
        defer { database.close() }
        _ = try await database.writeTransaction([
            SqlStatement(sql: "CREATE TABLE todos (id INTEGER PRIMARY KEY, title TEXT)", arguments: []),
            SqlStatement(sql: "INSERT INTO todos VALUES (?, ?)", arguments: [.integer(value: .max), .text(value: "飞行 🪴")])
        ])
        let result = try await database.query(SqlStatement(sql: "SELECT id,title FROM todos", arguments: []))
        XCTAssertEqual(result.columns, ["id", "title"])
        XCTAssertEqual(result.rows, [[.integer(value: .max), .text(value: "飞行 🪴")]])
    }
}

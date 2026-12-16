import Foundation
import XCTest
@testable import PebbleSDK

final class AndroidInteropTests: XCTestCase {
    func testAndroidAndAppleUseTheSameSyncStream() async throws {
        let env = ProcessInfo.processInfo.environment
        guard let path = env["PEBBLE_INTEROP_FIXTURE"], let marker = env["PEBBLE_INTEROP_MARKER"] else {
            throw XCTSkip("Requires the Android interop test and a Development server with the todos stream")
        }
        struct Fixture: Decodable {
            let base: URL
            let email: String
            let password: String
        }
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: URL(fileURLWithPath: path)))
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        let pebble = Pebble(url: fixture.base, persistSession: false, databaseDirectory: directory)
        _ = try await pebble.auth.login(target: fixture.email, password: fixture.password)
        let column: (String) -> JSONValue = { .object(["name": .string($0), "type": .string("text")]) }
        let columns = ["title", "status", "tag_ids"].map(column)
        try await pebble.database.replaceSchema(["tables": .array([
            .object(["name": .string("todos"), "columns": .array(columns)])
        ])])
        let handle = try await pebble.subscribe("todos")
        try await pebble.setSyncEnabled(true)
        do {
            let android = try await waitForRecord(pebble.database, title: marker + "-android")
            let id = try XCTUnwrap(android["id"])
            guard case .string(let recordID) = id else { return XCTFail("Expected a text ID") }
            XCTAssertEqual(android["tag_ids"], .string(#"["android"]"#))
            _ = try await pebble.database.execute(DatabaseMutation(
                collection: "todos", operation: "update", id: recordID,
                data: ["title": .string(marker + "-apple")]
            ))
            _ = try await waitForRecord(pebble.database, title: marker + "-complete")
            await handle.unsubscribe()
            await pebble.realtime.stop()
            try await pebble.auth.clearLocalSession()
        } catch {
            await pebble.realtime.stop()
            throw error
        }
    }

    private func waitForRecord(_ database: DatabaseClient, title: String) async throws -> [String: JSONValue] {
        let watch = try await database.watch(DatabaseSQL("SELECT * FROM todos WHERE title=?", args: [.string(title)]))
        return try await withThrowingTaskGroup(of: [String: JSONValue].self) { tasks in
            tasks.addTask {
                for try await rows in watch {
                    if let record = rows.first { return record }
                }
                throw PebbleError.database("Android interop ended before the record arrived")
            }
            tasks.addTask {
                try await Task.sleep(for: .seconds(45))
                throw PebbleError.database("Android interop timed out waiting for \(title)")
            }
            defer { tasks.cancelAll() }
            let result = try await tasks.next()
            return try XCTUnwrap(result)
        }
    }
}

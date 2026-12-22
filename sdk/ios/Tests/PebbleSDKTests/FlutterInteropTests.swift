import Foundation
import XCTest
@testable import PebbleSDK

final class FlutterInteropTests: XCTestCase {
    func testExchangesChangesWithFlutter() async throws {
        let env = ProcessInfo.processInfo.environment
        guard let base = env["SYNC_E2E_URL"].flatMap(URL.init(string:)),
              let password = env["SYNC_E2E_PASSWORD"],
              let marker = env["PEBBLE_FLUTTER_INTEROP"] else {
            throw XCTSkip("Requires the Flutter interop fixture")
        }
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        let pebble = Pebble(url: base, persistSession: false, databaseDirectory: directory)
        _ = try await pebble.auth.login(target: "swift@example.test", password: password)
        try await pebble.database.replaceSchema(["tables": .array([
            .object(["name": .string("notes"), "columns": .array([
                .object(["name": .string("title"), "type": .string("text")])
            ])])
        ])])
        let handle = try await pebble.subscribe("notes")
        try await pebble.setSyncEnabled(true)
        do {
            let flutter = try await waitForRow(pebble.database, title: marker + " from Flutter")
            guard case .string(let id) = flutter["id"] else {
                throw PebbleError.database("Flutter row omitted its ID")
            }
            _ = try await pebble.database.execute(DatabaseMutation(
                collection: "notes", operation: "update", id: id,
                data: ["title": .string(marker + " from Swift")]
            ))
            _ = try await waitForRow(pebble.database, title: marker + " complete")
            await handle.unsubscribe()
            await pebble.realtime.stop()
            try await pebble.auth.clearLocalSession()
        } catch {
            await pebble.realtime.stop()
            throw error
        }
    }

    private func waitForRow(_ db: DatabaseClient, title: String) async throws -> [String: JSONValue] {
        let changes = try await db.watch(DatabaseSQL("SELECT id,title FROM notes WHERE title=?", args: [.string(title)]))
        return try await withThrowingTaskGroup(of: [String: JSONValue].self) { tasks in
            tasks.addTask {
                for try await rows in changes {
                    if let value = rows.first { return value }
                }
                throw PebbleError.database("Observation ended before the expected row arrived")
            }
            tasks.addTask {
                try await Task.sleep(for: .seconds(60))
                throw PebbleError.database("Timed out waiting for the interop row")
            }
            defer { tasks.cancelAll() }
            let result = try await tasks.next()
            return try XCTUnwrap(result)
        }
    }
}

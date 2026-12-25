import Foundation
import XCTest

@testable import PebbleSDK

@PebbleModel("notes")
final class SyncedNote {
    @Field("title", required: true, max: 120) var title: String
    var done: Bool = false
    @JSON var tags: [String]?
    @Field("labels", kind: .enumTextArray, choices: ["work", "home"]) var labels: [String] = []
    @File var cover: PebbleFile?
    @File var attachments: [PebbleFile]
    @Relation var related: [SyncedNote]
}

@MainActor
final class ModelSyncTests: XCTestCase {
    func testOfflineModelAndInvalidation() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let client = try await PebbleClient.open(
            .init(
                url: URL(string: "https://models.example.test")!,
                database: .init(models: [SyncedNote.self]), storage: .init(directory: root),
                sync: .init(enabledByDefault: false)), storage: TestStorage())
        try await client.setForeground(false)
        try await client.auth.restoreBytes(fixtureCredentials())
        let db = client.database
        let invalid = try SyncedNote.new(in: db, title: "", labels: ["invalid"])
        XCTAssertEqual(invalid.validationErrors.count, 2)
        let draft = try SyncedNote.new(
            in: db, title: "offline", tags: ["Pebble"], labels: ["work"], cover: .data(Data([1, 2]), name: "cover.dat"))
        let note = try await db.save(draft)
        XCTAssertEqual(note.tags, ["Pebble"])
        let file = try XCTUnwrap(note.cover)
        let url = try await file.url()
        XCTAssertTrue(url.isFileURL)
        let child = try SyncedNote.new(in: db, title: "child", related: [note])
        let receipt = try await db.transaction { $0.save(child) }
        let state = try await receipt.status()
        XCTAssertEqual(state, .blocked)
        let query = db.from(SyncedNote.self).filter { $0.title == "child" }
        let row = try await query.include(\.related).single()
        XCTAssertTrue(row.related.first === note)
        let edit = try note.edit()
        try await client.auth.restoreBytes(fixtureCredentials(id: "bob"))
        XCTAssertFalse(note.isValid)
        do {
            try await db.save(edit)
            XCTFail("旧草稿越过了账号边界")
        } catch {}
        do {
            _ = try await query.fetch()
            XCTFail("旧查询越过了账号边界")
        } catch {}
        await client.close()
    }

    func testRealServerModelConflicts() async throws {
        let endpoint = try testEndpointOrSkip()
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let raw = try XCTUnwrap(ProcessInfo.processInfo.environment["SYNC_E2E_CREDENTIALS"])
        func open(_ name: String) async throws -> PebbleClient {
            let client = try await PebbleClient.open(
                .init(
                    url: endpoint, environment: .development,
                    database: .init(models: [SyncedNote.self]), storage: .init(directory: root.appending(path: name)),
                    sync: .init(enabledByDefault: false)), storage: TestStorage())
            try await client.auth.restoreBytes(Data(raw.utf8))
            return client
        }
        let a = try await open("a")
        let b = try await open("b")
        defer {
            Task {
                await a.close()
                await b.close()
                try? FileManager.default.removeItem(at: root)
            }
        }
        let draft = try SyncedNote.new(in: a.database, title: "base", tags: ["model"], labels: ["work"])
        let receipt = try await a.database.transaction { $0.save(draft) }
        try await a.sync.setEnabled(true)
        try await a.sync.synchronize()
        try await receipt.waitForSync(timeout: .seconds(5))
        try await b.sync.setEnabled(true)
        try await waitFor { try await b.database.get(SyncedNote.self, id: draft.id) != nil }
        let local = try await a.database.from(SyncedNote.self).filter { $0.id == draft.id }.single()
        let other = try await b.database.from(SyncedNote.self).filter { $0.id == draft.id }.single()
        try await b.sync.setEnabled(false)
        try await b.database.update(other) { $0.done = true }
        try await a.database.update(local) { $0.title = "remote" }
        try await a.sync.synchronize()
        try await b.sync.setEnabled(true)
        try await b.sync.synchronize()
        try await waitFor { local.done && other.title == "remote" }
        try await b.sync.setEnabled(false)
        try await b.database.update(other) { $0.title = "device b" }
        try await a.database.update(local) { $0.title = "device a" }
        try await a.sync.synchronize()
        try await b.sync.setEnabled(true)
        try await b.sync.synchronize()
        let failures = try await b.sync.getUploadFailures()
        XCTAssertTrue(failures.contains { $0.code == "FIELD_CONFLICT" })
        try await waitFor { other.title == "device a" }
        let conflicts = try await b.sync.conflicts()
        let conflict = try XCTUnwrap(conflicts.first)
        XCTAssertEqual(conflict.changes.first?.values?["title"], .string("device b"))
        let retry = try await b.sync.resolve(conflict, using: .local)
        XCTAssertNotNil(retry)
        try await b.sync.synchronize()
        try await waitFor { local.title == "device b" }
        let after = try await b.sync.conflicts()
        XCTAssertTrue(after.isEmpty)
        let additions = try (1...2).map { try SyncedNote.new(in: a.database, title: "linked \($0)") }
        let targets = try await a.database.save(additions)
        try await a.sync.synchronize()
        try await waitFor { try await b.database.get(SyncedNote.self, id: targets[1].id) != nil }
        let targetFromB = try await b.database.from(SyncedNote.self).filter { $0.id == targets[1].id }.single()
        try await b.sync.setEnabled(false)
        try await b.database.update(other) { try $0.append(\.related, targetFromB) }
        try await a.database.update(local) { try $0.append(\.related, targets[0]) }
        try await a.sync.synchronize()
        try await b.sync.setEnabled(true)
        try await b.sync.synchronize()
        try await waitFor { Set(local.relatedIDs) == Set(targets.map(\.id)) }
        try await a.database.update(local) { try $0.remove(\.related, targets[0]) }
        try await a.sync.synchronize()
        try await waitFor { other.relatedIDs == [targets[1].id] }
        try await a.database.delete(local)
        try await a.database.delete(targets)
        try await a.sync.synchronize()
    }
}

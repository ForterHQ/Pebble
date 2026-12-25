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
    @Relation var parent: ToOne<SyncedNote>
    @ReadOnly @Field(kind: .number, integerOnly: true) var linkedCount: Int64?
    @Through(\NoteLink.owner, target: \NoteLink.target, count: \SyncedNote.linkedCount) var related: ToMany<SyncedNote>
}

@PebbleModel("note_links", indexes: [["owner", "target", "id"]])
final class NoteLink {
    @Field(required: true) @Relation var owner: ToOne<SyncedNote>
    @Field(required: true) @Relation var target: ToOne<SyncedNote>
}

@MainActor
final class ModelSyncTests: XCTestCase {
    func testOfflineModelAndInvalidation() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let client = try await PebbleClient.open(
            .init(
                url: URL(string: "https://models.example.test")!,
                database: .init(models: [SyncedNote.self, NoteLink.self]), storage: .init(directory: root),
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
        let child = try SyncedNote.new(in: db, title: "child", parent: note)
        let receipt = try await db.transaction { $0.save(child) }
        let state = try await receipt.status()
        XCTAssertEqual(state, .blocked)
        let query = db.from(SyncedNote.self).filter { $0.title == "child" }
        let row = try await query.include(\.parent).single()
        XCTAssertTrue(row.parent.loaded === note)
        let edge = try row.related.newLink(through: NoteLink.self, to: note.id)
        _ = try await db.save(edge)
        let count = try await row.related.localCount()
        XCTAssertEqual(count, 1)
        let summary = try await row.related.count()
        XCTAssertEqual(summary, .init(value: nil, source: .serverSnapshot))
        let page = try await row.related.page(size: 1)
        XCTAssertTrue(page.items.first === note)
        let relation = row.related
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
        do {
            _ = try await relation.count()
            XCTFail("旧关联越过了账号边界")
        } catch let error as PebbleError where error.code == .accountMismatch {}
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
                    database: .init(models: [SyncedNote.self, NoteLink.self]), storage: .init(directory: root.appending(path: name)),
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
        let subscription = DatabaseSubscription(stream: "note_links", parameters: ["owner": .string(local.id)])
        try await a.sync.setSubscriptions([subscription])
        let bEdge = try other.related.newLink(through: NoteLink.self, to: targetFromB.id)
        let aEdge = try local.related.newLink(through: NoteLink.self, to: targets[0].id)
        _ = try await b.database.save(bEdge)
        let link = try await a.database.save(aEdge)
        try await a.sync.synchronize()
        try await b.sync.setEnabled(true)
        try await b.sync.synchronize()
        try await waitFor {
            let page = try await local.related.ids(size: 10)
            return Set(page.items) == Set(targets.map(\.id))
        }
        try await waitFor { try await local.related.count().value == 2 }
        try await waitFor { try await other.related.count().value == 2 }
        var observedCounts: [RelationCount] = []
        let countObserver = Task {
            for try await count in other.related.watchCount() { observedCounts.append(count) }
        }
        defer { countObserver.cancel() }
        try await waitFor { observedCounts == [.init(value: 2, source: .serverSnapshot)] }
        try await waitFor { try await other.related.localCount() == 0 }
        try await b.sync.setSubscriptions([subscription])
        try await waitFor { try await other.related.localCount() == 2 }
        try await a.database.delete(link)
        try await a.sync.synchronize()
        try await waitFor { try await other.related.ids(size: 10).items == [targets[1].id] }
        try await waitFor { try await other.related.count().value == 1 }
        try await waitFor { observedCounts.last == .init(value: 1, source: .serverSnapshot) }
        try await b.sync.setSubscriptions([])
        try await waitFor { try await other.related.localCount() == 0 }
        let summary = try await other.related.count()
        XCTAssertEqual(summary, .init(value: 1, source: .serverSnapshot))
        if let edge = try await a.database.get(NoteLink.self, id: bEdge.id) {
            try await a.database.delete(edge)
        }
        try await a.database.delete(local)
        try await a.database.delete(targets)
        try await a.sync.synchronize()
    }
}

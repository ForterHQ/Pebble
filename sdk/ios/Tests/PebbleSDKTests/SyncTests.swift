import Foundation
import XCTest
@testable import PebbleSDK

@MainActor
final class SyncTests: XCTestCase {
    private var schema: Schema {
        get throws {
            try Schema(tables: [
                SyncTable(name: "notes", columns: [
                    SyncColumn(name: "title", type: .text), SyncColumn(name: "tags", type: .json),
                    .select("labels", type: .text, multiple: true),
                    .select("priority", type: .int),
                    .select("stage", type: .text),
                    .select("codes", type: .int, multiple: true),
                    .relation("project", to: "projects"),
                    .init(name: "projects", type: .json, logicalType: "relation_array"),
                ]),
                SyncTable(name: "projects", columns: [.init(name: "name", type: .text)]),
            ], indexes: [.index(on: "notes", columns: ["title"])], relations: [
                .init("projects", from: "notes", field: "projects", to: "projects", many: true),
            ])
        }
    }

    func testInvalidRelationRejectedAtOpen() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let schema = try Schema(tables: [
            .table("notes", columns: [.relation("owner", to: "missing")])
        ])
        do {
            let client = try await testClient(endpoint: URL(string: "https://example.test")!, directory: root, schema: schema)
            await client.close()
            XCTFail("应在初始化时拒绝引用未声明表的关联")
        } catch let error as PebbleError {
            XCTAssertEqual(error.code, .invalidArgument)
        }
    }

    func testTransactionsAndMatchingLocalNames() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let local = LocalSchema(tables: [.table("notes", columns: [.text("body")])])
        let client = try await testClient(endpoint: URL(string: "https://example.test")!, directory: root,
                                          local: .init(deviceSchema: local, accountSchema: local))
        try await client.localStore.device.transaction { tx in
            tx.from("notes").insert(["id": "a", "body": "shared"])
            tx.from("notes").insert(["id": "b", "body": "second"])
        }
        let rows = try await client.localStore.device.query("SELECT body FROM notes WHERE id = ?", parameters: ["a"])
        XCTAssertEqual(rows.first?["body"], "shared")
        try await client.auth.restoreBytes(fixtureCredentials())
        let count = try await client.localStore.account.from("notes").count()
        XCTAssertEqual(count, 0)
        await client.close()
    }

    func testOfflineBatchWithRelationAndRollback() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let client = try await testClient(endpoint: URL(string: "https://example.test")!, directory: root, schema: schema)
        defer { Task { await client.close(); try? FileManager.default.removeItem(at: root) } }
        try await client.setForeground(false)
        try await client.auth.restoreBytes(fixtureCredentials())
        let projects = client.database.from("projects")
        let notes = client.database.from("notes")
        var watch = notes.select("id,title").watch().makeAsyncIterator()
        let empty = try await watch.next()
        XCTAssertEqual(empty, [])
        let write = try await client.database.writeTransaction([
            projects.insert(["id": .text("p"), "name": .text("项目")]).statement(),
            notes.upsert([
                ["id": .text("n"), "title": .text("初稿"), "labels": .array([.text("home")]),
                 "codes": .array([.integer(0), .integer(2)]), "priority": .integer(0), "stage": .text("draft"),
                 "tags": .object(["label": .text("草稿")]), "project": .text("p"), "projects": .array([.text("p")])],
                ["id": .text("n"), "title": .text("终稿")],
            ]).select("id,title,tags,project(*),projects(name)").statement(),
        ])
        XCTAssertNotNil(write.transactionID)
        let received = try await watch.next()
        XCTAssertEqual(received?.first?["title"], .text(value: "终稿"))
        let row = try XCTUnwrap(write.results[1].first)
        XCTAssertEqual(try row.json("project"), .object(["id": .text("p"), "name": .text("项目")]))
        XCTAssertEqual(try row.json("projects"), .array([.object(["name": .text("项目")])]))
        XCTAssertEqual(try row.json("tags"), .object(["label": .text("草稿")]))
        let count = try await notes.or([.and([.eq("title", .text("终稿")), .eq("priority", .integer(0))]),
                                        .and([.eq("title", .text("未命中")), .eq("priority", .integer(2))])]).count()
        XCTAssertEqual(count, 1)
        let array = try await notes.contains("codes", values: [.integer(2)]).single().execute()
        XCTAssertEqual(array.value.first?["priority"], .integer(value: 0))
        do {
            _ = try await client.database.writeTransaction([
                notes.update(["title": .text("失败")]).eq("id", value: .text("n")).statement(),
                projects.insert(["id": .text("p")]).statement(),
            ])
            XCTFail("重复记录必须导致整个事务回滚")
        } catch {}
        let persisted = try await notes.single().execute()
        XCTAssertEqual(persisted.value.first?["title"], .text(value: "终稿"))
        do {
            _ = try await notes.update(["title": .text("错误")]).eq("id", value: .text("missing")).single().execute()
            XCTFail("写入行数不符合 single()")
        } catch {}
        let update = try await notes.update(["title": .text("已发布")]).eq("id", value: .text("n")).select().single().execute()
        XCTAssertEqual(update.value.first?["title"], .text(value: "已发布"))
        let deleted = try await notes.delete().eq("id", value: .text("n")).select("id,title").single().execute()
        XCTAssertEqual(deleted.value.first?["title"], .text(value: "已发布"))
    }

    func testLocalAccountsAreIsolatedAndSchemaMigrates() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let endpoint = URL(string: "https://example.test")!
        defer { if FileManager.default.fileExists(atPath: root.path) { try? FileManager.default.removeItem(at: root) } }
        let drafts: LocalSchema = .init(tables: [.table("drafts", columns: [.text("body")])])
        let device: LocalSchema = .init(tables: [.table("settings", columns: [.bool("compact", default: false)])])
        let store = TestStorage()
        let client = try await testClient(endpoint: endpoint, directory: root, store: store,
                                          local: .init(deviceSchema: device, accountSchema: drafts))
        try await client.setForeground(false)
        try await client.auth.restoreBytes(fixtureCredentials())
        let alice = client.localStore.account.from("drafts")
        _ = try await alice.insert(["id": .text("draft"), "body": .text("Alice")]).execute()
        _ = try await client.localStore.device.from("settings").insert(["id": .text("settings")]).execute()
        try await client.auth.restoreBytes(fixtureCredentials(id: "bob"))
        do {
            _ = try await alice.execute()
            XCTFail("旧查询必须保持账号绑定")
        } catch {}
        let bob = try await client.localStore.account.from("drafts").execute()
        XCTAssertTrue(bob.value.isEmpty)
        let settings = try await client.localStore.device.from("settings").single().execute()
        XCTAssertEqual(settings.value.first?["compact"], .integer(value: 0))
        await client.close()

        let v2 = LocalSchema(version: 2, tables: [.table("drafts", columns: [.text("body"), .text("title")])],
                             migrations: [.init(to: 2, statements: ["ALTER TABLE drafts ADD COLUMN title TEXT"])])
        let reopened = try await testClient(endpoint: endpoint, directory: root, store: store,
                                            local: .init(deviceSchema: device, accountSchema: v2))
        try await reopened.setForeground(false)
        try await reopened.auth.restoreBytes(fixtureCredentials())
        let draft = try await reopened.localStore.account.from("drafts").single().execute()
        XCTAssertEqual(draft.value.first?["body"], .text(value: "Alice"))
        XCTAssertEqual(draft.value.first?["title"], .null)
        await reopened.close()
    }

    func testRealServerBidirectionalSync() async throws {
        let endpoint = try testEndpointOrSkip()
        let password = try XCTUnwrap(ProcessInfo.processInfo.environment["SYNC_E2E_PASSWORD"])
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let schema = try Schema(tables: [.init(name: "notes", columns: [
            .init(name: "title", type: .text), .init(name: "tags", type: .json, logicalType: "json"),
            .select("labels", type: .text, multiple: true),
        ])])
        let a = try await testClient(endpoint: endpoint, directory: root.appending(path: "a"), schema: schema)
        let b = try await testClient(endpoint: endpoint, directory: root.appending(path: "b"), schema: schema)
        defer { Task { await a.close(); await b.close(); try? FileManager.default.removeItem(at: root) } }
        let raw = try XCTUnwrap(ProcessInfo.processInfo.environment["SYNC_E2E_CREDENTIALS"])
        try await b.auth.restoreBytes(Data(raw.utf8))
        try await a.auth.signInWithPassword(email: "swift@example.test", password: password)
        let added = try await a.database.from("notes").insert([
            "title": .text("Apple offline write"), "tags": .array([.text("mobile")]), "labels": .array([.text("work")]),
        ]).select("id").single().execute()
        let id = try XCTUnwrap(added.value.first?["id"])
        guard case .text(let note) = id else { return XCTFail("记录 ID 不是文本") }
        try await a.sync.setEnabled(true)
        try await b.sync.setEnabled(true)
        let checkpoint = try await a.sync.synchronize()
        XCTAssertNotNil(checkpoint.acceptedWrite)
        let query = b.database.from("notes").eq("id", value: .text(note))
        try await waitFor { try await query.execute().value.first?["title"] == .text(value: "Apple offline write") }
        let selected = try await query.single().execute()
        let row = try XCTUnwrap(selected.value.first)
        XCTAssertEqual(try row.json("tags"), .array([.text("mobile")]))
        XCTAssertEqual(try row.json("labels"), .array([.text("work")]))
        try await a.sync.setEnabled(false)
        let invalid = try await a.database.from("notes").insert([
            "title": .text("Invalid enum"), "labels": .array([.text("missing")]),
        ]).execute()
        let rejectedID = try XCTUnwrap(invalid.transactionID)
        try await a.sync.setEnabled(true)
        let rejection = try await a.sync.synchronize()
        let errors = try await a.sync.getUploadFailures()
        XCTAssertTrue(errors.contains { $0.transactionID == rejectedID && $0.fields.first?.path == "mutations[0].values.labels" })
        XCTAssertFalse(rejection.confirmedTransactions.contains(rejectedID))
        let invalidCount = try await a.database.from("notes").eq("title", value: .text("Invalid enum")).count()
        XCTAssertEqual(invalidCount, 0)
        _ = try await b.database.from("notes").delete().eq("id", value: .text(note)).execute()
        try await b.sync.synchronize()
        let failures = try await b.sync.getUploadFailures()
        XCTAssertTrue(failures.isEmpty)
    }
}

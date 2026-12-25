import Foundation
import XCTest
@testable import PebbleSDK

@MainActor
final class AssetTests: XCTestCase {
    private func schema() throws -> Schema {
        try Schema(tables: [.table("notes", columns: [.text("title"), .file("cover"), .files("attachments")])])
    }

    func testPendingFileSurvivesRestartAndFailedTransaction() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let endpoint = URL(string: "https://example.test")!
        let store = TestStorage()
        let a = try await testClient(endpoint: endpoint, directory: root, store: store, schema: schema())
        try await a.auth.restoreBytes(fixtureCredentials())
        let notes = a.database.from("notes")
        let bytes = Data("offline".utf8)
        let original = root.appending(path: "demo.txt")
        try bytes.write(to: original)
        _ = try await notes.insert(["id": "a", "cover": .file(url: original)]).execute()
        try FileManager.default.removeItem(at: original)
        do {
            _ = try await a.database.writeTransaction([
                notes.update(["cover": .file(Data([0]))]).eq("id", value: "a").statement(),
                notes.insert(["id": "a"]).statement()
            ])
            XCTFail("重复主键必须回滚")
        } catch {}
        await a.close()
        let b = try await testClient(endpoint: endpoint, directory: root, store: store, schema: schema())
        try await b.auth.restoreBytes(fixtureCredentials())
        let rows = try await b.database.from("notes").select("cover").execute()
        let result = try await rows.value.first?.fileInfo("cover")
        let info = try XCTUnwrap(result)
        XCTAssertTrue(info.url.isFileURL)
        XCTAssertEqual(info.name, "demo.txt")
        XCTAssertEqual(try Data(contentsOf: info.url), bytes)
        let queue = try await b.assets.transfers()
        XCTAssertEqual(queue.count, 1)
        let draft = b.database.from("notes").eq("id", value: "a")
        _ = try await draft.update(["title": "Still offline"]).execute()
        _ = try await draft.update(["cover": .file(Data([3]))]).execute()
        let edits = try await b.assets.transfers()
        XCTAssertEqual(edits.count, 2)
        _ = try await draft.delete().execute()
        for edit in edits {
            XCTAssertFalse(FileManager.default.fileExists(atPath: edit.localURL.path))
        }
        let cancelled = try await b.assets.transfers()
        XCTAssertTrue(cancelled.isEmpty)
        XCTAssertFalse(FileManager.default.fileExists(atPath: info.url.path))
        await b.close()
    }

    func testRealServerRejectedAssetTransaction() async throws {
        let endpoint = try testEndpointOrSkip()
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let a = try await testClient(endpoint: endpoint, directory: root, schema: schema())
        defer { Task { await a.close(); try? FileManager.default.removeItem(at: root) } }
        let password = try XCTUnwrap(ProcessInfo.processInfo.environment["SYNC_E2E_PASSWORD"])
        try await a.auth.signInWithPassword(email: "swift@example.test", password: password)
        let notes = a.database.from("notes")
        // First object is staged, second exceeds the server field limit.
        let failed = try await notes.insert([
            "title": "Partial upload", "attachments": .files([Data([1]), Data(repeating: 0, count: 5_242_881)])
        ]).execute()
        let success = try await notes.insert(["title": "Unrelated edit"]).select("id").execute()
        try await a.sync.setEnabled(true)
        try await a.sync.synchronize()
        let errors = try await a.sync.getUploadFailures()
        XCTAssertEqual(errors.first?.transactionID, failed.transactionID)
        let transfers = try await a.assets.transfers()
        XCTAssertEqual(transfers.count, 2)
        XCTAssertEqual(transfers.map(\.bytesSent).sorted(), [0, 1])
        let count = try await notes.eq("title", value: "Partial upload").count()
        XCTAssertEqual(count, 0)
        let retry = try await a.assets.retry(transactionID: XCTUnwrap(failed.transactionID))
        try await a.sync.synchronize()
        let retried = try await a.assets.transfers()
        XCTAssertTrue(retried.allSatisfy { $0.transactionID == retry && $0.state == .failed })
        try await a.assets.discard(transactionID: retry)
        guard case .text(let id) = success.value.first?["id"] else { return XCTFail("缺少 ID") }
        let existing = try await notes.eq("id", value: .text(id)).count()
        XCTAssertEqual(existing, 1)
        _ = try await notes.delete().eq("id", value: .text(id)).execute()
        try await a.sync.synchronize()
    }

    func testMissingLocalFileCanBeRestoredAndRetried() async throws {
        let endpoint = try testEndpointOrSkip()
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let client = try await testClient(endpoint: endpoint, directory: root, schema: schema())
        defer { Task { await client.close(); try? FileManager.default.removeItem(at: root) } }
        let password = try XCTUnwrap(ProcessInfo.processInfo.environment["SYNC_E2E_PASSWORD"])
        try await client.auth.signInWithPassword(email: "swift@example.test", password: password)
        let notes = client.database.from("notes")
        let bytes = Data("restore".utf8)
        let write = try await notes.insert(["cover": .file(bytes)]).execute()
        let queue = try await client.assets.transfers()
        let item = try XCTUnwrap(queue.first)
        try FileManager.default.removeItem(at: item.localURL)
        let otherWrite = try await notes.insert(["title": "Available"]).select("id").execute()
        guard case .text(let otherID) = otherWrite.value.first?["id"] else { return XCTFail("缺少 ID") }

        try await client.sync.setEnabled(true)
        try await client.sync.synchronize()
        let errors = try await client.sync.getUploadFailures()
        XCTAssertTrue(errors.contains { $0.transactionID == write.transactionID && $0.code == "ASSET_LOCAL_IO" })
        let other = notes.eq("id", value: .text(otherID))
        let count = try await other.count()
        XCTAssertEqual(count, 1)
        try bytes.write(to: item.localURL)
        try await client.assets.retry(transactionID: item.transactionID)
        try await client.sync.synchronize()
        let restored = notes.eq("id", value: .text(item.recordID))
        let result = try await restored.single().execute()
        let url = try await result.value.first?.url("cover")
        let (download, _) = try await URLSession.shared.data(from: XCTUnwrap(url))
        XCTAssertEqual(download, bytes)
        let transfers = try await client.assets.transfers()
        XCTAssertTrue(transfers.isEmpty)
        _ = try await restored.delete().execute()
        _ = try await other.delete().execute()
        try await client.sync.synchronize()
    }

    func testRealServerAssetSync() async throws {
        let endpoint = try testEndpointOrSkip()
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        let a = try await testClient(endpoint: endpoint, directory: root.appending(path: "a"), schema: schema())
        let b = try await testClient(endpoint: endpoint, directory: root.appending(path: "b"), schema: schema())
        defer { Task { await a.close(); await b.close(); try? FileManager.default.removeItem(at: root) } }
        let password = try XCTUnwrap(ProcessInfo.processInfo.environment["SYNC_E2E_PASSWORD"])
        try await a.auth.signInWithPassword(email: "swift@example.test", password: password)
        try await b.auth.signInWithPassword(email: "swift@example.test", password: password)
        let data = Data(repeating: 65, count: 2_200_000)
        let notes = a.database.from("notes")
        let write = try await notes.insert([
            "title": "Asset sync", "cover": .file(data, name: "封面.txt"),
            "attachments": .files([Data("first".utf8), Data("second".utf8)])
        ]).select().single().execute()
        let local = try XCTUnwrap(write.value.first)
        guard case .text(let id) = local["id"] else { return XCTFail("缺少记录 ID") }
        let localURL = try await local.url("cover")
        XCTAssertTrue(localURL?.isFileURL == true)
        try await a.sync.setEnabled(true)
        try await a.sync.synchronize()
        let failures = try await a.sync.getUploadFailures()
        XCTAssertTrue(failures.isEmpty, "\(failures)")
        try await b.sync.setEnabled(true)
        try await b.sync.synchronize()
        let other = b.database.from("notes").eq("id", value: .text(id))
        let read = try await other.execute()
        let row = try XCTUnwrap(read.value.first)
        let cover = try await row.fileInfo("cover")
        let info = try XCTUnwrap(cover)
        XCTAssertEqual(info.name, "封面.txt")
        XCTAssertEqual(info.size, Int64(data.count))
        XCTAssertTrue(info.url.absoluteString.contains("ticket="))
        let (download, _) = try await URLSession.shared.data(from: info.url)
        XCTAssertEqual(download.count, data.count)
        XCTAssertTrue(download == data)
        let unsigned = endpoint.appending(path: "api/assets/v1/\(info.id)")
        let (_, denied) = try await URLSession.shared.data(from: unsigned)
        XCTAssertEqual((denied as? HTTPURLResponse)?.statusCode, 404)
        let urls = try await row.urls("attachments")
        XCTAssertEqual(urls.count, 2)
        let first = try XCTUnwrap(urls.first)
        let (publicData, _) = try await URLSession.shared.data(from: first)
        XCTAssertEqual(publicData, Data("first".utf8))
        _ = try await other.update(["attachments": .removeFiles([first]), "cover": .null]).execute()
        _ = try await other.update(["attachments": .appendFiles([Data("third".utf8)])]).execute()
        try await b.sync.synchronize()
        let updateFailures = try await b.sync.getUploadFailures()
        XCTAssertTrue(updateFailures.isEmpty, "\(updateFailures)")
        try await a.sync.synchronize()
        let mine = notes.eq("id", value: .text(id))
        let updated = try await mine.single().execute()
        let remaining = try await updated.value.first?.urls("attachments")
        XCTAssertEqual(remaining?.count, 2)
        XCTAssertEqual(remaining?.first, urls.last)
        for url in [first, info.url] {
            let (_, response) = try await URLSession.shared.data(from: url)
            XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 404)
        }
        // Two offline replacements must not silently overwrite each other.
        try await b.sync.setEnabled(false)
        let stale = try await other.update(["cover": .file(Data([2]))]).execute()
        _ = try await mine.update(["cover": .file(Data([1]))]).execute()
        try await a.sync.synchronize()
        try await b.sync.setEnabled(true)
        try await b.sync.synchronize()
        let conflicts = try await b.sync.getUploadFailures()
        XCTAssertTrue(conflicts.contains { $0.transactionID == stale.transactionID && $0.code == "ASSET_CONFLICT" })
        let transfers = try await b.assets.transfers()
        let rejected = try XCTUnwrap(transfers.first { $0.transactionID == stale.transactionID })
        XCTAssertEqual(rejected.state, .failed)
        XCTAssertEqual(try Data(contentsOf: rejected.localURL), Data([2]))
        try await b.assets.discard(transactionID: rejected.transactionID)
        XCTAssertFalse(FileManager.default.fileExists(atPath: rejected.localURL.path))
        _ = try await mine.delete().execute()
        try await a.sync.synchronize()
        try await b.sync.synchronize()
        let deleted = try await other.count()
        XCTAssertEqual(deleted, 0)
        for url in remaining ?? [] {
            let (_, response) = try await URLSession.shared.data(from: url)
            XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 404)
        }
    }
}

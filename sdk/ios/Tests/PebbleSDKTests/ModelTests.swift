import Foundation
@testable import PebbleSDK
import SwiftUI
import XCTest

@PebbleModel("projects")
final class TestProject {
    @Index var name: String
    @Backlink(\TestTodo.project) var tasks: ToMany<TestTodo>
    @Through(\TestMembership.project, target: \TestMembership.member) var members: ToMany<TestTodo>
}

@PebbleModel("memberships")
final class TestMembership {
    @Field(required: true, deleteRule: .cascade) @Relation var project: ToOne<TestProject>
    @Field(required: true, deleteRule: .cascade) @Relation var member: ToOne<TestTodo>
}

enum TestLevel: Int64, Codable, Sendable { case low, high }

@PebbleModel("todos", indexes: [["done", "title"]])
final class TestTodo {
    @Field(required: true, max: 90) var title: String
    var done: Bool = false
    var rank: Int64 = 0
    var due: Date?
    var image: Data?
    @Field(kind: .enumInt) var priority: TestLevel?
    @JSON var tags: [String] = []
    @Relation var project: ToOne<TestProject>
    @Transient var selected = false
}

@MainActor
final class ModelTests: XCTestCase {
    func testSchema() {
        XCTAssertEqual(TestTodo.tableName, "todos")
    }
}

extension ModelTests {
    func testLargeRelationDoesNotLoadTargetModelsForCountOrIDs() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let client = try await testClient(
            endpoint: URL(string: "https://models.example.test")!, directory: root,
            local: .init(deviceModels: [TestTodo.self, TestProject.self, TestMembership.self]))
        let db = client.localStore.device
        let group = try await db.save(TestProject.new(in: db, name: "成员"))
        let empty = try await db.save(TestProject.new(in: db, name: "空集合"))
        _ = try await db.writeTransaction([
            .sql("""
                WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<10000)
                INSERT INTO todos(id,title,done,rank,tags) SELECT printf('u%014d',n),'User',0,0,'[]' FROM seq
                """),
            .sql("INSERT INTO memberships(id,project,member) SELECT id,?,id FROM todos", parameters: [.text(value: group.id)]),
            .sql("INSERT INTO memberships(id,project,member) VALUES ('duplicate',?,'u00000000000001')",
                 parameters: [.text(value: group.id)])
        ])
        let listing = try await db.from(TestProject.self).withCount(\.members).fetch()
        XCTAssertEqual(listing.first { $0.id == group.id }?.members.cachedCount?.value, 10000)
        XCTAssertEqual(empty.members.cachedCount?.value, 0)
        var counts = group.members.watchCount().makeAsyncIterator()
        let initial = try await counts.next()
        XCTAssertEqual(initial?.value, 10000)
        let ids = try await group.members.ids(size: 50)
        XCTAssertEqual(ids.items.count, 50)
        XCTAssertTrue(ids.hasMore)
        XCTAssertFalse(db.cache.keys.contains { $0.table == TestTodo.tableName })
        let next = try await group.members.page(size: 50, after: ids.nextCursor)
        XCTAssertEqual(next.items.count, 50)
        XCTAssertTrue(Set(next.items.map(\.id)).isDisjoint(with: ids.items))
        do {
            _ = try await empty.members.ids(size: 50, after: ids.nextCursor)
            XCTFail("分页游标跨过了关联边界")
        } catch ModelError.invalidQuery {}
        do {
            _ = try await group.members.query().fetch()
            XCTFail("允许无上限加载关联")
        } catch ModelError.invalidQuery {}
        let linksQuery = try group.members.links(through: TestMembership.self)
        let linkPage = try await linksQuery.page(size: 50)
        XCTAssertEqual(linkPage.items.count, 50)
        XCTAssertTrue(linkPage.hasMore)
        do {
            _ = try await linksQuery.fetch()
            XCTFail("允许无上限加载中间记录")
        } catch ModelError.invalidQuery {}
        _ = try await db.executeSQL("DELETE FROM memberships WHERE member='u00000000000001'")
        let updated = try await counts.next()
        XCTAssertEqual(updated?.value, 9999)
        await client.close()
    }

    func testModelOperations() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let client = try await testClient(
            endpoint: URL(string: "https://models.example.test")!,
            directory: root,
            local: .init(deviceModels: [TestTodo.self, TestProject.self, TestMembership.self])
        )
        defer { Task { await client.close() } }
        let db = client.localStore.device
        let parent = try TestProject.new(in: db, name: "Pebble")
        let draft = try TestTodo.new(
            in: db, title: "alpha", due: Date(timeIntervalSince1970: 100), image: Data([0, 255, 1]), priority: .high,
            tags: ["tag"])
        try draft.link(\.project, to: parent)
        let receipt = try await db.transaction { tx in
            tx.save(draft)
            tx.save(parent)
        }
        XCTAssertEqual(receipt.changedCount, 2)
        let todo = try await db.from(TestTodo.self).include(\.project).single()
        XCTAssertEqual(todo.project.loaded?.name, "Pebble")
        let existing = try await db.get(TestTodo.self, id: todo.id)
        XCTAssertTrue(existing === todo)
        XCTAssertEqual(todo.image, Data([0, 255, 1]))
        try await db.update(todo) { $0.image = Data([1, 2]) }
        let binaries = try await db.from(TestTodo.self).filter { $0.image == Data([1, 2]) }.count()
        XCTAssertEqual(binaries, 1)
        XCTAssertEqual(todo.tags, ["tag"])
        XCTAssertEqual(todo.due?.timeIntervalSince1970, 100)
        let reverse = try await todo.project.require().tasks.localCount()
        XCTAssertEqual(reverse, 1)
        let staged = try todo.edit()
        staged.title = "unsaved"
        XCTAssertEqual(todo.title, "alpha")
        staged.reset()
        XCTAssertFalse(staged.hasChanges)
        staged.title = "edited"
        try await db.update(todo) { $0.done = true }
        try await db.save(staged)
        XCTAssertTrue(todo.done)
        XCTAssertEqual(todo.title, "edited")
        let stale = try todo.edit()
        stale.title = "stale"
        try await db.update(todo) { $0.title = "current" }
        do {
            try await db.save(stale)
            XCTFail("应拒绝过期字段")
        } catch ModelError.conflict {}
        let matches = try await db.from(TestTodo.self).filter {
            ($0.priority == .high && $0.done == true) || $0.title.contains("%")
        }.filter { $0.project.any { $0.name == "Pebble" } }.fetchSnapshots()
        XCTAssertEqual(matches.first?.title, "current")
        let batch = try (1...6).map { try TestTodo.new(in: db, title: "Item \($0)", rank: 2) }
        let list = try await db.save(batch)
        XCTAssertEqual(list.count, 6)
        let q = db.from(TestTodo.self).filter { $0.rank >= 2 }.order(\.rank, .descending)
        let page = try await q.page(size: 3)
        let next = try await q.after(page.nextCursor).page(size: 3)
        XCTAssertEqual(Set((page.items + next.items).map(\.id)).count, 6)
        let count = try await q.update { $0.done = true }
        XCTAssertEqual(count.changedCount, 6)
        let sum = try await q.sum(\.rank)
        XCTAssertEqual(sum, 12)
        do {
            try await db.transaction { tx in
                tx.delete(todo)
                tx.update(q, requireChangedCount: 10) { $0.increment(\.rank, by: 1) }
            }
            XCTFail("应回滚")
        } catch ModelError.conflict {}
        let remaining = try await db.from(TestTodo.self).count()
        XCTAssertEqual(remaining, 7)
        let project = try await todo.project.require()
        try await db.delete(project)
        let unlinked = try await db.get(TestTodo.self, id: todo.id)
        XCTAssertNil(unlinked?.project.id)
        try await db.delete(list)
        try await db.delete(todo)
        XCTAssertTrue(todo.isDeleted)
        let any = try await db.from(TestTodo.self).exists()
        XCTAssertFalse(any)
        await client.close()
    }
}

private struct ModelFormFixture: View {
    @Environment(\.pebble) var client
    @Bindable var draft: TestTodo.Draft
    @PebbleQuery(
        TestTodo.self, store: .device, filter: { $0.done == false },
        order: [.ascending(\.title)], include: [.relation(\.project)]) var tasks: [TestTodo]
    @PebbleQuery var projects: [TestProject]

    var body: some View {
        TextField("任务", text: $draft.title)
        List(tasks) { Text($0.title) }
    }
}

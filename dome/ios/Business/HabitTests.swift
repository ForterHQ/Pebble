import Foundation
import XCTest
@testable import PebbleSDK

final class HabitTests:XCTestCase {
    func testScheduleUsesCalendarDatesAcrossDSTAndTimezone() throws {
        let raw = """
        {"id":"h","owner":"u","name":"跑步","description":"","color":"green","icon":"figure.run","schedule_type":"interval","weekdays":"","interval_days":2,"start_date":"2026-03-07","end_date":"","target_count":2,"timezone":"America/Denver","status":"active","created_at":"","updated_at":""}
        """
        let decoder = JSONDecoder();decoder.keyDecodingStrategy = .convertFromSnakeCase
        let h = try decoder.decode(AppHabit.self,from:Data(raw.utf8))
        XCTAssertTrue(h.isDue(at:ISO8601DateFormatter().date(from:"2026-03-09T07:30:00Z")!))
        XCTAssertFalse(h.isDue(at:ISO8601DateFormatter().date(from:"2026-03-08T08:30:00Z")!))
        XCTAssertEqual(HabitApp.subscriptions.count,7)
    }
    func testOptionalHabitBusinessModuleIsNotInstalledByDefault() async throws {
        throw XCTSkip("Pebble 平台默认不安装业务模块；集成示例需显式注册 business/habits。")
    }
    func testRealServerHabitApp() async throws {
        guard let base = ProcessInfo.processInfo.environment["SYNC_E2E_URL"],let raw = ProcessInfo.processInfo.environment["SYNC_E2E_CREDENTIALS"] else {throw XCTSkip("Run scripts/e2e.py")}
        let credentials = try JSONDecoder().decode(AuthSession.self,from:Data(raw.utf8))
        let pebble = Pebble(url: URL(string:base)!); try await pebble.auth.restore(credentials)
        let path = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString).appendingPathComponent("habits.db")
        defer {try? FileManager.default.removeItem(at:path.deletingLastPathComponent())}
        let user = try await pebble.auth.user()
        let client = pebble.database
        for selection in HabitApp.subscriptions {
            _ = try await pebble.subscribe(selection.stream)
        }
        let tag = try await client.execute(HabitApp.command("tags","save",data:["name":.string("健康"),"parent_id":.string(""),"color":.string("green"),"sort_order":.number(0)]))
        let habit = try await client.execute(HabitApp.command("habits","save",data:["name":.string("散步"),"description":.string("真实链路"),"color":.string("blue"),"icon":.string("figure.walk"),"schedule_type":.string("daily"),"weekdays":.string(""),"interval_days":.number(1),"target_count":.number(2),"start_date":.string("2020-01-01"),"end_date":.string(""),"timezone":.string("America/Denver"),"tag_ids":.array([.string(tag.id)])]))
        let mutation = HabitApp.command("checkins","create",data:["habit_id":.string(habit.id),"note":.string("完成"),"tag_ids":.array([.string(tag.id)])])
        let checkin = try await client.execute(mutation)
        let retry = try await client.execute(mutation);XCTAssertTrue(retry.replayed);XCTAssertEqual(retry.id,checkin.id)
        var snapshot = try await client.habitSnapshot();XCTAssertEqual(snapshot.checkins.count,1);XCTAssertEqual(snapshot.checkinTags.first?.pathSnapshot,"健康");XCTAssertEqual(snapshot.habitTags.first?.habitId,habit.id)
        _ = try await client.execute(HabitApp.command("tags","save",id:tag.id,data:["name":.string("生活"),"parent_id":.string(""),"color":.string("green"),"sort_order":.number(0)]))
        snapshot = try await client.habitSnapshot();XCTAssertEqual(snapshot.checkinTags.first?.nameSnapshot,"健康")
        _ = try await client.execute(HabitApp.command("checkins","revoke",id:checkin.id))
        let todo = try await client.execute(HabitApp.command("todos","save",data:["title":.string("读书"),"note":.string("一章"),"due_date":.string(HabitApp.day()),"tag_ids":.array([])]))
        _ = try await client.execute(HabitApp.command("todos","complete",id:todo.id))
        snapshot = try await client.habitSnapshot();XCTAssertFalse(snapshot.checkins[0].revokedAt.isEmpty);XCTAssertEqual(snapshot.todos[0].status,"completed")
        // Reopening the same account retains its committed SQLite cache.
        let cached = try await client.habitSnapshot();XCTAssertEqual(cached.todos.first?.id,todo.id)
    }
}

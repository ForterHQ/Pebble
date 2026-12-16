import Foundation

public enum HabitApp {
    public static let fields: [(String,[String],[String])] = [
        ("tags",["owner","name","parent_id","color","archived_at","created_at","updated_at"],["sort_order"]),
        ("habits",["owner","name","description","color","icon","schedule_type","weekdays","start_date","end_date","timezone","status","created_at","updated_at"],["interval_days","target_count"]),
        ("habit_tags",["owner","habit_id","tag_id"],[]),
        ("checkins",["owner","habit_id","occurred_at","business_date","note","created_at","revoked_at","request_id"],[]),
        ("checkin_tags",["owner","checkin_id","tag_id","name_snapshot","path_snapshot"],[]),
        ("todos",["owner","title","note","due_date","status","completed_at","archived_at","created_at","updated_at"],[]),
        ("todo_tags",["owner","todo_id","tag_id"],[])
    ]
    public static var subscriptions: [DatabaseSubscription] { fields.map { DatabaseSubscription(stream:$0.0) } }
    /// A command is a single online HTTP operation. Keep this value for an
    /// explicit retry if its result is uncertain; never put it in an offline queue.
    public static func command(_ collection: String, _ action: String, id: String? = nil, data: [String:JSONValue] = [:]) -> DatabaseMutation {
        var payload = data; payload["action"] = .string(action)
        return DatabaseMutation(collection:collection,operation:"command",id:id,data:payload)
    }
    public static func day(_ date: Date = Date(), timezone: String = TimeZone.current.identifier) -> String {
        let f = DateFormatter();f.locale = Locale(identifier:"en_US_POSIX");f.calendar = Calendar(identifier:.gregorian);f.timeZone = TimeZone(identifier:timezone) ?? .current;f.dateFormat = "yyyy-MM-dd";return f.string(from:date)
    }
    public static func date(_ day: String) -> Date? {
        let f = DateFormatter();f.locale = Locale(identifier:"en_US_POSIX");f.calendar = Calendar(identifier:.gregorian);f.timeZone = TimeZone(secondsFromGMT:0);f.dateFormat = "yyyy-MM-dd";f.isLenient = false;return f.date(from:day)
    }
}
public extension JSONValue {
    var text: String { if case .string(let v) = self { return v }; return "" }
    var integer: Int {
        switch self {
        case .integer(let value): return Int(exactly: value) ?? 0
        case .number(let value): return Int(exactly: value.rounded(.towardZero)) ?? 0
        default: return 0
        }
    }
}
public struct AppTag: Codable, Identifiable, Sendable {
    public let id, owner, name, parentId, color, archivedAt, createdAt, updatedAt: String
    public let sortOrder: Int
    public func path(in tags:[AppTag]) -> String {
        var names = [name], next = parentId, seen:Set<String> = [id]
        while let parent = tags.first(where:{$0.id == next}), !seen.contains(parent.id) {seen.insert(parent.id);names.insert(parent.name,at:0);next = parent.parentId}
        return names.joined(separator:" / ")
    }
}
public struct AppHabit: Codable, Identifiable, Sendable {
    public let id, owner, name, description, color, icon, scheduleType, weekdays, startDate, endDate, timezone, status, createdAt, updatedAt: String
    public let intervalDays, targetCount: Int
    public func isDue(at now:Date = Date()) -> Bool {
        let day = HabitApp.day(now,timezone:timezone)
        guard status == "active", day >= startDate, endDate.isEmpty || day <= endDate else {return false}
        switch scheduleType {
        case "daily":return true
        case "weekly":
            var cal = Calendar(identifier:.gregorian);cal.timeZone = TimeZone(identifier:timezone) ?? .current
            let w = cal.component(.weekday,from:now); return weekdays.split(separator:",").compactMap {Int($0)}.contains(w == 1 ? 7 : w-1)
        case "interval":
            guard let a = HabitApp.date(startDate), let b = HabitApp.date(day), intervalDays > 0 else {return false}
            return Int(b.timeIntervalSince(a)/86400) % intervalDays == 0
        default:return false
        }
    }
    public var planDescription:String { switch scheduleType {case "weekly":return "每周 \(weekdays)";case "interval":return "每隔 \(intervalDays) 天";default:return "每日"} }
}
public struct AppTodo: Codable, Identifiable, Sendable {
    public let id, owner, title, note, dueDate, status, completedAt, archivedAt, createdAt, updatedAt:String
}
public struct AppCheckin: Codable, Identifiable, Sendable {
    public let id, owner, habitId, occurredAt, businessDate, note, createdAt, revokedAt, requestId: String
}
public struct AppTagLink: Codable, Identifiable, Sendable {
    public let id, owner, tagId:String
    public let habitId, todoId:String?
}
public struct AppTagSnapshot: Codable, Identifiable, Sendable {
    public let id, owner, checkinId, tagId, nameSnapshot, pathSnapshot:String
}
public extension DatabaseClient {
    func records<T:Decodable & Sendable>(_ type:T.Type,in collection:String) async throws -> [T] {
        let data = try JSONEncoder().encode(try await rows(in:collection));let decoder = JSONDecoder();decoder.keyDecodingStrategy = .convertFromSnakeCase
        return try decoder.decode([T].self,from:data)
    }
}
public struct HabitSnapshot: Sendable {
    public let tags:[AppTag], habits:[AppHabit], todos:[AppTodo], checkins:[AppCheckin], habitTags:[AppTagLink], todoTags:[AppTagLink], checkinTags:[AppTagSnapshot]
}
public extension DatabaseClient {
    func habitSnapshot() async throws -> HabitSnapshot {
        HabitSnapshot(tags:try await records(AppTag.self,in:"tags"),habits:try await records(AppHabit.self,in:"habits"),todos:try await records(AppTodo.self,in:"todos"),checkins:try await records(AppCheckin.self,in:"checkins"),habitTags:try await records(AppTagLink.self,in:"habit_tags"),todoTags:try await records(AppTagLink.self,in:"todo_tags"),checkinTags:try await records(AppTagSnapshot.self,in:"checkin_tags"))
    }
}

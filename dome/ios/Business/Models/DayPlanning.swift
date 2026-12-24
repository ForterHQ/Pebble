import Foundation
import PebbleRustDatabase

enum TaskState: String, CaseIterable, Identifiable {
    case open, in_progress, completed, closed
    var id: String { rawValue }
    var title: String {
        switch self {
        case .open: "待办"
        case .in_progress: "进行中"
        case .completed: "已完成"
        case .closed: "已关闭"
        }
    }
    var finished: Bool { self == .completed || self == .closed }
}

enum ScheduleKind: String, CaseIterable, Identifiable {
    case none, all_day, scheduled, range
    var id: String { rawValue }
    var title: String {
        switch self {
        case .none: "无日期"
        case .all_day: "全天"
        case .scheduled: "指定时间"
        case .range: "时间段"
        }
    }
}

struct TaskSchedule: Equatable, Sendable {
    var kind: ScheduleKind = .none
    var start: Date = .now
    var end: Date = .now.addingTimeInterval(3600)
    var zone: String = TimeZone.current.identifier
    var reminder: String = ""

    init() {}

    init(todo: PebbleRustDatabase.Todo) {
        kind = ScheduleKind(rawValue: todo.scheduleKind) ?? .none
        zone = TimeZone(identifier: todo.timeZone)?.identifier ?? TimeZone.current.identifier
        start = (kind == .all_day ? CivilDay.parse(todo.startsAt, zone: timezone) : Self.instant(todo.startsAt)) ?? .now
        end = Self.instant(todo.endsAt) ?? start.addingTimeInterval(3600)
        reminder = todo.reminder
    }

    var timezone: TimeZone { TimeZone(identifier: zone) ?? .current }
    var valid: Bool { kind != .range || end > start }
    var demoSchedule: DemoSchedule {
        let startsAt = switch kind {
        case .none: ""
        case .all_day: CivilDay.format(start, zone: timezone)
        default: Self.timestamp(start)
        }
        return DemoSchedule(kind: kind.rawValue, startsAt: startsAt, endsAt: kind == .range ? Self.timestamp(end) : "",
                            timeZone: zone, reminder: kind == .none ? "" : reminder)
    }

    var caption: String {
        guard kind != .none else { return "" }
        let formatter = DateFormatter()
        formatter.timeZone = timezone
        formatter.dateStyle = .medium
        formatter.timeStyle = kind == .all_day ? .none : .short
        let date = formatter.string(from: start)
        return kind == .range ? "\(date) – \(formatter.string(from: end))" : date
    }

    static func timestamp(_ date: Date = .now) -> String { ISO8601DateFormatter().string(from: date) }
    static func instant(_ value: String) -> Date? {
        let parser = ISO8601DateFormatter()
        if let date = parser.date(from: value) { return date }
        parser.formatOptions.insert(.withFractionalSeconds)
        return parser.date(from: value)
    }
}

enum CivilDay {
    static func calendar(_ zone: TimeZone = .current) -> Calendar {
        var result = Calendar(identifier: .gregorian)
        result.timeZone = zone
        return result
    }

    private static func formatter(_ zone: TimeZone) -> DateFormatter {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.calendar = calendar(zone)
        formatter.timeZone = zone
        formatter.dateFormat = "yyyy-MM-dd"
        return formatter
    }

    static func parse(_ value: String, zone: TimeZone = .current) -> Date? {
        guard value.count == 10 else { return nil }
        let formatter = formatter(zone)
        guard let date = formatter.date(from: value), formatter.string(from: date) == value else { return nil }
        return date
    }

    static func format(_ date: Date, zone: TimeZone = .current) -> String { formatter(zone).string(from: date) }
}

enum DayRepeat: String, CaseIterable, Identifiable {
    case none, weekly, monthly, yearly
    var id: String { rawValue }
    var title: String {
        switch self {
        case .none: "不重复"
        case .weekly: "每周"
        case .monthly: "每月"
        case .yearly: "每年"
        }
    }

    func next(from origin: Date, onOrAfter reference: Date, lunar: Bool, calendar: Calendar = CivilDay.calendar()) -> Date? {
        let start = CivilDay.format(origin, zone: calendar.timeZone)
        let today = CivilDay.format(reference, zone: calendar.timeZone)
        return demoNextOccurrence(start: start, reference: today, repeat: rawValue,
                                  lunar: lunar)
            .flatMap { CivilDay.parse($0, zone: calendar.timeZone) }
    }
}

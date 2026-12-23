import Foundation
import GRDB
import PebbleSDK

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

    init(row: Row) {
        kind = ScheduleKind(rawValue: row["schedule_kind"] as String? ?? "") ?? .none
        zone = row["time_zone"] as String? ?? TimeZone.current.identifier
        if TimeZone(identifier: zone) == nil { zone = TimeZone.current.identifier }
        let raw: String = row["starts_at"] ?? ""
        start = (kind == .all_day ? CivilDay.parse(raw, zone: timezone) : Self.instant(raw)) ?? .now
        end = Self.instant(row["ends_at"] ?? "") ?? start.addingTimeInterval(3600)
        reminder = row["reminder"] ?? ""
    }

    var timezone: TimeZone { TimeZone(identifier: zone) ?? .current }
    var valid: Bool { kind != .range || end > start }
    var fields: [String: JSONValue] {
        [
            "schedule_kind": .string(kind.rawValue),
            "starts_at": .string(kind == .none ? "" : kind == .all_day ? CivilDay.format(start, zone: timezone) : Self.timestamp(start)),
            "ends_at": .string(kind == .range ? Self.timestamp(end) : ""),
            "time_zone": .string(zone),
            "reminder": .string(kind == .none ? "" : reminder),
        ]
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
        let start = calendar.startOfDay(for: origin)
        let today = calendar.startOfDay(for: reference)
        guard start < today, self != .none else { return start }
        if self == .weekly {
            let days = calendar.dateComponents([.day], from: start, to: today).day ?? 0
            return calendar.date(byAdding: .day, value: ((days + 6) / 7) * 7, to: start)
        }
        if self == .yearly && lunar {
            // Lunar dates are civil days in the Chinese calendar, independent of the device's zone.
            let utc = TimeZone(secondsFromGMT: 0)!
            let days = CivilDay.calendar(utc)
            var chinese = Calendar(identifier: .chinese)
            chinese.timeZone = TimeZone(identifier: "Asia/Shanghai")!
            guard let source = CivilDay.parse(CivilDay.format(start, zone: calendar.timeZone), zone: utc),
                  let first = CivilDay.parse(CivilDay.format(today, zone: calendar.timeZone), zone: utc) else { return nil }
            let match = chinese.dateComponents([.month, .day, .isLeapMonth], from: source.addingTimeInterval(43200))
            var cursor = first.addingTimeInterval(43200)
            // Leap months do not have an occurrence every year.
            for _ in 0..<36525 {
                let part = chinese.dateComponents([.month, .day, .isLeapMonth], from: cursor)
                if part.month == match.month && part.day == match.day && part.isLeapMonth == match.isLeapMonth {
                    return CivilDay.parse(CivilDay.format(cursor, zone: utc), zone: calendar.timeZone)
                }
                guard let next = days.date(byAdding: .day, value: 1, to: cursor) else { return nil }
                cursor = next
            }
            return nil
        }
        let original = calendar.dateComponents([.month, .day], from: start)
        let current = calendar.dateComponents([.year, .month], from: today)
        guard let day = original.day, let year = current.year else { return nil }
        if self == .monthly, let first = calendar.date(from: current) {
            for offset in 0...1 {
                guard let month = calendar.date(byAdding: .month, value: offset, to: first),
                      let range = calendar.range(of: .day, in: .month, for: month),
                      let candidate = calendar.date(byAdding: .day, value: min(day, range.count) - 1, to: month) else { continue }
                if candidate >= today { return candidate }
            }
        }
        if self == .yearly {
            for offset in 0...8 {
                if let candidate = calendar.date(from: DateComponents(year: year + offset, month: original.month, day: day)),
                   calendar.component(.day, from: candidate) == day, candidate >= today { return candidate }
            }
        }
        return nil
    }
}

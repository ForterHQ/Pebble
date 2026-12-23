import Foundation
import GRDB

struct Countdown: Identifiable, Equatable, Sendable, FetchableRecord, TableRecord {
    static let databaseTableName = "countdowns"
    let id, title, note, targetDate, category, color: String
    let calendarType, reminder, pinnedAt, archivedAt, groupID, ownerID, created: String
    let repeatRule: DayRepeat
    var isArchived: Bool { !archivedAt.isEmpty }

    init(row: Row) throws {
        id = try row.decode(forColumn: "id")
        title = (try row.decode(forColumn: "title") as String?) ?? ""
        note = (try row.decode(forColumn: "note") as String?) ?? ""
        targetDate = (try row.decode(forColumn: "target_date") as String?) ?? ""
        category = (try row.decode(forColumn: "category") as String?) ?? "生活"
        color = (try row.decode(forColumn: "color") as String?) ?? "blue"
        calendarType = row["calendar_type"] as String? ?? "gregorian"
        repeatRule = DayRepeat(rawValue: row["repeat_rule"] as String? ?? "") ?? .none
        reminder = row["reminder"] ?? ""
        pinnedAt = row["pinned_at"] ?? ""
        archivedAt = row["archived_at"] ?? ""
        groupID = row["group_id"] ?? ""
        ownerID = row["owner_id"] ?? ""
        created = row["created"] ?? ""
    }

    var date: Date? { CivilDay.parse(targetDate) }
    func occurrence(now: Date = .now) -> Date? {
        date.flatMap { repeatRule.next(from: $0, onOrAfter: now, lunar: calendarType == "lunar") }
    }
    func days(from now: Date) -> Int? {
        let calendar = CivilDay.calendar()
        return occurrence(now: now).flatMap { calendar.dateComponents([.day], from: calendar.startOfDay(for: now), to: $0).day }
    }

    func displayDate(_ date: Date) -> String {
        if calendarType != "lunar" { return CivilDay.format(date) }
        let calendar = Calendar(identifier: .chinese)
        let c = calendar.dateComponents([.month, .day], from: date)
        return "农历 \(c.isLeapMonth == true ? "闰" : "")\(c.month ?? 1)月\(c.day ?? 1)日 · \(CivilDay.format(date))"
    }
}

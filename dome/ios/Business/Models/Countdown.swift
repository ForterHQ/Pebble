import PebbleRustDatabase
import Foundation

struct Countdown: Identifiable, Equatable, Sendable {
    static let databaseTableName = "countdowns"
    let id, title, note, targetDate, category, color: String
    let calendarType, reminder, pinnedAt, archivedAt, groupID, ownerID, created: String
    let repeatRule: DayRepeat
    var isArchived: Bool { !archivedAt.isEmpty }

    init(_ value: PebbleRustDatabase.Countdown) {
        id = value.id
        title = value.title
        note = value.note
        targetDate = value.targetDate
        category = value.category
        color = value.color
        calendarType = value.calendarType
        repeatRule = DayRepeat(rawValue: value.repeatRule) ?? .none
        reminder = value.reminder
        pinnedAt = value.pinnedAt
        archivedAt = value.archivedAt
        groupID = value.groupId
        ownerID = value.ownerId
        created = value.created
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

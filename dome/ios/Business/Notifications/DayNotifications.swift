import Foundation
import UserNotifications
import UIKit
import SwiftUI

struct DayReminderRoute: Equatable, Sendable {
    let account, kind, id: String
}

extension Notification.Name {
    static let dayReminderOpened = Notification.Name("WithDayDemo.reminder.opened")
}

@MainActor
final class DayAppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
    static var pending: DayReminderRoute?

    func application(_ application: UIApplication, didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]? = nil) -> Bool {
        UNUserNotificationCenter.current().delegate = self
        return true
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse) async {
        let info = response.notification.request.content.userInfo
        guard let account = info["account"] as? String, let kind = info["kind"] as? String, let id = info["id"] as? String else { return }
        let route = DayReminderRoute(account: account, kind: kind, id: id)
        await MainActor.run {
            Self.pending = route
            NotificationCenter.default.post(name: .dayReminderOpened, object: nil)
        }
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification) async -> UNNotificationPresentationOptions {
        [.banner, .list, .sound]
    }
}

enum DayNotifications {
    private static let prefix = "withday-demo."
    private struct Entry {
        let kind, id, title, note: String
        let date: Date
    }

    @MainActor static func reconcile(store: TodoStore, enabled: Bool) async {
        let center = UNUserNotificationCenter.current()
        let now = Date.now
        let account = store.userID
        guard !account.isEmpty else { return }
        let expiredGroups = Set(store.groups.filter(\.dissolved).map(\.id))
        var entries: [Entry] = []

        if enabled {
            for task in store.todos where !task.isArchived && !task.state.finished && !expiredGroups.contains(task.groupID) {
                let schedule = task.schedule
                let rule = store.reminderOverride(kind: "task", id: task.id)?.rule ?? schedule.reminder
                let parts = rule.split(separator: ":")
                guard schedule.kind != .none, parts.count == 2, let minutes = Int(parts[1]), minutes >= 0 else { continue }
                let date: Date
                if parts[0] == "at", minutes <= 7_289_654_399 {
                    date = Date(timeIntervalSince1970: TimeInterval(minutes))
                } else if parts[0] == "morning", schedule.kind == .all_day, minutes < 11520 {
                    let calendar = CivilDay.calendar(schedule.timezone)
                    guard let day = calendar.date(byAdding: .day, value: -(minutes / 1440), to: schedule.start),
                          let morning = calendar.date(bySettingHour: minutes % 1440 / 60, minute: minutes % 60, second: 0, of: day) else { continue }
                    date = morning
                } else if parts[0] == "before", schedule.kind != .all_day, minutes <= 10080 {
                    date = schedule.start.addingTimeInterval(-TimeInterval(minutes * 60))
                } else {
                    continue
                }
                if date > now { entries.append(Entry(kind: "task", id: task.id, title: task.title, note: task.note.isEmpty ? "任务提醒" : task.note, date: date)) }
            }
            let calendar = CivilDay.calendar()
            for item in store.countdowns where !item.isArchived && !expiredGroups.contains(item.groupID) {
                let rule = store.reminderOverride(kind: "countdown", id: item.id)?.rule ?? item.reminder
                guard let days = Int(rule), [1, 2, 3, 7].contains(days),
                      var reference = calendar.date(byAdding: .day, value: days, to: now) else { continue }
                for _ in 0..<(item.repeatRule == .none ? 1 : 4) {
                    if Task.isCancelled { return }
                    guard let occurrence = item.occurrence(now: reference),
                          let day = calendar.date(byAdding: .day, value: -days, to: occurrence),
                          let date = calendar.date(bySettingHour: 9, minute: 0, second: 0, of: day),
                          let next = calendar.date(byAdding: .day, value: 1, to: occurrence) else { break }
                    if date > now { entries.append(Entry(kind: "countdown", id: item.id, title: item.title, note: item.note.isEmpty ? "还有 \(days) 天" : item.note, date: date)) }
                    reference = next
                }
            }
        }

        let pending = await center.pendingNotificationRequests()
        let status = await center.notificationSettings().authorizationStatus
        guard !Task.isCancelled else { return }
        let owned = pending.filter { $0.identifier.hasPrefix(prefix) }
        let allowed = enabled && [.authorized, .provisional, .ephemeral].contains(status)
        let desired = allowed ? entries.sorted { $0.date < $1.date }.prefix(56) : []
        let targets = Dictionary(uniqueKeysWithValues: desired.map { entry in
            ("\(prefix)\(account).\(entry.kind).\(entry.id).\(Int(entry.date.timeIntervalSince1970))", entry)
        })
        let known = Dictionary(uniqueKeysWithValues: owned.map { ($0.identifier, $0.content) })
        center.removePendingNotificationRequests(withIdentifiers: owned.map(\.identifier).filter { targets[$0] == nil })
        for (key, entry) in targets {
            guard !Task.isCancelled else { return }
            if let existing = known[key], existing.title == entry.title, existing.body == entry.note { continue }
            let content = UNMutableNotificationContent()
            content.title = entry.title
            content.body = entry.note
            content.sound = .default
            content.userInfo = ["kind": entry.kind, "id": entry.id, "account": account]
            let trigger = UNTimeIntervalNotificationTrigger(timeInterval: max(1, entry.date.timeIntervalSinceNow), repeats: false)
            do { try await center.add(UNNotificationRequest(identifier: key, content: content, trigger: trigger)) }
            catch { store.error = error.localizedDescription }
        }
    }

    static func clear() async {
        let center = UNUserNotificationCenter.current()
        let pending = await center.pendingNotificationRequests()
        center.removePendingNotificationRequests(withIdentifiers: pending.map(\.identifier).filter { $0.hasPrefix(prefix) })
        let delivered = await center.deliveredNotifications()
        center.removeDeliveredNotifications(withIdentifiers: delivered.map(\.request.identifier).filter { $0.hasPrefix(prefix) })
    }
}

struct DayNotificationSettings: View {
    @AppStorage("withday.demo.reminders") private var enabled = true
    @Environment(\.scenePhase) private var phase
    @Environment(\.openURL) private var open
    @State private var status: UNAuthorizationStatus = .notDetermined

    var body: some View {
        Form {
            Section {
                Toggle("任务与倒数日提醒", isOn: $enabled)
                LabeledContent("系统权限", value: status == .denied ? "未允许" : status == .notDetermined ? "未请求" : "已允许")
                if status == .notDetermined {
                    Button("允许通知") {
                        Task {
                            _ = try? await UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .badge, .sound])
                            await refresh()
                        }
                    }
                }
                if status == .denied, let url = URL(string: UIApplication.openNotificationSettingsURLString) {
                    Button("打开系统通知设置") { open(url) }
                }
            } header: {
                Text("本机提醒")
            } footer: {
                Text("提醒在本机发送。组成员可跟随默认提醒，或只为自己的账号设置提醒。")
            }
        }
        .navigationTitle("通知设置")
        .task(id: phase) { await refresh() }
    }

    private func refresh() async { status = await UNUserNotificationCenter.current().notificationSettings().authorizationStatus }
}

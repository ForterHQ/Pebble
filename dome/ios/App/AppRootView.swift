import SwiftUI

struct AppRootView: View {
    @Environment(SessionModel.self) private var model
    @Environment(\.scenePhase) private var scenePhase

    var body: some View {
        Group {
            if model.restoring {
                ProgressView("正在恢复登录")
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else if let user = model.user {
                SignedInView().id(ObjectIdentifier(user))
            } else {
                NavigationStack { AuthenticationView() }
                #if DEBUG
                    .id(model.endpoint)
                #endif
            }
        }
        .task { await model.restore() }
        .task(id: model.user.map(ObjectIdentifier.init)) {
            if !model.restoring, model.user == nil { await DayNotifications.clear() }
        }
        .onChange(of: scenePhase) { _, phase in
            model.setSceneActive(phase == .active)
        }
    }
}

private struct SignedInView: View {
    @Environment(SessionModel.self) private var model
    @State private var store = TodoStore()
    @State private var membership = DayMembership()
    @State private var tab = 0
    @State private var taskDetail: Todo?
    @State private var countdownDetail: Countdown?
    @Environment(\.scenePhase) private var phase
    @AppStorage("withday.demo.reminders") private var reminders = true
    @AppStorage("withday.demo.appearance") private var appearance = "system"

    private struct ReminderInput: Equatable {
        let tasks: [Todo]
        let events: [Countdown]
        let groups: [Workspace]
        let rules: [ReminderOverride]
        let enabled, active, ready: Bool
    }
    private var reminderInput: ReminderInput {
        ReminderInput(tasks: store.todos, events: store.countdowns, groups: store.groups, rules: store.reminderRules, enabled: reminders, active: phase == .active, ready: store.ready)
    }

    var body: some View {
        TabView(selection: $tab) {
            NavigationStack { HomeView(store: store) }
                .tabItem { Label("清单", systemImage: "checklist") }.tag(0)
            NavigationStack { CountdownView(store: store) }
                .tabItem { Label("倒数日", systemImage: "star.circle") }.tag(1)
            NavigationStack { ProfileView(store: store) }
                .tabItem { Label("我的", systemImage: "person.crop.circle") }.badge(store.incomingInvites.count).tag(2)
        }
        .tint(Color(red: 0.27, green: 0.39, blue: 0.34))
        .environment(membership)
        .task { await membership.observe() }
        .preferredColorScheme(appearance == "dark" ? .dark : appearance == "light" ? .light : nil)
        .task { await store.observe(session: model) }
        .task(id: reminderInput) {
            guard store.ready, phase == .active else { return }
            await DayNotifications.reconcile(store: store, enabled: reminders)
            openReminder()
        }
        .onReceive(NotificationCenter.default.publisher(for: .dayReminderOpened)) { _ in openReminder() }
        .sheet(item: $taskDetail) { item in
            TaskEditorSheet(todo: item, tags: store.tags, readOnly: true, reminderOverride: nil, canSetDefault: true) { _, _, _, _ in }
        }
        .sheet(item: $countdownDetail) { item in
            NavigationStack {
                List {
                    LabeledContent("日期", value: item.occurrence().map(item.displayDate) ?? item.targetDate)
                    LabeledContent("分类", value: item.category)
                    if !item.note.isEmpty { Text(item.note) }
                }.navigationTitle(item.title)
                    .toolbar { Button("完成") { countdownDetail = nil } }
            }
        }
    }

    private func openReminder() {
        guard let route = DayAppDelegate.pending, store.ready else { return }
        guard route.account == store.userID else { DayAppDelegate.pending = nil; return }
        if route.kind == "task", let todo = store.todos.first(where: { $0.id == route.id }) {
            store.groupID = todo.groupID
            tab = 0
            taskDetail = todo
            DayAppDelegate.pending = nil
        } else if route.kind == "countdown", let item = store.countdowns.first(where: { $0.id == route.id }) {
            store.groupID = item.groupID
            tab = 1
            countdownDetail = item
            DayAppDelegate.pending = nil
        }
    }
}

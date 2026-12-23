import SwiftUI
struct CountdownView: View {
    @Environment(DayMembership.self) private var membership
    @State private var paywall = false
    let store: TodoStore
    @State private var route: CountdownRoute?
    @State private var deleting: Countdown?
    @State private var filter: CountdownFilter = .all
    @State private var sort: CountdownSort = .nearest

    private func visible(_ now: Date) -> [(Countdown, Int?)] {
        store.groupCountdowns.compactMap { item -> (Countdown, Int?)? in
            guard item.isArchived == (filter == .archive) else { return nil }
            let days = item.days(from: now)
            switch filter {
            case .future: guard let days, days > 0 else { return nil }
            case .today: guard days == 0 else { return nil }
            case .past: guard let days, days < 0 else { return nil }
            default: break
            }
            return (item, days)
        }.sorted {
            if $0.0.pinnedAt != $1.0.pinnedAt { return $0.0.pinnedAt > $1.0.pinnedAt }
            if sort == .newest && $0.0.created != $1.0.created { return $0.0.created > $1.0.created }
            let lhs = abs($0.1 ?? Int.max), rhs = abs($1.1 ?? Int.max)
            if lhs == rhs { return $0.0.id < $1.0.id }
            return sort == .farthest ? lhs > rhs : lhs < rhs
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack { WorkspacePicker(store: store); Spacer() }.padding(.horizontal).padding(.top, 8)
            Picker("筛选", selection: $filter) {
                ForEach(CountdownFilter.allCases, id: \.self) { Text($0.rawValue).tag($0) }
            }.pickerStyle(.segmented).padding()
            TimelineView(.periodic(from: .now, by: 60)) { context in
                let rows = visible(context.date)
                if rows.isEmpty {
                    ContentUnavailableView("没有匹配的倒数日", systemImage: "star.circle", description: Text("记录生日、旅行或其他值得期待的日子。"))
                } else {
                    List {
                        ForEach(rows, id: \.0.id) { item, days in
                            Button { route = CountdownRoute(item: item) } label: { countdownRow(item, days, now: context.date) }
                                .buttonStyle(.plain)
                                .swipeActions { if store.writable { Button("删除", role: .destructive) { deleting = item } } }
                                .contextMenu {
                                    if store.writable && !item.isArchived {
                                        Button(item.pinnedAt.isEmpty ? "置顶" : "取消置顶", systemImage: "pin") {
                                            if !item.pinnedAt.isEmpty || membership.active {
                                                Task { await store.stamp("countdowns", item.id, "pinned_at", enabled: item.pinnedAt.isEmpty) }
                                            } else { paywall = true }
                                        }
                                    }
                                    if store.writable { Button(item.isArchived ? "恢复" : "归档", systemImage: "archivebox") {
                                        Task { await store.stamp("countdowns", item.id, "archived_at", enabled: !item.isArchived) }
                                    } }
                                }
                        }
                    }.listStyle(.insetGrouped)
                }
            }
        }
        .navigationTitle("倒数日")
        .toolbar {
            Menu("排序", systemImage: "arrow.up.arrow.down") {
                Picker("排序", selection: $sort) {
                    ForEach(CountdownSort.allCases, id: \.self) { Text($0.rawValue).tag($0) }
                }
            }
            Button { route = CountdownRoute(item: nil) } label: { Image(systemName: "plus") }.disabled(!store.writable)
        }
        .sheet(isPresented: $paywall) { MembershipPrompt() }
        .sheet(item: $route) { route in CountdownEditor(item: route.item, store: store) }
        .confirmationDialog("删除这个倒数日？", isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }), presenting: deleting) { item in
            Button("删除", role: .destructive) { Task { await store.deleteCountdown(item) } }
        }
        .alert("操作失败", isPresented: Binding(get: { store.error != nil }, set: { if !$0 { store.error = nil } })) {
            Button("好", role: .cancel) { store.error = nil }
        } message: { Text(store.error ?? "") }
    }
    private func countdownRow(_ item: Countdown, _ days: Int?, now: Date) -> some View {
        HStack(spacing: 16) {
            Image(systemName: item.pinnedAt.isEmpty ? "star.fill" : "pin.fill")
                .foregroundStyle(Palette.tag(item.color)).frame(width: 44, height: 44)
                .background(Palette.tag(item.color).opacity(0.12), in: RoundedRectangle(cornerRadius: 14))
            VStack(alignment: .leading, spacing: 5) {
                Text(item.title).font(.headline)
                let date = item.occurrence(now: now).map(item.displayDate) ?? item.targetDate
                Text([item.category, date, item.repeatRule != .none ? item.repeatRule.title : ""].filter { !$0.isEmpty }.joined(separator: " · "))
                    .font(.caption).foregroundStyle(.secondary)
                if let days, days >= 0, let created = TaskSchedule.instant(item.created.replacingOccurrences(of: " ", with: "T")) {
                    let elapsed = max(0, CivilDay.calendar().dateComponents([.day], from: CivilDay.calendar().startOfDay(for: created), to: CivilDay.calendar().startOfDay(for: now)).day ?? 0)
                    ProgressView(value: days == 0 ? 1 : Double(elapsed) / Double(elapsed + days)).tint(Palette.tag(item.color))
                }
            }
            Spacer(minLength: 4)
            if let days {
                VStack(alignment: .trailing) {
                    Text(days == 0 ? "今天" : "\(abs(days)) 天").font(.title3.bold())
                    Text(days < 0 ? "已过去" : days == 0 ? "就是这一天" : "还有").font(.caption).foregroundStyle(.secondary)
                }
            }
        }.padding(.vertical, 6).contentShape(Rectangle())
    }

}

private enum CountdownFilter: String, CaseIterable {
    case all = "全部", future = "未来", today = "今天", past = "过去", archive = "归档"
}
private enum CountdownSort: String, CaseIterable {
    case nearest = "最近", farthest = "最远", newest = "最新创建"
}
private struct CountdownRoute: Identifiable { let id = UUID(); let item: Countdown? }

private struct CountdownEditor: View {
    @Environment(\.dismiss) private var dismiss
    let item: Countdown?
    let store: TodoStore
    @State private var title: String
    @State private var note: String
    @State private var date: Date
    @State private var category: String
    @State private var color: String
    @State private var calendarType: String
    @State private var repeatRule: DayRepeat
    @State private var reminder: String
    @State private var saving = false
    @State private var error: String?
    private let categories = ["生活", "工作", "学习", "旅行", "纪念日", "生日", "其他"]

    init(item: Countdown?, store: TodoStore) {
        self.item = item; self.store = store
        _title = State(initialValue: item?.title ?? "")
        _note = State(initialValue: item?.note ?? "")
        _date = State(initialValue: item?.date ?? .now)
        _category = State(initialValue: item?.category ?? "生活")
        _color = State(initialValue: item?.color ?? "blue")
        _calendarType = State(initialValue: item?.calendarType ?? "gregorian")
        _repeatRule = State(initialValue: item?.repeatRule ?? .none)
        let maySetDefault = item.map { $0.ownerID.isEmpty || $0.ownerID == store.userID } ?? true
        _reminder = State(initialValue: maySetDefault ? item?.reminder ?? "" : item.flatMap { store.reminderOverride(kind: "countdown", id: $0.id)?.rule } ?? "")
    }

    var body: some View {
        NavigationStack {
            Form {
                Section("事件") {
                    TextField("名称", text: $title)
                    TextField("备注（可选）", text: $note, axis: .vertical)
                    Picker("历法", selection: $calendarType) { Text("公历").tag("gregorian"); Text("农历").tag("lunar") }
                    DatePicker("日期", selection: $date, displayedComponents: .date)
                        .environment(\.calendar, Calendar(identifier: calendarType == "lunar" ? .chinese : .gregorian))
                    Picker("重复", selection: $repeatRule) { ForEach(DayRepeat.allCases) { Text($0.title).tag($0) } }
                    Picker("提醒", selection: $reminder) {
                        Text(canSetDefault ? "不提醒" : "跟随事件默认").tag("")
                        if !canSetDefault { Text("本账号不提醒").tag("off") }
                        ForEach([1, 2, 3, 7], id: \.self) { Text("提前 \($0) 天").tag(String($0)) }
                    }
                }
                Section("分类与颜色") {
                    Picker("分类", selection: $category) { ForEach(categories, id: \.self) { Text($0) } }
                    TextField("颜色（例如 #8855CC）", text: $color).textInputAutocapitalization(.never)
                    Menu("预设颜色") {
                        ForEach(Palette.colors, id: \.self) { option in Button(Palette.colorName(option)) { color = option } }
                    }
                }
            }
            .disabled(readOnly)
            .navigationTitle(item == nil ? "新建倒数日" : "编辑倒数日")
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("取消") { dismiss() }.disabled(saving) }
                ToolbarItem(placement: .confirmationAction) {
                    if !readOnly { Button("保存") { Task { await save() } }.disabled(saving || title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || !validColor) }
                }
            }
            .alert("保存失败", isPresented: Binding(get: { error != nil }, set: { if !$0 { error = nil } })) { Button("好", role: .cancel) { error = nil } } message: { Text(error ?? "") }
        }.tint(Palette.accent)
    }

    private var readOnly: Bool { !store.writable || item?.isArchived == true }
    private var canSetDefault: Bool { item.map { $0.ownerID.isEmpty || $0.ownerID == store.userID } ?? true }
    private var validColor: Bool { Palette.colors.contains(color) || (color.count == 7 && color.hasPrefix("#") && UInt32(color.dropFirst(), radix: 16) != nil) }

    @MainActor private func save() async {
        guard !saving else { return }
        saving = true; defer { saving = false }
        do {
            try await store.saveCountdown(id: item?.id, title: title, note: note, targetDate: CivilDay.format(date), category: category, color: color, calendarType: calendarType, repeatRule: repeatRule, reminder: reminder, groupID: store.groupID, writeDefaultReminder: canSetDefault)
            if !canSetDefault, let item { try await store.setReminder(kind: "countdown", id: item.id, rule: reminder) }
            dismiss()
        } catch { self.error = error.localizedDescription }
    }
}

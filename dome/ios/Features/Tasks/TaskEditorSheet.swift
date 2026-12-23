import SwiftUI

struct TaskEditorSheet: View {
    @Environment(\.dismiss) private var dismiss
    let todo: Todo?
    let tags: [Tag]
    let readOnly: Bool
    let canSetDefault: Bool
    let onSave: (String, String, Set<String>, TaskSchedule) async throws -> Void
    @State private var title: String
    @State private var note: String
    @State private var schedule: TaskSchedule
    @State private var selected: Set<String>
    @State private var saving = false
    @State private var error: String?
    @FocusState private var titleFocused: Bool

    init(todo: Todo?, tags: [Tag], readOnly: Bool, reminderOverride: String?, canSetDefault: Bool, onSave: @escaping (String, String, Set<String>, TaskSchedule) async throws -> Void) {
        self.todo = todo; self.tags = tags; self.onSave = onSave
        self.readOnly = readOnly; self.canSetDefault = canSetDefault
        _title = State(initialValue: todo?.title ?? "")
        _note = State(initialValue: todo?.note ?? "")
        var initial = todo?.schedule ?? TaskSchedule()
        if !canSetDefault { initial.reminder = reminderOverride ?? "" }
        _schedule = State(initialValue: initial)
        _selected = State(initialValue: Set(todo?.tagIDs ?? []))
    }
    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField("想做什么？", text: $title).font(.headline).focused($titleFocused)
                    TextField("添加备注（可选）", text: $note, axis: .vertical).lineLimit(3...6)
                } header: { Text("任务内容") }
                ScheduleFields(schedule: $schedule, canSetDefault: canSetDefault)
                if !tags.isEmpty { Section {
                    if tags.isEmpty {
                        Text("还没有标签，可以先在清单中创建。") .font(.subheadline).foregroundStyle(.secondary)
                    } else {
                        ForEach(tags) { tag in
                            Button {
                                if !selected.insert(tag.id).inserted { selected.remove(tag.id) }
                            } label: {
                                HStack { TagPill(tag: tag); Spacer(); if selected.contains(tag.id) { Image(systemName: "checkmark.circle.fill").foregroundStyle(Palette.accent) } }
                                    .contentShape(Rectangle())
                            }.buttonStyle(.plain)
                        }
                    }
                } header: { Text("标签 · 可多选") } }
            }
            .disabled(readOnly)
            .navigationTitle(todo == nil ? "新建任务" : readOnly ? "任务详情" : "编辑任务")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button(readOnly ? "完成" : "取消") { dismiss() }.disabled(saving) }
                ToolbarItem(placement: .confirmationAction) {
                    if !readOnly { Button("保存") { Task { await save() } }
                        .disabled(title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || saving || !schedule.valid) }
                }
            }
            .alert("保存失败", isPresented: Binding(get: { error != nil }, set: { if !$0 { error = nil } })) {
                Button("好", role: .cancel) { error = nil }
            } message: { Text(error ?? "") }
        }
        .tint(Palette.accent)
        .presentationDetents([.medium, .large])
    }
    @MainActor private func save() async {
        guard !saving else { return }
        saving = true; defer { saving = false }
        do { try await onSave(title, note, selected, schedule) } catch { self.error = error.localizedDescription }
    }
}


private struct ScheduleFields: View {
    @Binding var schedule: TaskSchedule
    let canSetDefault: Bool
    private var zones: [String] { TimeZone.knownTimeZoneIdentifiers }
    private var options: [(String, String)] {
        let standard: [(String, String)] = schedule.kind == .all_day ? [("", "不提醒"), ("morning:540", "当天 09:00"), ("morning:1980", "提前 1 天 09:00"), ("morning:3420", "提前 2 天 09:00"), ("morning:4860", "提前 3 天 09:00"), ("morning:10620", "提前 7 天 09:00")]
            : [("", "不提醒"), ("before:0", "准时"), ("before:5", "提前 5 分钟"), ("before:15", "提前 15 分钟"), ("before:30", "提前 30 分钟"), ("before:60", "提前 1 小时"), ("before:1440", "提前 1 天")]
        return (canSetDefault ? standard : [("", "跟随任务默认"), ("off", "本账号不提醒")] + Array(standard.dropFirst())) + [("at", "自定义时间")]
    }
    private var custom: Bool { schedule.reminder.hasPrefix("at:") }
    private var choice: Binding<String> {
        Binding(get: { custom ? "at" : schedule.reminder }, set: { next in
            schedule.reminder = next == "at" ? "at:\(Int(Date.now.timeIntervalSince1970) + 3600)" : next
        })
    }
    private var customDate: Binding<Date> {
        Binding(get: { Date(timeIntervalSince1970: Double(schedule.reminder.dropFirst(3)) ?? Date.now.timeIntervalSince1970) },
                set: { schedule.reminder = "at:\(Int($0.timeIntervalSince1970))" })
    }

    var body: some View {
        Section("日期与提醒") {
            Picker("日期类型", selection: $schedule.kind) {
                ForEach(ScheduleKind.allCases) { Text($0.title).tag($0) }
            }.onChange(of: schedule.kind) { _, _ in schedule.reminder = "" }
            if schedule.kind != .none {
                DatePicker("开始", selection: $schedule.start, displayedComponents: schedule.kind == .all_day ? [.date] : [.date, .hourAndMinute])
                if schedule.kind == .range {
                    DatePicker("结束", selection: $schedule.end)
                    if !schedule.valid { Text("结束时间必须晚于开始时间").foregroundStyle(.red) }
                }
                Picker("时区", selection: $schedule.zone) {
                    if !zones.contains(schedule.zone) { Text(schedule.zone).tag(schedule.zone) }
                    ForEach(zones, id: \.self) { Text($0.replacingOccurrences(of: "_", with: " ")).tag($0) }
                }
                Picker("提醒", selection: choice) {
                    ForEach(options, id: \.0) { Text($0.1).tag($0.0) }
                }
                if custom { DatePicker("提醒时间", selection: customDate) }
            }
        }.environment(\.timeZone, schedule.timezone)
    }
}

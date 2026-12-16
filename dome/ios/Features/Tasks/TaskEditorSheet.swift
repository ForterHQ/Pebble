import SwiftUI

struct TaskEditorSheet: View {
    @Environment(\.dismiss) private var dismiss
    let todo: Todo?
    let tags: [Tag]
    let onSave: (String, String, Set<String>) async throws -> Void
    @State private var title: String
    @State private var note: String
    @State private var selected: Set<String>
    @State private var saving = false
    @State private var error: String?
    @FocusState private var titleFocused: Bool

    init(todo: Todo?, tags: [Tag], onSave: @escaping (String, String, Set<String>) async throws -> Void) {
        self.todo = todo; self.tags = tags; self.onSave = onSave
        _title = State(initialValue: todo?.title ?? "")
        _note = State(initialValue: todo?.note ?? "")
        _selected = State(initialValue: Set(todo?.tagIDs ?? []))
    }
    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField("想做什么？", text: $title).font(.headline).focused($titleFocused)
                    TextField("添加备注（可选）", text: $note, axis: .vertical).lineLimit(3...6)
                } header: { Text("任务内容") }
                Section {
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
                } header: { Text("标签 · 可多选") }
            }
            .navigationTitle(todo == nil ? "新建任务" : "编辑任务")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("取消") { dismiss() }.disabled(saving) }
                ToolbarItem(placement: .confirmationAction) {
                    Button("保存") { Task { await save() } }
                        .disabled(title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || saving)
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
        do { try await onSave(title, note, selected) } catch { self.error = error.localizedDescription }
    }
}


import SwiftUI

struct TagManagerSheet: View {
    @Environment(\.dismiss) private var dismiss
    let tags: [Tag]
    let onSave: (String?, String, String) async throws -> Void
    let onDelete: (String) async throws -> Void
    @State private var editing: TagRoute?
    @State private var deleting: Tag?
    @State private var busy = false
    @State private var error: String?

    var body: some View {
        NavigationStack {
            List {
                Section {
                    if tags.isEmpty {
                        VStack(alignment: .leading, spacing: 5) {
                            Text("还没有标签").font(.headline)
                            Text("为任务添加标签，让清单更容易整理。") .font(.subheadline).foregroundStyle(.secondary)
                        }.padding(.vertical, 10)
                    }
                    ForEach(tags) { tag in
                        HStack {
                            Circle().fill(Palette.tag(tag.color)).frame(width: 10, height: 10)
                            Text(tag.name).font(.body.weight(.medium))
                            Spacer()
                            Menu {
                                Button("编辑标签", systemImage: "pencil") { editing = TagRoute(tag: tag) }
                                Button("删除标签", systemImage: "trash", role: .destructive) { deleting = tag }
                            } label: { Image(systemName: "ellipsis.circle").font(.title3) }
                                .accessibilityLabel("\(tag.name)的操作").disabled(busy)
                        }.padding(.vertical, 4).buttonStyle(.borderless)
                    }
                } header: { Text("你的标签") } footer: { Text("标签可以同时关联多个任务。") }
                Section {
                    Button { editing = TagRoute(tag: nil) } label: {
                        Label("新建标签", systemImage: "plus.circle.fill")
                    }.disabled(busy)
                }
            }
            .navigationTitle("管理标签")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { ToolbarItem(placement: .confirmationAction) { Button("完成") { dismiss() }.disabled(busy) } }
            .sheet(item: $editing) { route in
                TagEditorSheet(tag: route.tag) { name, color in
                    try await onSave(route.tag?.id, name, color)
                    editing = nil
                }
            }
            .confirmationDialog("删除标签？", isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }), presenting: deleting) { tag in
                Button("删除标签", role: .destructive) { Task { await delete(tag) } }
                Button("取消", role: .cancel) { deleting = nil }
            } message: { tag in Text("“\(tag.name)”将从关联任务中移除，任务不会被删除。") }
            .alert("操作失败", isPresented: Binding(get: { error != nil }, set: { if !$0 { error = nil } })) {
                Button("好", role: .cancel) { error = nil }
            } message: { Text(error ?? "") }
        }
        .tint(Palette.accent)
        .presentationDetents([.medium, .large])
    }
    @MainActor private func delete(_ tag: Tag) async {
        guard !busy else { return }
        busy = true; defer { busy = false; deleting = nil }
        do { try await onDelete(tag.id) } catch { self.error = error.localizedDescription }
    }
}


private struct TagRoute: Identifiable { let id = UUID(); let tag: Tag? }

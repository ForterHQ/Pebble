import SwiftUI

struct TaskCard: View {
    let todo: Todo
    let tags: [Tag]
    let onToggle: () -> Void
    let onEdit: () -> Void
    let onDelete: () -> Void

    var body: some View {
        HStack(alignment: .top, spacing: 13) {
            Button { onToggle() } label: {
                Image(systemName: todo.isCompleted ? "checkmark.circle.fill" : "circle")
                    .font(.title2).foregroundStyle(todo.isCompleted ? Palette.accent : Color.secondary.opacity(0.5))
            }.buttonStyle(.plain).accessibilityLabel(todo.isCompleted ? "恢复任务" : "完成任务")
            Button { onEdit() } label: {
                VStack(alignment: .leading, spacing: 7) {
                    Text(todo.title).font(.body.weight(.semibold)).foregroundStyle(todo.isCompleted ? .secondary : .primary)
                        .strikethrough(todo.isCompleted).frame(maxWidth: .infinity, alignment: .leading)
                    if !todo.note.isEmpty { Text(todo.note).font(.subheadline).foregroundStyle(.secondary).lineLimit(2) }
                    let linked = tags.filter { todo.tagIDs.contains($0.id) }
                    if !linked.isEmpty {
                        ScrollView(.horizontal, showsIndicators: false) {
                            HStack(spacing: 5) { ForEach(linked) { TagPill(tag: $0) } }
                        }
                    }
                }.contentShape(Rectangle())
            }.buttonStyle(.plain)
            Menu {
                Button("编辑任务", systemImage: "pencil") { onEdit() }
                Button("删除任务", systemImage: "trash", role: .destructive) { onDelete() }
            } label: { Image(systemName: "ellipsis").foregroundStyle(.secondary).padding(4) }
                .accessibilityLabel("任务操作")
        }
        .padding(16).background(Palette.surface, in: RoundedRectangle(cornerRadius: 18))
    }

}

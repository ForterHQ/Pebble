import SwiftUI

struct TaskCard: View {
    let todo: Todo
    let tags: [Tag]
    let writable: Bool
    let canDelete: Bool
    let onToggle: () -> Void
    let onEdit: () -> Void
    let onDelete: () -> Void
    let onState: (TaskState) -> Void
    let onPin: () -> Void
    let onArchive: () -> Void

    var body: some View {
        HStack(alignment: .top, spacing: 13) {
            Button { onToggle() } label: {
                Image(systemName: todo.isCompleted ? "checkmark.circle.fill" : "circle")
                    .font(.title2).foregroundStyle(todo.isCompleted ? Palette.accent : Color.secondary.opacity(0.5))
            }.buttonStyle(.plain).disabled(todo.isArchived || !writable).accessibilityLabel(todo.isCompleted ? "恢复任务" : "完成任务")
            Button { onEdit() } label: {
                VStack(alignment: .leading, spacing: 7) {
                    Text(todo.title).font(.body.weight(.semibold)).foregroundStyle(todo.isCompleted ? .secondary : .primary)
                        .strikethrough(todo.isCompleted).frame(maxWidth: .infinity, alignment: .leading)
                    Text([todo.isPinned ? "置顶" : "", todo.state.title, todo.schedule.caption].filter { !$0.isEmpty }.joined(separator: " · "))
                        .font(.caption).foregroundStyle(.secondary)
                    if !todo.note.isEmpty { Text(todo.note).font(.subheadline).foregroundStyle(.secondary).lineLimit(2) }
                    let linked = tags.filter { todo.tagIDs.contains($0.id) }
                    if !linked.isEmpty {
                        ScrollView(.horizontal, showsIndicators: false) {
                            HStack(spacing: 5) { ForEach(linked) { TagPill(tag: $0) } }
                        }
                    }
                }.contentShape(Rectangle())
            }.buttonStyle(.plain)
            if writable { Menu {
                if !todo.isArchived {
                    Button("编辑任务", systemImage: "pencil") { onEdit() }
                    Menu("设置状态", systemImage: "checklist") {
                        ForEach(TaskState.allCases) { state in Button(state.title) { onState(state) } }
                    }
                    Button(todo.isPinned ? "取消置顶" : "置顶", systemImage: "pin", action: onPin)
                }
                Button(todo.isArchived ? "恢复任务" : "归档任务", systemImage: "archivebox", action: onArchive)
                if canDelete { Button("删除任务", systemImage: "trash", role: .destructive) { onDelete() } }
            } label: { Image(systemName: "ellipsis").foregroundStyle(.secondary).padding(4) }
                .accessibilityLabel("任务操作") }
        }
        .padding(16).background(Palette.surface, in: RoundedRectangle(cornerRadius: 18))
    }

}

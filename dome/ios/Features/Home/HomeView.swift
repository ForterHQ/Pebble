import SwiftUI

struct HomeView: View {
    let store: TodoStore
    @State private var search = ""
    @State private var selectedTagID: String?
    @State private var filter: TaskFilter = .active
    @State private var showTagManager = false
    @State private var editor: TaskRoute?
    @State private var deleteCandidate: Todo?

    private var currentTodos: [Todo] { store.groupTodos.filter { !$0.isArchived } }
    private var openCount: Int { currentTodos.filter { !$0.state.finished }.count }
    private var doneCount: Int { currentTodos.filter(\.isCompleted).count }
    private var visibleTodos: [Todo] {
        let query = search.trimmingCharacters(in: .whitespacesAndNewlines)
        return store.groupTodos.filter { todo in
            (filter == .archive ? todo.isArchived : !todo.isArchived)
                && (filter != .active || !todo.state.finished)
                && (filter != .done || todo.isCompleted)
                && (filter != .closed || todo.state == .closed)
                && (selectedTagID.map { todo.tagIDs.contains($0) } ?? true)
                && (query.isEmpty || todo.title.localizedCaseInsensitiveContains(query) || todo.note.localizedCaseInsensitiveContains(query))
        }.sorted {
            if $0.pinnedAt != $1.pinnedAt { return $0.pinnedAt > $1.pinnedAt }
            if $0.isCompleted != $1.isCompleted { return !$0.isCompleted }
            if $0.created != $1.created { return $0.created > $1.created }
            return $0.id < $1.id
        }
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 25) {
                header
                progressCard
                taskSection
            }
            .padding(.horizontal, 20)
            .padding(.top, 18)
            .padding(.bottom, 100)
            .frame(maxWidth: 700)
            .frame(maxWidth: .infinity)
        }
        .background(Palette.background.ignoresSafeArea())
        .navigationBarTitleDisplayMode(.inline)
        .toolbar(.hidden, for: .navigationBar)
        .safeAreaInset(edge: .bottom) {
            HStack {
                Spacer()
                Button { editor = TaskRoute(todo: nil) } label: {
                    Label("新建任务", systemImage: "plus")
                        .font(.subheadline.weight(.semibold))
                        .padding(.horizontal, 20).padding(.vertical, 14)
                        .background(Palette.accent, in: Capsule())
                        .foregroundStyle(.white)
                        .shadow(color: .black.opacity(0.16), radius: 12, y: 5)
                }
                .disabled(!store.writable)
            }
            .padding(.horizontal, 22).padding(.bottom, 10)
        }
        .refreshable { await store.refresh() }
        .sheet(isPresented: $showTagManager) {
            TagManagerSheet(tags: store.tags, onSave: store.saveTag, onDelete: store.deleteTag)
        }
        .sheet(item: $editor) { route in
            let canSetDefault = route.todo.map { $0.ownerID.isEmpty || $0.ownerID == store.userID } ?? true
            let override = route.todo.flatMap { store.reminderOverride(kind: "task", id: $0.id) }
            TaskEditorSheet(todo: route.todo, tags: store.groupID.isEmpty ? store.tags : [], readOnly: !store.writable || route.todo?.isArchived == true,
                            reminderOverride: override?.rule, canSetDefault: canSetDefault) { title, note, ids, schedule in
                try await store.saveTask(id: route.todo?.id, title: title, note: note, tagIDs: ids, schedule: schedule, groupID: store.groupID, writeDefaultReminder: canSetDefault)
                if !canSetDefault, let todo = route.todo {
                    try await store.setReminder(kind: "task", id: todo.id, rule: schedule.kind == .none ? "" : schedule.reminder)
                }
                editor = nil
            }
        }
        .alert("操作失败", isPresented: Binding(get: { store.error != nil }, set: { if !$0 { store.error = nil } })) {
            Button("好", role: .cancel) { store.error = nil }
        } message: { Text(store.error ?? "") }
        .confirmationDialog("删除任务？", isPresented: Binding(get: { deleteCandidate != nil }, set: { if !$0 { deleteCandidate = nil } }), presenting: deleteCandidate) { todo in
            Button("删除任务", role: .destructive) { Task { await store.delete(todo) } }
            Button("取消", role: .cancel) { deleteCandidate = nil }
        } message: { todo in Text("“\(todo.title)”将从清单中移除。") }
        .onChange(of: store.tags.map(\.id)) { _, ids in
            if let selectedTagID, !ids.contains(selectedTagID) { self.selectedTagID = nil }
        }
        .tint(Palette.accent)
    }

    private var header: some View {
        HStack(alignment: .top) {
            VStack(alignment: .leading, spacing: 7) {
                WorkspacePicker(store: store)
                Text(Date.now.formatted(.dateTime.month(.wide).day().weekday(.wide)))
                    .font(.subheadline.weight(.medium)).foregroundStyle(.secondary)
                Text("把生活过得有序")
                    .font(.system(.largeTitle, design: .rounded, weight: .bold))
                Text(openCount == 0 ? "留一点时间给自己。" : "一步一步，把想做的事完成。")
                    .font(.subheadline).foregroundStyle(.secondary)
            }
            Spacer(minLength: 10)
            Button { Task { await store.refresh() } } label: {
                Image(systemName: store.refreshing ? "arrow.triangle.2.circlepath" : "arrow.clockwise")
                    .font(.subheadline.weight(.semibold)).frame(width: 42, height: 42)
                    .background(Palette.surface, in: Circle())
            }
            .accessibilityLabel("同步任务")
            .disabled(!store.ready || !store.syncEnabled || store.refreshing)
        }
    }

    private var progressCard: some View {
        HStack(spacing: 18) {
            ZStack {
                Circle().stroke(.white.opacity(0.18), lineWidth: 7)
                Circle().trim(from: 0, to: store.groupTodos.isEmpty ? 0 : CGFloat(doneCount) / CGFloat(store.groupTodos.count))
                    .stroke(.white, style: StrokeStyle(lineWidth: 7, lineCap: .round)).rotationEffect(.degrees(-90))
                Image(systemName: "checkmark").font(.title3.weight(.bold)).foregroundStyle(.white)
            }
            .frame(width: 62, height: 62)
            VStack(alignment: .leading, spacing: 5) {
                Text("你的进度").font(.subheadline.weight(.medium)).foregroundStyle(.white.opacity(0.75))
                Text(store.groupTodos.isEmpty ? "从一件小事开始" : "已完成 \(doneCount) 件")
                    .font(.title3.weight(.bold)).foregroundStyle(.white)
                Text(store.groupTodos.isEmpty ? "记录下来，就有了方向" : "还有 \(openCount) 件待完成")
                    .font(.caption).foregroundStyle(.white.opacity(0.78))
            }
            Spacer()
            Image(systemName: "sparkle").foregroundStyle(.white.opacity(0.55))
        }
        .padding(20)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(LinearGradient(colors: [Palette.accent, Color(red: 0.20, green: 0.31, blue: 0.28)], startPoint: .topLeading, endPoint: .bottomTrailing), in: RoundedRectangle(cornerRadius: 24))
    }

    private var taskSection: some View {
        VStack(alignment: .leading, spacing: 15) {
            HStack {
                VStack(alignment: .leading, spacing: 3) {
                    Text("我的清单").font(.title2.weight(.bold))
                    Text(store.retrying ? "网络暂不可用，已保存的内容仍可查看" : "按自己的节奏，一件一件来")
                        .font(.caption).foregroundStyle(.secondary)
                }
                Spacer()
                Button { showTagManager = true } label: {
                    Image(systemName: "tag").font(.subheadline.weight(.semibold))
                        .frame(width: 40, height: 40).background(Palette.surface, in: Circle())
                }.disabled(!store.ready || !store.groupID.isEmpty).accessibilityLabel("管理标签")
            }
            HStack(spacing: 8) {
                Image(systemName: "magnifyingglass").foregroundStyle(.secondary)
                TextField("搜索任务或备注", text: $search)
                if !search.isEmpty { Button { search = "" } label: { Image(systemName: "xmark.circle.fill").foregroundStyle(.secondary) }.accessibilityLabel("清除搜索") }
            }
            .padding(13).background(Palette.surface, in: RoundedRectangle(cornerRadius: 14))
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: 8) {
                    ForEach(TaskFilter.allCases) { item in
                        chip(item.title, selected: filter == item) { filter = item }
                    }
                    Rectangle().fill(.secondary.opacity(0.25)).frame(width: 1, height: 20).padding(.horizontal, 2)
                    chip("全部标签", selected: selectedTagID == nil) { selectedTagID = nil }
                    ForEach(store.tags) { tag in
                        chip(tag.name, selected: selectedTagID == tag.id) { selectedTagID = selectedTagID == tag.id ? nil : tag.id }
                    }
                }
            }
            HStack {
                Text(filter.title).font(.headline)
                Text("\(visibleTodos.count)").font(.caption.weight(.semibold)).foregroundStyle(.secondary)
                Spacer()
            }.padding(.top, 5)
            if store.loading && store.groupTodos.isEmpty {
                ProgressView("正在载入清单…").frame(maxWidth: .infinity).padding(35)
            } else if visibleTodos.isEmpty {
                emptyState
            } else {
                LazyVStack(spacing: 10) {
                    ForEach(visibleTodos) { todo in
                        TaskCard(todo: todo, tags: store.tags, writable: store.writable, canDelete: todo.ownerID.isEmpty || todo.ownerID == store.userID,
                                 onToggle: { Task { await store.toggle(todo) } },
                                 onEdit: { editor = TaskRoute(todo: todo) },
                                 onDelete: { deleteCandidate = todo },
                                 onState: { state in Task { await store.setState(state, todo) } },
                                 onPin: { Task { await store.stamp("todos", todo.id, "pinned_at", enabled: !todo.isPinned) } },
                                 onArchive: { Task { await store.stamp("todos", todo.id, "archived_at", enabled: !todo.isArchived) } })
                    }
                }
            }
        }
    }

    private var emptyState: some View {
        VStack(spacing: 10) {
            Image(systemName: search.isEmpty && selectedTagID == nil ? "checklist" : "magnifyingglass")
                .font(.system(size: 30)).foregroundStyle(Palette.accent.opacity(0.7))
            Text(search.isEmpty && selectedTagID == nil ? (filter == .done ? "还没有完成的任务" : "这里暂时很安静") : "没有找到匹配的任务")
                .font(.headline)
            Text(search.isEmpty && selectedTagID == nil ? "给自己留个小目标吧。" : "试试其他关键词或标签。")
                .font(.subheadline).foregroundStyle(.secondary)
        }
        .frame(maxWidth: .infinity).padding(.vertical, 38)
        .background(Palette.surface, in: RoundedRectangle(cornerRadius: 20))
    }

    private func chip(_ title: String, selected: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Text(title).font(.caption.weight(.semibold)).lineLimit(1)
                .padding(.horizontal, 13).padding(.vertical, 9)
                .foregroundStyle(selected ? Color.white : Color.secondary)
                .background(selected ? Palette.accent : Palette.surface, in: Capsule())
        }.buttonStyle(.plain)
    }


}

private enum TaskFilter: String, CaseIterable, Identifiable {
    case active, all, done, closed, archive
    var id: String { rawValue }
    var title: String { switch self { case .active: "待完成"; case .all: "全部任务"; case .done: "已完成"; case .closed: "已关闭"; case .archive: "归档" } }
}
private struct TaskRoute: Identifiable { let id = UUID(); let todo: Todo? }

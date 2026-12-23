import SwiftUI
import PebbleSDK

struct WorkspacePicker: View {
    let store: TodoStore
    @State private var managesGroups = false

    var body: some View {
        Menu {
            Picker("当前分组", selection: Binding(get: { store.groupID }, set: { store.groupID = $0 })) {
                Text("个人空间").tag("")
                ForEach(store.groups) { group in
                    Text(group.dissolved ? "\(group.name)（已解散）" : group.name).tag(group.id)
                }
            }
            Button("管理分组", systemImage: "person.2") { managesGroups = true }
        } label: {
            Label(store.group?.name ?? "个人空间", systemImage: store.group == nil ? "person.crop.circle" : "person.2")
                .font(.subheadline.weight(.semibold))
        }
        .accessibilityLabel("当前分组：\(store.group?.name ?? "个人空间")")
        .sheet(isPresented: $managesGroups) { WorkspaceView(store: store) }
    }
}

private struct WorkspaceView: View {
    @Environment(DayMembership.self) private var membership
    @State private var paywall = false
    @Environment(\.dismiss) private var dismiss
    let store: TodoStore
    @State private var selectedID: String?
    @State private var createsGroup = false
    @State private var editing: Workspace?

    var body: some View {
        NavigationStack {
            List {
                Section("个人空间") {
                    Button { store.groupID = ""; dismiss() } label: {
                        Label("个人空间", systemImage: "person.crop.circle")
                    }
                }
                Section("共享分组") {
                    ForEach(store.groups) { group in
                        HStack {
                            Button {
                                store.groupID = group.id
                                dismiss()
                            } label: {
                                VStack(alignment: .leading) {
                                    Text(group.name).foregroundStyle(.primary)
                                    if group.dissolved { Text("已解散 · 只读").font(.caption).foregroundStyle(.secondary) }
                                }
                            }.buttonStyle(.plain)
                            Spacer()
                            Button { selectedID = group.id } label: {
                                Image(systemName: "info.circle").accessibilityLabel("管理 \(group.name)")
                            }.buttonStyle(.borderless)
                        }
                    }
                    Button("新建分组", systemImage: "plus") {
                        if membership.active || store.groups.filter({ $0.ownerID == store.userID }).isEmpty { createsGroup = true }
                        else { paywall = true }
                    }.disabled(!store.ready)
                }
            }
            .navigationTitle("分组")
            .toolbar { ToolbarItem(placement: .cancellationAction) { Button("完成") { dismiss() } } }
            .navigationDestination(isPresented: Binding(get: { selectedID != nil }, set: { if !$0 { selectedID = nil } })) {
                if let selectedID { WorkspaceDetail(store: store, groupID: selectedID, editing: $editing) }
            }
        }
        .sheet(isPresented: $paywall) { MembershipPrompt() }
        .sheet(isPresented: $createsGroup) { WorkspaceEditor(group: nil, store: store) }
        .sheet(item: $editing) { WorkspaceEditor(group: $0, store: store) }
        .alert("操作失败", isPresented: Binding(get: { store.error != nil }, set: { if !$0 { store.error = nil } })) {
            Button("好") { store.error = nil }
        } message: { Text(store.error ?? "") }
    }
}

private struct WorkspaceEditor: View {
    @Environment(\.dismiss) private var dismiss
    let group: Workspace?
    let store: TodoStore
    @State private var name = ""
    @State private var detail = ""
    @State private var saving = false
    @State private var error: String?

    var body: some View {
        NavigationStack {
            Form {
                TextField("分组名称", text: $name)
                TextField("分组说明", text: $detail, axis: .vertical)
                if let error { Text(error).foregroundStyle(.red) }
            }.navigationTitle(group == nil ? "新建分组" : "编辑分组")
                .onAppear { name = group?.name ?? ""; detail = group?.detail ?? "" }
                .toolbar {
                    ToolbarItem(placement: .cancellationAction) { Button("取消") { dismiss() } }
                    ToolbarItem(placement: .confirmationAction) {
                        Button("保存") {
                            Task {
                                saving = true
                                defer { saving = false }
                                do { try await store.saveGroup(group?.id, name, detail); dismiss() }
                                catch { self.error = error.localizedDescription }
                            }
                        }.disabled(saving || name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || name.count > 80)
                    }
                }
        }
    }
}

private struct WorkspaceDetail: View {
    @Environment(DayMembership.self) private var membership
    @State private var paywall = false
    @Environment(\.dismiss) private var dismiss
    let store: TodoStore
    let groupID: String
    @Binding var editing: Workspace?
    @State private var names: [String: String] = [:]
    @State private var memberID = ""
    @State private var scansCode = false
    @State private var candidate: UserProfile?
    @State private var working = false
    @State private var confirmation: WorkspaceAction?
    private var group: Workspace? { store.groups.first { $0.id == groupID } }
    private var members: [WorkspaceInvite] { store.invites.filter { $0.groupID == groupID && $0.status == "accepted" } }
    private var pending: [WorkspaceInvite] { store.invites.filter { $0.groupID == groupID && $0.status == "pending" } }
    private var own: Bool { group.map { $0.ownerID == store.userID } ?? false }

    var body: some View {
        if let group {
            List {
                if !group.detail.isEmpty { Section("分组说明") { Text(group.detail) } }
                if group.dissolved {
                    Section { Label("此分组已解散，内容只读", systemImage: "lock") }
                }
                Section("成员") {
                    memberLabel(id: group.ownerID, role: "创建者")
                    ForEach(members) { member in
                        HStack {
                            memberLabel(id: member.userID, role: nil)
                            if own {
                                Spacer()
                                Button("移除", role: .destructive) { confirmation = .remove(member.id) }.buttonStyle(.borderless)
                            }
                        }
                    }
                    if own && !group.dissolved {
                        TextField("输入对方的用户 ID", text: $memberID).textInputAutocapitalization(.never).autocorrectionDisabled()
                        Button("查找用户") { findUser(memberID) }
                            .disabled(working || memberID.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                        Button("扫描对方的二维码", systemImage: "qrcode.viewfinder") { scansCode = true }
                            .disabled(working)
                    }
                }
                if own && !pending.isEmpty {
                    Section("等待对方同意") {
                        ForEach(pending) { invite in
                            HStack {
                                memberLabel(id: invite.userID, role: nil)
                                Spacer()
                                Button("撤回", role: .destructive) { run { try await store.respond(invite.id, "cancelled") } }
                                    .buttonStyle(.borderless)
                            }
                        }
                    }
                }
                Section {
                    if own {
                        if group.dissolved {
                            Button("恢复分组") { run { try await store.changeGroup(groupID, dissolved: false) } }
                            Button("永久删除分组", role: .destructive) { confirmation = .delete }
                        } else {
                            Button("编辑分组") { editing = group }
                            Button("解散分组", role: .destructive) { confirmation = .dissolve }
                        }
                    } else if let selfMember = members.first(where: { $0.userID == store.userID }) {
                        Button("退出分组", role: .destructive) { confirmation = .leave(selfMember.id) }
                    }
                }
            }
            .navigationTitle(group.name)
            .sheet(isPresented: $paywall) { MembershipPrompt() }
            .task(id: [group.ownerID] + (members + pending).map(\.userID)) {
                names = await store.names([group.ownerID] + (members + pending).map(\.userID))
            }
            .sheet(isPresented: $scansCode) {
                InviteScannerSheet { id in
                    scansCode = false
                    findUser(id)
                }
            }
            .confirmationDialog("邀请 \(candidate.map { $0.name.isEmpty ? $0.id : $0.name } ?? "") 加入分组？", isPresented: Binding(get: { candidate != nil }, set: { if !$0 { candidate = nil } }), presenting: candidate) { profile in
                Button("发送邀请") {
                    run { try await store.invite(group, profile.id); memberID = "" }
                }
            } message: { _ in Text("对方同意后，才会同步分组和组内内容。") }
            .confirmationDialog(confirmation?.title ?? "", isPresented: Binding(get: { confirmation != nil }, set: { if !$0 { confirmation = nil } }), presenting: confirmation) { action in
                Button("确认", role: .destructive) { run { try await apply(action) } }
            }
        } else {
            ContentUnavailableView("分组不可用", systemImage: "person.2.slash")
        }
    }

    private func findUser(_ value: String) {
        guard membership.active || members.isEmpty && pending.isEmpty else { paywall = true; return }
        let id = value.trimmingCharacters(in: .whitespacesAndNewlines)
        run {
            guard id != store.userID, !members.contains(where: { $0.userID == id }) else {
                throw DemoError.message("该用户已经在分组中。")
            }
            guard !pending.contains(where: { $0.userID == id }) else { throw DemoError.message("已发送邀请，等待对方同意。") }
            guard let profile = try await store.lookup(id) else { throw DemoError.message("未找到该用户。") }
            candidate = profile
        }
    }

    private func memberLabel(id: String, role: String?) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(names[id].flatMap { $0.isEmpty ? nil : $0 } ?? id)
            let metadata = [role, id == store.userID ? "我" : nil].compactMap { $0 }
            if !metadata.isEmpty { Text(metadata.joined(separator: " · ")).font(.caption).foregroundStyle(.secondary) }
        }
    }

    private func run(_ action: @escaping @MainActor () async throws -> Void) {
        guard !working else { return }
        working = true
        Task {
            defer { working = false }
            do { try await action() }
            catch { store.error = error.localizedDescription }
        }
    }

    private func apply(_ action: WorkspaceAction) async throws {
        switch action {
        case .remove(let id): try await store.respond(id, "revoked")
        case .leave(let id): try await store.respond(id, "left"); if store.groupID == groupID { store.groupID = "" }; dismiss()
        case .dissolve: try await store.changeGroup(groupID, dissolved: true)
        case .delete:
            try await store.deleteGroup(groupID)
            if store.groupID == groupID { store.groupID = "" }
            dismiss()
        }
    }
}

private enum WorkspaceAction {
    case remove(String), leave(String), dissolve, delete
    var title: String {
        switch self {
        case .remove: "移除此成员？"
        case .leave: "退出该分组？"
        case .dissolve: "解散分组？成员仍可查看，不能修改。"
        case .delete: "永久删除分组和组内所有内容？"
        }
    }
}

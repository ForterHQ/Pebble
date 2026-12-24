import PebbleSDK
import SwiftUI

struct AccountSettingsView: View {
    @Environment(SessionModel.self) private var model
    @State private var syncStatus: DatabaseSyncStatus?
    @State private var savingSyncSetting = false
    @State private var syncError: String?

    var body: some View {
        List {
            Section {
                if let user = model.user {
                    NavigationLink {
                        ProfileEditorView(user: user)
                    } label: {
                        Label("个人信息", systemImage: "person.crop.circle")
                    }
                }
            }
            Section {
                Toggle("同步数据", isOn: Binding(
                    get: { syncStatus?.syncEnabled ?? false },
                    set: { enabled in Task { await setSyncEnabled(enabled) } }
                ))
                .disabled(syncStatus == nil || savingSyncSetting)
                if let status = syncStatus, status.queuedTransactions > 0 {
                    Text("待上传事务：\(status.queuedTransactions)")
                        .foregroundStyle(.secondary)
                }
                if let syncError {
                    Text(syncError)
                        .foregroundStyle(.secondary)
                }
            } footer: {
                Text("此设置只影响本机。关闭后仍可编辑，开启后自动上传待同步的修改。")
            }
        }
        .navigationTitle("设置")
        .navigationBarTitleDisplayMode(.inline)
        .task { await observeSyncStatus() }
        .safeAreaInset(edge: .bottom) {
            Button("退出登录", role: .destructive) {
                Task { await model.logout() }
            }
            .buttonStyle(.bordered)
            .controlSize(.large)
            .disabled(model.working)
            .padding(.vertical, 12)
            .frame(maxWidth: .infinity)
            .background(.bar)
        }
    }

    private func observeSyncStatus() async {
        do {
            let statuses = try await model.platform().database.syncStatuses()
            for await status in statuses { syncStatus = status }
        } catch {
            if !Task.isCancelled { syncError = error.localizedDescription }
        }
    }

    private func setSyncEnabled(_ enabled: Bool) async {
        guard !savingSyncSetting else { return }
        savingSyncSetting = true
        syncError = nil
        defer { savingSyncSetting = false }
        do {
            try await model.platform().sync.setEnabled(enabled)
        } catch {
            syncError = error.localizedDescription
        }
    }
}

#if DEBUG
import SwiftUI

struct ConfigurationView: View {
    @Environment(SessionModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var endpoint: String
    @State private var validationError: String?

    init(initialEndpoint: String) {
        _endpoint = State(initialValue: initialEndpoint)
    }

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    TextField("http://192.168.1.10:8090", text: $endpoint)
                        .keyboardType(.URL)
                        .textContentType(.URL)
                        .autocorrectionDisabled()
                        .textInputAutocapitalization(.never)
                        .accessibilityLabel("服务端请求地址")
                        .onChange(of: endpoint) { _ in validationError = nil }
                    if let validationError {
                        Text(validationError).font(.footnote).foregroundStyle(.red)
                    }
                } header: {
                    Text("请求地址")
                } footer: {
                    Text("真机请使用电脑的局域网 IP，模拟器可使用 127.0.0.1。切换地址会恢复该地址对应的登录状态。")
                }
            }
            .disabled(model.working)
            .navigationTitle("开发配置")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("取消") { dismiss() }.disabled(model.working)
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button("保存", action: save)
                        .disabled(model.working || endpoint.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
            }
            .interactiveDismissDisabled(model.working)
        }
    }

    private func save() {
        Task {
            do {
                try await model.updateEndpoint(endpoint)
                dismiss()
            } catch {
                validationError = error.localizedDescription
            }
        }
    }
}
#endif

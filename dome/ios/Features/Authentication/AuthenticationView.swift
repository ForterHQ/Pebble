import AuthenticationServices
import SwiftUI

struct AuthenticationView: View {
    @Environment(SessionModel.self) private var model
    @State private var email = ""
    @State private var password = ""
    @State private var flow: VerificationFlow?
    @FocusState private var focus: Field?
    @Environment(\.colorScheme) private var colorScheme
    #if DEBUG
    @State private var configuring = false
    #endif

    private enum Field { case email, password }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                if let flow {
                    EmailVerificationView(flow: flow, initialEmail: email)
                        .id(flow)
                } else {
                    loginForm
                }
                if let error = model.errorMessage {
                    Text(error)
                        .font(.footnote)
                        .foregroundStyle(.red)
                        .accessibilityIdentifier("authenticationError")
                }
            }
            .frame(maxWidth: 420)
            .padding(.horizontal, 24)
            .padding(.vertical, 24)
            .frame(maxWidth: .infinity)
        }
        .scrollDismissesKeyboard(.interactively)
        .navigationTitle(flow?.title ?? "")
        .navigationBarTitleDisplayMode(.inline)
        .safeAreaInset(edge: .bottom, spacing: 0) {
            if model.working {
                ProgressView().frame(maxWidth: .infinity).padding(8)
                    .background(.regularMaterial)
                    .accessibilityLabel("正在处理")
            }
        }
        .toolbar {
            if flow != nil {
                ToolbarItem(placement: .navigationBarLeading) {
                    Button {
                        model.errorMessage = nil
                        flow = nil
                    } label: {
                        Label("返回登录", systemImage: "chevron.left")
                    }
                    .disabled(model.working)
                }
            }
            #if DEBUG
            if flow == nil {
                ToolbarItem(placement: .navigationBarTrailing) {
                    Button { configuring = true } label: { Image(systemName: "gearshape") }
                        .accessibilityLabel("开发连接")
                }
            }
            #endif
        }
        #if DEBUG
        .sheet(isPresented: $configuring) { ConfigurationView(initialEndpoint: model.endpoint) }
        #endif
    }

    private var loginForm: some View {
        Group {
            VStack(alignment: .leading, spacing: 12) {
                Image(systemName: "checkmark.circle.fill")
                    .font(.system(size: 42)).foregroundStyle(Color(red: 0.27, green: 0.39, blue: 0.34))
                    .padding(.bottom, 12)
                Text("把生活过得有序")
                    .font(.system(.largeTitle, design: .rounded, weight: .bold))
                Text("记下想做的事，留出更多时间给生活。")
                    .font(.subheadline).foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.top, 30).padding(.bottom, 20)
            EmailField(email: $email)
                .focused($focus, equals: .email)
                .submitLabel(.next)
                .onSubmit { focus = .password }

            AuthField("密码") {
                SecureField("输入密码", text: $password)
                    .textContentType(.password)
                    .focused($focus, equals: .password)
                    .submitLabel(.go)
                    .onSubmit(login)
            }

            HStack {
                Button("改用验证码") { open(.login) }
                Spacer()
                Button("注册") { open(.register) }
            }
            .font(.subheadline.weight(.medium))

            Button(action: login) {
                Text("登录").frame(maxWidth: .infinity)
            }
            .buttonStyle(.borderedProminent)
            .controlSize(.large)
            .disabled(validEmail(email) == nil || password.isEmpty)

            AppleLoginButton {
                focus = nil
                Task { await model.loginWithApple() }
            }
            .frame(height: 48)
            .id(colorScheme)
        }
        .disabled(model.working)
    }

    private func open(_ next: VerificationFlow) {
        focus = nil
        password = ""
        model.errorMessage = nil
        flow = next
    }

    private func login() {
        guard let email = validEmail(email), !password.isEmpty else { return }
        focus = nil
        Task { await model.login(email: email, password: password) }
    }
}

private struct AppleLoginButton: UIViewRepresentable {
    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.isEnabled) private var enabled
    let action: () -> Void

    func makeUIView(context: Context) -> ASAuthorizationAppleIDButton {
        let style: ASAuthorizationAppleIDButton.Style = colorScheme == .dark ? .white : .black
        let button = ASAuthorizationAppleIDButton(type: .signIn, style: style)
        button.cornerRadius = 10
        button.addAction(UIAction { [weak coordinator = context.coordinator] _ in
            coordinator?.action()
        }, for: .touchUpInside)
        return button
    }

    func updateUIView(_ button: ASAuthorizationAppleIDButton, context: Context) {
        context.coordinator.action = action
        button.isEnabled = enabled
    }

    func makeCoordinator() -> Coordinator { Coordinator(action: action) }

    final class Coordinator {
        var action: () -> Void

        init(action: @escaping () -> Void) { self.action = action }
    }
}

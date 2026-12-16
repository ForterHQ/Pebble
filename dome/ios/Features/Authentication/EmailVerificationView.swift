import SwiftUI
import PebbleSDK

enum VerificationFlow: String {
    case login, register

    var title: String { self == .login ? "验证码登录" : "注册" }
    var submitTitle: String { self == .login ? "登录" : "验证并注册" }
}

struct EmailVerificationView: View {
    @Environment(SessionModel.self) private var model
    let flow: VerificationFlow
    @State private var email: String
    @State private var code = ""
    @State private var password = ""
    @State private var confirmation = ""
    @State private var issued: IssuedCode?

    private struct IssuedCode {
        let challenge: VerificationChallenge
        let email: String
        let resendAt: Date
    }

    init(flow: VerificationFlow, initialEmail: String) {
        self.flow = flow
        _email = State(initialValue: initialEmail)
    }

    private var validChallenge: IssuedCode? {
        guard let issued, issued.email == validEmail(email) else { return nil }
        return issued
    }

    var body: some View {
        EmailField(email: $email)
            .disabled(model.working)
            .onChange(of: email) { _ in code = "" }

        TimelineView(.periodic(from: .now, by: 1)) { context in
            let resend = resendSeconds(at: context.date)
            let usableCode = validChallenge.map { Double($0.challenge.expiresAt) > context.date.timeIntervalSince1970 } ?? false

            VStack(alignment: .leading, spacing: 18) {
                AuthField("验证码") {
                    HStack {
                        TextField("输入 6 位验证码", text: $code)
                            .keyboardType(.numberPad)
                            .textContentType(.oneTimeCode)
                            .onChange(of: code) { value in
                                let sanitized = String(value.filter { "0123456789".contains($0) }.prefix(6))
                                if code != sanitized { code = sanitized }
                            }
                        Button(resend > 0 ? "\(resend) 秒后重发" : "发送验证码", action: sendCode)
                            .font(.subheadline.weight(.medium))
                            .disabled(validEmail(email) == nil || resend > 0)
                    }
                }

                if validChallenge != nil {
                    Text(usableCode ? "验证码已发送，请查收邮件。" : "验证码已过期，请重新发送。")
                        .font(.footnote)
                        .foregroundStyle(.secondary)
                }

                if flow == .register {
                    AuthField("设置密码") {
                        SecureField("输入新密码", text: $password).textContentType(.newPassword)
                    }
                    AuthField("确认密码") {
                        SecureField("再次输入密码", text: $confirmation).textContentType(.newPassword)
                    }
                    if !confirmation.isEmpty, password != confirmation {
                        Text("两次输入的密码不一致。")
                            .font(.footnote)
                            .foregroundStyle(.red)
                    }
                }

                Button(action: submit) {
                    Text(flow.submitTitle).frame(maxWidth: .infinity)
                }
                .buttonStyle(.borderedProminent)
                .controlSize(.large)
                .disabled(!usableCode || code.count != 6 || (flow == .register && (password.isEmpty || password != confirmation)))
            }
        }
        .disabled(model.working)
    }

    private func resendSeconds(at now: Date) -> Int {
        max(0, Int(ceil(validChallenge?.resendAt.timeIntervalSince(now) ?? 0)))
    }

    private func sendCode() {
        guard let email = validEmail(email) else { return }
        Task {
            if let challenge = await model.sendCode(email: email, purpose: flow.rawValue) {
                issued = IssuedCode(challenge: challenge, email: email, resendAt: Date().addingTimeInterval(Double(challenge.retryAfter)))
                code = ""
            }
        }
    }

    private func submit() {
        guard let issued = validChallenge else { return }
        Task {
            await model.verify(issued.challenge, email: issued.email, code: code, purpose: flow.rawValue, password: password)
        }
    }
}

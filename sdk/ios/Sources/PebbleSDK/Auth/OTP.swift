import Foundation
internal import PebbleBindings

/// 接收验证码的邮箱或国际格式手机号。
public enum OTPDestination: Sendable { case email(String), phone(String) }

/// 登录验证码的类型标记。
public enum SignIn {}
/// 注册验证码的类型标记。
public enum SignUp {}
/// 密码找回验证码的类型标记。
public enum Recovery {}
/// 绑定联系方式的类型标记。
public enum LinkIdentity {}
/// 重新验证的类型标记。
public enum Reverify {}

/// 编译期限制验证码的用途。
public struct OTPPurpose<P>: Sendable {
    let native: OtpPurpose
}

extension OTPPurpose where P == SignIn {
    public static var signIn: Self { .init(native: .signIn) }
}

extension OTPPurpose where P == SignUp {
    public static var signUp: Self { .init(native: .signUp) }
}

extension OTPPurpose where P == Recovery {
    public static var recovery: Self { .init(native: .recovery) }
}

extension OTPPurpose where P == LinkIdentity {
    public static var linkIdentity: Self { .init(native: .linkIdentity) }
}

extension OTPPurpose where P == Reverify {
    public static var reauthentication: Self { .init(native: .reauthentication) }
}

/// 一次性验证凭据，内部由 Rust 绑定目标、用途和账号。
public struct OTPChallenge<P>: Sendable {
    let native: Verification
    let purpose: OTPPurpose<P>
    public var expiresAt: Date { Date(timeIntervalSince1970: Double(native.expiresAt())) }
    public var retryAfter: TimeInterval { TimeInterval(native.retryAfter()) }
    public var maskedDestination: String { native.maskedDestination() }
}

/// 当前会话完成重新验证后的有效期。
public struct Reauthentication: Sendable {
    public let validUntil: Date
    init(data: Data) throws {
        struct Response: Decodable { let valid_until: Int64 }
        let result = try JSONDecoder().decode(Response.self, from: data)
        validUntil = Date(timeIntervalSince1970: Double(result.valid_until))
    }
}

import Foundation
import AuthenticationServices

/// 服务端支持的第三方认证渠道。
public enum OAuthProvider: String, Sendable { case apple, google, wechat }

/// 供宿主应用接入第三方原生 SDK 的授权参数。
public struct OAuthRequest: Sendable {
    public let provider: OAuthProvider
    public let clientID: String
    public let nonce: String
    public let state: String
    public let redirectURI: String
}

/// 原生授权回调的授权码和原始状态值。
public struct OAuthResult: Sendable {
    public let code: String
    public let state: String
    public init(code: String, state: String) {
        self.code = code
        self.state = state
    }
}

/// 自定义渠道授权，返回 nil 时使用系统授权方式。
public typealias OAuthAuthorization = @MainActor @Sendable (OAuthRequest) async throws -> OAuthResult?

@MainActor
func authorize(_ provider: OAuthProvider, challenge: OAuthChallenge, custom: OAuthAuthorization?) async throws -> OAuthResult {
    let request = OAuthRequest(provider: provider, clientID: challenge.clientID, nonce: challenge.nonce,
                               state: challenge.state, redirectURI: challenge.redirectURI)
    if let result = try await custom?(request) { return result }
    guard provider != .wechat else { throw PebbleError.invalidArgument("微信登录需要在初始化时接入微信原生授权回调") }
    let presenter = AuthorizationPresenter()
    return try await withTaskCancellationHandler {
        try await presenter.start(provider, challenge)
    } onCancel: {
        Task { @MainActor in presenter.cancel() }
    }
}

@MainActor
private final class AuthorizationPresenter: NSObject, ASAuthorizationControllerDelegate, ASAuthorizationControllerPresentationContextProviding, ASWebAuthenticationPresentationContextProviding {
    private var apple: ASAuthorizationController?
    private var browser: ASWebAuthenticationSession?
    private var pending: CheckedContinuation<OAuthResult, Error>?

    func start(_ provider: OAuthProvider, _ challenge: OAuthChallenge) async throws -> OAuthResult {
        try Task.checkCancellation()
        return try await withCheckedThrowingContinuation { continuation in
            pending = continuation
            if provider == .apple {
                let request = ASAuthorizationAppleIDProvider().createRequest()
                request.nonce = challenge.nonce
                request.state = challenge.state
                let controller = ASAuthorizationController(authorizationRequests: [request])
                apple = controller
                controller.delegate = self
                controller.presentationContextProvider = self
                controller.performRequests()
                return
            }
            guard let url = URL(string: challenge.authorizationURL), url.scheme == "https",
                  let redirect = URL(string: challenge.redirectURI), let scheme = redirect.scheme else {
                finish(.failure(PebbleError.invalidResponse))
                return
            }
            let session = ASWebAuthenticationSession(url: url, callbackURLScheme: scheme) { [weak self] url, error in
                Task { @MainActor in
                    guard let self else { return }
                    if let error { self.finish(.failure(error)); return }
                    guard let url, url.host == redirect.host, url.path == redirect.path,
                          let query = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems,
                          let code = query.first(where: { $0.name == "code" })?.value,
                          let state = query.first(where: { $0.name == "state" })?.value else {
                        self.finish(.failure(PebbleError.invalidResponse))
                        return
                    }
                    self.finish(.success(.init(code: code, state: state)))
                }
            }
            browser = session
            session.presentationContextProvider = self
            if !session.start() { finish(.failure(PebbleError.invalidArgument("无法展示授权窗口"))) }
        }
    }

    func authorizationController(controller: ASAuthorizationController, didCompleteWithAuthorization authorization: ASAuthorization) {
        guard let credential = authorization.credential as? ASAuthorizationAppleIDCredential,
              let bytes = credential.authorizationCode, let code = String(data: bytes, encoding: .utf8),
              let state = credential.state else { finish(.failure(PebbleError.invalidResponse)); return }
        finish(.success(.init(code: code, state: state)))
    }

    func authorizationController(controller: ASAuthorizationController, didCompleteWithError error: Error) {
        finish(.failure(error))
    }

    private var anchor: ASPresentationAnchor {
        #if canImport(UIKit)
        return UIApplication.shared.connectedScenes.compactMap { ($0 as? UIWindowScene)?.keyWindow }.first ?? UIWindow()
        #else
        return NSApplication.shared.keyWindow ?? NSWindow()
        #endif
    }

    func presentationAnchor(for controller: ASAuthorizationController) -> ASPresentationAnchor { anchor }
    func presentationAnchor(for session: ASWebAuthenticationSession) -> ASPresentationAnchor { anchor }

    func cancel() {
        apple?.cancel()
        browser?.cancel()
        finish(.failure(CancellationError()))
    }

    private func finish(_ result: Result<OAuthResult, Error>) {
        pending?.resume(with: result)
        pending = nil
        apple = nil
        browser = nil
    }
}

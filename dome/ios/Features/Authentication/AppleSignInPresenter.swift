import AuthenticationServices
import UIKit

@MainActor
final class AppleSignInPresenter: NSObject, ASAuthorizationControllerDelegate, ASAuthorizationControllerPresentationContextProviding {
    private var pending: CheckedContinuation<ASAuthorizationAppleIDCredential, Error>?
    private var controller: ASAuthorizationController?
    private var window: UIWindow?
    private var expectedState: String?

    func authorize(nonce: String, state: String) async throws -> ASAuthorizationAppleIDCredential {
        guard pending == nil else { throw DemoError.message("已有 Apple 授权正在进行。") }
        guard let window = UIApplication.shared.connectedScenes
            .compactMap({ $0 as? UIWindowScene })
            .filter({ $0.activationState == .foregroundActive })
            .compactMap(\.keyWindow).first else {
            throw DemoError.message("无法显示 Apple 授权窗口，请重试。")
        }
        self.window = window
        expectedState = state
        return try await withCheckedThrowingContinuation { continuation in
            pending = continuation
            let request = ASAuthorizationAppleIDProvider().createRequest()
            request.requestedScopes = [.email, .fullName]
            request.nonce = nonce
            request.state = state
            let controller = ASAuthorizationController(authorizationRequests: [request])
            self.controller = controller
            controller.delegate = self
            controller.presentationContextProvider = self
            controller.performRequests()
        }
    }

    func authorizationController(controller: ASAuthorizationController, didCompleteWithAuthorization authorization: ASAuthorization) {
        guard let credential = authorization.credential as? ASAuthorizationAppleIDCredential,
              credential.state == expectedState else {
            finish(.failure(DemoError.message("Apple 授权响应无效，请重试。")))
            return
        }
        finish(.success(credential))
    }

    func authorizationController(controller: ASAuthorizationController, didCompleteWithError error: Error) {
        finish(.failure(error))
    }

    func presentationAnchor(for controller: ASAuthorizationController) -> ASPresentationAnchor {
        window ?? UIWindow()
    }

    private func finish(_ result: Result<ASAuthorizationAppleIDCredential, Error>) {
        let continuation = pending
        pending = nil
        controller = nil
        window = nil
        expectedState = nil
        continuation?.resume(with: result)
    }
}

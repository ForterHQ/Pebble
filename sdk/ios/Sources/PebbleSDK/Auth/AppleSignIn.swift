#if canImport(AuthenticationServices)
import Foundation
import AuthenticationServices

extension AuthClient {
    /// Set the request nonce to challenge.nonce before presenting Apple's sheet.
    @discardableResult public func completeAppleLogin(_ challenge: OAuthChallenge, credential: ASAuthorizationAppleIDCredential, binding: Bool = false) async throws -> AuthSession {
        guard let bytes = credential.authorizationCode, let code = String(data:bytes,encoding:.utf8), !code.isEmpty else { throw PebbleError.invalidResponse }
        return try await completeOAuth(challenge, state:challenge.state, code:code, binding:binding)
    }
}
#endif

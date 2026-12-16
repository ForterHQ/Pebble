import Foundation
import CryptoKit
import Security

public enum RequestSigner {
    /// The signed bytes and URL must be sent unchanged. Every retry needs a new nonce.
    public static func sign(_ original: URLRequest, credentials: AuthSession, now: Date = Date(), nonce suppliedNonce: String? = nil) throws -> URLRequest {
        guard let url = original.url, let parts = URLComponents(url: url, resolvingAgainstBaseURL: false),
              let host = parts.host, let key = decodeURLBase64(credentials.signingKey), key.count == 32 else { throw PebbleError.invalidResponse }
        var request = original
        let body = request.httpBody ?? Data()
        let digest = "sha-256=:\(Data(SHA256.hash(data: body)).base64EncodedString()):"
        request.setValue(digest, forHTTPHeaderField: "Content-Digest")
        var components = ["@method", "@authority", "@path", "@query", "content-digest"]
        var authority = host.lowercased()
        if host.contains(":"), !host.hasPrefix("[") { authority = "[\(host.lowercased())]" }
        if let port = parts.port { authority += ":\(port)" }
        var lines = ["\"@method\": \((request.httpMethod ?? "GET").uppercased())", "\"@authority\": \(authority)",
                     "\"@path\": \(parts.percentEncodedPath.isEmpty ? "/" : parts.percentEncodedPath)",
                     "\"@query\": ?\(parts.percentEncodedQuery ?? "")", "\"content-digest\": \(digest)"]
        if let auth = request.value(forHTTPHeaderField: "Authorization") {
            components.append("authorization"); lines.append("\"authorization\": \(auth)")
        }
        if let type = request.value(forHTTPHeaderField: "Content-Type") {
            components.append("content-type"); lines.append("\"content-type\": \(type)")
        } else if !body.isEmpty { throw PebbleError.invalidResponse }
        let nonce: String
        if let suppliedNonce { nonce = suppliedNonce } else {
            var bytes = [UInt8](repeating: 0, count: 24)
            guard SecRandomCopyBytes(kSecRandomDefault, bytes.count, &bytes) == errSecSuccess else { throw PebbleError.invalidResponse }
            nonce = urlBase64(Data(bytes))
        }
        let params = "(\(components.map { "\"\($0)\"" }.joined(separator: " ")));created=\(Int64(now.timeIntervalSince1970));nonce=\"\(nonce)\";keyid=\"\(credentials.keyID)\";alg=\"hmac-sha256\";tag=\"sync-auth-v1\""
        lines.append("\"@signature-params\": \(params)")
        let signature = HMAC<SHA256>.authenticationCode(for: Data(lines.joined(separator: "\n").utf8), using: SymmetricKey(data: key))
        request.setValue("sig1=\(params)", forHTTPHeaderField: "Signature-Input")
        request.setValue("sig1=:\(Data(signature).base64EncodedString()):", forHTTPHeaderField: "Signature")
        return request
    }
    static func urlBase64(_ data: Data) -> String { data.base64EncodedString().replacingOccurrences(of: "+", with: "-").replacingOccurrences(of: "/", with: "_").replacingOccurrences(of: "=", with: "") }
    static func decodeURLBase64(_ string: String) -> Data? {
        let value = string.replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
        return Data(base64Encoded: value + String(repeating: "=", count: (4 - value.count % 4) % 4))
    }
}

/// Signed credentials are never forwarded to another URL, including redirects on the same host.
final class NoAuthRedirects: NSObject, URLSessionTaskDelegate, @unchecked Sendable {
    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse, newRequest request: URLRequest, completionHandler: @escaping (URLRequest?) -> Void) { completionHandler(nil) }
}

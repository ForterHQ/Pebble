import Foundation

enum PebbleLogger {
    static func log(_ category: String, _ message: @autoclosure () -> String) {
        #if DEBUG
        NSLog("Pebble: [%@] %@", category, message())
        #endif
    }

    static func httpRequest(_ request: URLRequest, trace: UUID) {
        #if DEBUG
        let path = request.url?.path ?? "/"
        let body = request.httpBody.map { redactedJSON($0, redactText: path.hasPrefix("/api/auth/")) } ?? "<empty>"
        log("HTTP", "request trace=\(trace) \(request.httpMethod ?? "GET") \(path) body=\(body)")
        #endif
    }

    static func httpResponse(_ response: HTTPURLResponse, data: Data, trace: UUID, elapsed: TimeInterval) {
        #if DEBUG
        let path = response.url?.path ?? "/"
        let body = data.isEmpty ? "<empty>" : redactedJSON(data, redactText: path.hasPrefix("/api/auth/"))
        log("HTTP", "response trace=\(trace) status=\(response.statusCode) path=\(path) duration_ms=\(Int(elapsed * 1000)) body=\(body)")
        #endif
    }

    #if DEBUG
    private static let sensitiveParts = ["authorization", "password", "passcode", "secret", "credential",
                                         "token", "signing", "privatekey", "signature", "email", "phone",
                                         "otp", "apikey", "cookie", "session", "verifier", "keymaterial"]
    private static let sensitiveNames: Set<String> = ["code", "target", "identity", "extra", "name", "avatar"]

    static func redactedJSON(_ data: Data, redactText: Bool = false) -> String {
        guard data.count <= 128 * 1024 else { return "<\(data.count) bytes>" }
        guard let object = try? JSONSerialization.jsonObject(with: data, options: .fragmentsAllowed),
              let encoded = try? JSONSerialization.data(withJSONObject: redact(object, redactText: redactText), options: [.sortedKeys, .fragmentsAllowed]),
              let text = String(data: encoded, encoding: .utf8) else {
            return "<non-JSON \(data.count) bytes>"
        }
        return text.count > 4096 ? String(text.prefix(4096)) + "…" : text
    }

    private static func redact(_ value: Any, redactText: Bool) -> Any {
        if let dictionary = value as? [String: Any] {
            return Dictionary(uniqueKeysWithValues: dictionary.map { key, item in
                let name = key.lowercased().filter { $0.isLetter || $0.isNumber }
                let secret = sensitiveNames.contains(name) || sensitiveParts.contains(where: { name.contains($0) })
                return (key, secret ? "<redacted>" : redact(item, redactText: redactText))
            })
        }
        if let array = value as? [Any] { return array.prefix(30).map { redact($0, redactText: redactText) } }
        if value is String && redactText { return "<redacted>" }
        return value
    }
    #endif
}

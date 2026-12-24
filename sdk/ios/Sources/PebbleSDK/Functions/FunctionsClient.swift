import Foundation
internal import PebbleBindings

/// 云方法的公开元数据。
public struct CloudMethod: Sendable {
    public let name: String
    public let description: String?
    public let auth: String
    public let module: String
}

public struct FunctionsClient: Sendable {
    let auth: AuthClient

    /// 列出当前账号可调用的云方法。
    public func list() async throws -> [CloudMethod] {
        do { return try await auth.service().listFunctions().map {
            CloudMethod(name: $0.name, description: $0.description, auth: $0.auth, module: $0.module)
        } }
        catch { throw translate(error, context: .functions) }
    }

    /// 调用云方法，发送 JSON 参数并返回 JSON 结果。
    public func invoke(_ name: String, body: Value = .object([:])) async throws -> Value {
        do {
            let data = try await auth.service().invokeFunction(name: name, input: JSONEncoder().encode(body))
            return try JSONDecoder().decode(Value.self, from: data)
        } catch { throw translate(error, context: .functions) }
    }
}

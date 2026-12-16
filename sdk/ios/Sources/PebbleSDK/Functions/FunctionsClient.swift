import Foundation

public struct CloudMethod: Decodable, Sendable, Equatable {
    public let name: String
    public let description: String?
    public let auth: String
    public let module: String
}
private struct CloudMethodList: Decodable { let methods: [CloudMethod] }
private struct CloudMethodCall: Encodable { let name: String; let input: JSONValue }
private struct CloudMethodResult: Decodable { let result: JSONValue }

/// Published server-side methods callable by an authenticated application.
public struct FunctionsClient: Sendable {
    private let baseURL: URL
    private let auth: AuthClient
    init(baseURL: URL, auth: AuthClient) { self.baseURL = baseURL; self.auth = auth }

    public func list() async throws -> [CloudMethod] {
        var request = URLRequest(url: baseURL.appendingPathComponent("api/cloud/v1/methods"))
        request.httpMethod = "GET"
        setEnvironmentHeader(on: &request)
        do { return try JSONDecoder().decode(CloudMethodList.self, from: await auth.send(request)).methods }
        catch let error as AuthAPIError { throw PebbleError.server(status: error.status, body: Data(error.message.utf8)) }
    }

    public func invoke(_ name: String, input: JSONValue = .object([:])) async throws -> JSONValue {
        var request = URLRequest(url: baseURL.appendingPathComponent("api/cloud/v1/call"))
        request.httpMethod = "POST"
        request.timeoutInterval = 30
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        setEnvironmentHeader(on: &request)
        request.httpBody = try JSONEncoder().encode(CloudMethodCall(name: name, input: input))
        do { return try JSONDecoder().decode(CloudMethodResult.self, from: await auth.send(request)).result }
        catch let error as AuthAPIError { throw PebbleError.server(status: error.status, body: Data(error.message.utf8)) }
    }

    private func setEnvironmentHeader(on request: inout URLRequest) {
        request.setValue(PebbleEnvironment.current.rawValue, forHTTPHeaderField: "X-Sync-Environment")
    }
}

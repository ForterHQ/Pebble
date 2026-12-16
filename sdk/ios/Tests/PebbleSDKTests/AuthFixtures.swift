import XCTest
import Foundation
@testable import PebbleSDK

final class StubProtocol: URLProtocol {
    static var handler: ((URLRequest) throws -> (Int, Data))?
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        do {
            let (status, data) = try Self.handler!(request)
            let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data); client?.urlProtocolDidFinishLoading(self)
        } catch { client?.urlProtocol(self, didFailWithError: error) }
    }
    override func stopLoading() {}
}
func fixtureCredentials(token: String = "token", expiry: Int64 = Int64(Date().timeIntervalSince1970)+600) -> AuthSession {
    AuthSession(accessToken:token,refreshToken:"refresh",sessionID:"session1",keyID:"session1",signingKey:RequestSigner.urlBase64(Data("01234567890123456789012345678901".utf8)),expiresAt:expiry,user:UserPayload(id:"alice",collectionId:"users-id",name:"",accountType:"registered",status:"active",extra:[:]))
}

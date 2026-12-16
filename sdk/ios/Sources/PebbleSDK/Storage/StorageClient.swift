import Foundation

/// Authenticated file access supported by the current Pebble server.
/// The current server exposes the signed-in user's avatar endpoint.
public struct StorageClient: Sendable {
    private let auth: AuthClient
    init(auth: AuthClient) { self.auth = auth }

    public func uploadAvatar(_ jpeg: Data, for user: User) async throws {
        guard let session = await auth.currentSession, session.user.principal == user.principal else {
            throw PebbleError.accountMismatch
        }
        try await user.update(avatarJPEG: jpeg)
    }

    public func downloadAvatar(for user: User) async throws -> Data {
        guard let session = await auth.currentSession, session.user.principal == user.principal else {
            throw PebbleError.accountMismatch
        }
        return try await user.downloadAvatar()
    }
}

import Foundation

/// Starts and stops the application's foreground HTTP streams.
public actor RealtimeClient {
    private let database: DatabaseClient
    private let auth: AuthClient

    init(database: DatabaseClient, auth: AuthClient) {
        self.database = database
        self.auth = auth
    }

    public func start() async throws {
        await auth.startEvents()
        try await database.engine().startAutomaticSync()
    }

    public func stop() async {
        await auth.stopEvents()
        await database.stopAutomaticSync()
    }
}

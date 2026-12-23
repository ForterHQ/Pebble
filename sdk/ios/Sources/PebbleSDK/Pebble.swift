import Foundation

/// Entry point for the Pebble platform SDK. All feature clients share one
/// authenticated transport and the same server/environment identity.
public final class Pebble: Sendable {
    public static var environment: PebbleEnvironment { .current }
    public let auth: AuthClient
    public let realtime: RealtimeClient
    public let database: DatabaseClient
    public let functions: FunctionsClient
    public let storage: StorageClient
    public let users: UsersClient

    /// The active account's setting on this device. New databases start paused.
    public func syncEnabled() async throws -> Bool {
        try await database.syncEnabled()
    }

    /// Changes the active account's setting. Enabling starts sync in the background.
    public func setSyncEnabled(_ enabled: Bool) async throws {
        try await database.setSyncEnabled(enabled)
    }

    /// Returns a subscription handle. Observe its state to track the initial catch-up.
    public func subscribe(_ stream: String, parameters: [String: JSONValue]? = nil, priority: Int? = nil,
                          ttl: Int64? = nil) async throws -> DatabaseSubscriptionHandle {
        try await database.subscribe(DatabaseSubscription(stream: stream, parameters: parameters, priority: priority, ttl: ttl))
    }

    /// Set `databaseDirectory` to an App Group directory to share SQLite.
    /// An extension can set `syncOnWrite` to false and leave the connection to the host app.
    public init(
        url: URL,
        session: URLSession = .shared,
        persistSession: Bool = true,
        syncParameters: [String: JSONValue] = [:],
        includeDefaultStreams: Bool = true,
        databaseDirectory: URL? = nil,
        syncOnWrite: Bool = true,
        notificationLanguage: @escaping @Sendable () -> NotificationLanguage = { .current }
    ) {
        let auth = AuthClient(baseURL: url, session: session, storage: persistSession ? SessionStore(endpoint: url) : nil, notificationLanguage: notificationLanguage)
        let database = DatabaseClient(baseURL: url, session: session, auth: auth,
                                      syncParameters: syncParameters, includeDefaultStreams: includeDefaultStreams,
                                      databaseDirectory: databaseDirectory, syncOnWrite: syncOnWrite)
        self.auth = auth
        self.database = database
        self.realtime = RealtimeClient(database: database, auth: auth)
        self.functions = FunctionsClient(baseURL: url, auth: auth)
        self.storage = StorageClient(auth: auth)
        self.users = UsersClient(auth: auth, database: database)
    }
}

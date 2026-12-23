import Foundation

public enum UserFetchPolicy: Sendable {
    case localOnly, remoteOnly, remoteAndStore, cacheFirst
}

public struct UserProfile: Codable, Equatable, Sendable {
    public let id: String
    public let name: String
    public let version: String
    public let avatarPath: String?
    public let avatarVersion: String?
}

struct CachedUserProfile: Sendable {
    let profile: UserProfile
    let checked: Int64
}

private struct LookupInput: Encodable {
    struct Entry: Encodable {
        let id: String
        let version: String?
    }
    let users: [Entry]
}

private struct LookupOutput: Decodable {
    struct Entry: Decodable {
        let id: String
        let status: String
        let profile: UserProfile?
    }
    let users: [Entry]
}

/// Signed display-profile reads and observations of the active account's local cache.
public actor UsersClient {
    private let auth: AuthClient
    private let database: DatabaseClient
    private var requests: Task<Void, Never>?
    private var signals: [UUID: AsyncStream<Void>.Continuation] = [:]
    private static let fresh: Int64 = 300_000
    private static let offline: Int64 = 86_400_000

    init(auth: AuthClient, database: DatabaseClient) {
        self.auth = auth
        self.database = database
    }

    public func get(_ id: String, policy: UserFetchPolicy = .cacheFirst) async throws -> UserProfile? {
        try await getMany([id], policy: policy)[id]
    }

    /// Returns visible records keyed by ID. Up to 50 distinct IDs per call.
    public func getMany(_ ids: [String], policy: UserFetchPolicy = .cacheFirst) async throws -> [String: UserProfile] {
        let ids = try Self.validate(ids)
        guard !ids.isEmpty else { return [:] }
        let account = try await activeAccount()
        if policy == .localOnly { return try await load(ids, policy: policy, account: account) }
        let earlier = requests
        let fetch = Task {
            await earlier?.value
            return try await load(ids, policy: policy, account: account)
        }
        requests = Task { _ = await fetch.result }
        return try await withTaskCancellationHandler {
            try await fetch.value
        } onCancel: {
            fetch.cancel()
        }
    }

    private func load(_ ids: [String], policy: UserFetchPolicy, account: AuthClient.DatabaseSession) async throws -> [String: UserProfile] {
        try Task.checkCancellation()
        let store = policy != .remoteOnly
        let engine = store ? try await self.engine(for: account) : nil
        let cached = try await engine?.userProfiles(ids) ?? [:]
        try await require(account)
        if policy == .localOnly { return Self.available(cached, maxAge: Self.offline) }
        let fresh = policy == .cacheFirst ? Self.available(cached, maxAge: Self.fresh) : [:]
        let needed = ids.filter { fresh[$0] == nil }
        guard !needed.isEmpty else { return fresh }
        let input = LookupInput(users: needed.map {
            .init(id: $0, version: store ? cached[$0]?.profile.version : nil)
        })
        let data: Data
        do {
            data = try await auth.sendProfileRequest("users/lookup", body: JSONEncoder().encode(input), account: account)
        } catch {
            try await require(account)
            let transient = (error as? URLError).map { $0.code != .cancelled }
                ?? (error as? AuthAPIError).map { $0.status == 429 || $0.status >= 500 } ?? false
            let usable = Self.available(cached, maxAge: Self.offline)
            if policy == .cacheFirst, transient, !usable.isEmpty { return usable }
            throw error
        }
        let response = try JSONDecoder().decode(LookupOutput.self, from: data)
        var missing = Set(needed)
        var updated: [String: UserProfile] = [:]
        var removed: [String] = []
        for row in response.users {
            guard missing.remove(row.id) != nil else { throw PebbleError.invalidResponse }
            switch row.status {
            case "updated":
                guard let profile = row.profile, profile.id == row.id else { throw PebbleError.invalidResponse }
                updated[row.id] = profile
            case "unchanged":
                guard store, let profile = cached[row.id]?.profile else { throw PebbleError.invalidResponse }
                updated[row.id] = profile
            case "unavailable":
                removed.append(row.id)
            default:
                throw PebbleError.invalidResponse
            }
        }
        guard missing.isEmpty else { throw PebbleError.invalidResponse }
        try await require(account)
        if store || !removed.isEmpty {
            let target: RealtimeSyncCoordinator
            if let engine { target = engine } else { target = try await self.engine(for: account) }
            try await target.storeUserProfiles(store ? Array(updated.values) : [], removing: removed, checked: Self.now)
            try await require(account)
            for continuation in signals.values { continuation.yield() }
        }
        return fresh.merging(updated) { _, profile in profile }
    }

    public func watch(_ id: String) -> AsyncThrowingStream<UserProfile?, Error> {
        let source = watchMany([id])
        return AsyncThrowingStream(bufferingPolicy: .bufferingNewest(1)) { continuation in
            let task = Task {
                do {
                    for try await profiles in source { continuation.yield(profiles[id]) }
                    continuation.finish()
                } catch { continuation.finish(throwing: error) }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    /// Observes local snapshots. Call getMany to refresh from the server.
    public func watchMany(_ ids: [String]) -> AsyncThrowingStream<[String: UserProfile], Error> {
        let (stream, output) = AsyncThrowingStream<[String: UserProfile], Error>.makeStream(bufferingPolicy: .bufferingNewest(1))
        let (updates, changes) = AsyncStream<Void>.makeStream(bufferingPolicy: .bufferingNewest(1))
        let id = UUID()
        signals[id] = changes
        changes.yield()
        let task = Task {
            var expiry: Task<Void, Never>?
            defer {
                expiry?.cancel()
                changes.finish()
                signals[id] = nil
            }
            do {
                let ids = try Self.validate(ids)
                let account = try await activeAccount()
                let events = await auth.events()
                let session = Task {
                    for await _ in events {
                        if await auth.databaseSession != account {
                            output.yield([:])
                            changes.finish()
                            break
                        }
                    }
                }
                defer { session.cancel() }
                let engine = try await engine(for: account)
                var previous: [String: UserProfile]?
                for await _ in updates {
                    guard !Task.isCancelled else { break }
                    expiry?.cancel()
                    let cached = try await engine.userProfiles(ids)
                    guard await auth.databaseSession == account else { output.yield([:]); break }
                    let visible = Self.available(cached, maxAge: Self.offline)
                    if visible != previous {
                        previous = visible
                        output.yield(visible)
                    }
                    if let oldest = visible.keys.compactMap({ cached[$0]?.checked }).min() {
                        expiry = Task {
                            try? await Task.sleep(for: .milliseconds(max(1, oldest + Self.offline - Self.now)))
                            if !Task.isCancelled { changes.yield() }
                        }
                    }
                }
                output.finish()
            } catch { output.finish(throwing: error) }
        }
        output.onTermination = { _ in task.cancel(); changes.finish() }
        return stream
    }

    /// Downloads the versioned avatar using the signed transport.
    public func avatar(_ profile: UserProfile, policy: UserFetchPolicy = .cacheFirst) async throws -> Data? {
        guard let version = profile.avatarVersion else { return nil }
        _ = try Self.validate([profile.id])
        guard version.range(of: #"\A[a-f0-9]{64}\z"#, options: .regularExpression) != nil else {
            throw PebbleError.invalidResponse
        }
        let account = try await activeAccount()
        let engine = policy == .remoteOnly ? nil : try await self.engine(for: account)
        if policy == .localOnly || policy == .cacheFirst {
            let cached = try await engine?.userAvatar(id: profile.id, version: version, cutoff: Self.now - Self.offline)
            try await require(account)
            if cached != nil || policy == .localOnly { return cached }
        }
        do {
            let data = try await auth.sendProfileRequest("users/\(profile.id)/avatar/\(version)", account: account)
            try await require(account)
            if let engine, data.count <= 1 << 20 {
                try await engine.storeUserAvatar(data, id: profile.id, version: version)
            }
            try await require(account)
            return data
        } catch let error as AuthAPIError where error.code == "AVATAR_NOT_FOUND" {
            try await require(account)
            return nil
        }
    }

    private func activeAccount() async throws -> AuthClient.DatabaseSession {
        guard let account = await auth.databaseSession else { throw PebbleError.unauthenticated }
        return account
    }

    private func require(_ account: AuthClient.DatabaseSession) async throws {
        try Task.checkCancellation()
        guard await auth.databaseSession == account else { throw PebbleError.accountMismatch }
    }

    private func engine(for account: AuthClient.DatabaseSession) async throws -> RealtimeSyncCoordinator {
        let engine = try await database.engine()
        try await require(account)
        return engine
    }

    private static var now: Int64 { Int64(Date().timeIntervalSince1970 * 1000) }

    private static func validate(_ ids: [String]) throws -> [String] {
        let unique = Set(ids)
        guard unique.count <= 50, unique.allSatisfy({ $0.range(of: #"\A[a-z0-9]{1,64}\z"#, options: .regularExpression) != nil }) else {
            throw PebbleError.invalidResponse
        }
        return unique.sorted()
    }

    private static func available(_ cached: [String: CachedUserProfile], maxAge: Int64) -> [String: UserProfile] {
        let cutoff = now - maxAge
        return cached.filter { $0.value.checked > cutoff }.mapValues(\.profile)
    }
}

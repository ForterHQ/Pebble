import Foundation
import Observation

public enum UserChange: Sendable, Equatable {
    case updated
    case signedOut
}

@MainActor
public final class UserObservation {
    private var cancelHandler: (() -> Void)?

    fileprivate init(cancel: @escaping () -> Void) {
        cancelHandler = cancel
    }

    public func cancel() {
        cancelHandler?()
        cancelHandler = nil
    }
}

/// Observable, server-authoritative information for the authenticated user.
/// Profile writes use HTTP, and connected devices receive committed profiles over SSE.
@Observable
@MainActor
public final class User {
    public private(set) var id: String
    public private(set) var collectionID: String
    public private(set) var name: String
    public private(set) var avatar: String?
    public private(set) var accountType: String
    public private(set) var status: String
    public private(set) var extra: [String: JSONValue]
    public private(set) var isAuthenticated = true
    public nonisolated let principal: String

    @ObservationIgnored private let auth: AuthClient
    @ObservationIgnored private var updated: String?
    @ObservationIgnored private var observers: [UUID: @MainActor @Sendable (UserChange) -> Void] = [:]

    init(auth: AuthClient, record: UserPayload) {
        self.auth = auth
        self.id = record.id
        self.collectionID = record.collectionId
        self.name = record.name
        self.avatar = record.avatar
        self.accountType = record.accountType
        self.status = record.status
        self.extra = record.extra
        self.principal = record.principal
        self.updated = record.updated
    }

    /// Registers a callback for UIKit, AppKit, and other non-SwiftUI clients.
    /// The returned token can be cancelled when the observing screen is closed.
    @discardableResult
    public func observeChanges(
        _ observer: @escaping @MainActor @Sendable (UserChange) -> Void
    ) -> UserObservation {
        let id = UUID()
        observers[id] = observer
        return UserObservation { [weak self] in self?.observers[id] = nil }
    }

    /// Fetches the current profile from the server and updates this model.
    public func refresh() async throws {
        try await auth.fetchUserProfile(for: self)
    }

    /// Updates profile fields over HTTP. Omitted values remain unchanged.
    public func update(
        name: String? = nil,
        avatarJPEG: Data? = nil,
        extra: [String: JSONValue]? = nil
    ) async throws {
        try await auth.updateUserProfile(for: self, name: name, avatarJPEG: avatarJPEG, extra: extra)
    }

    public func updateExtra(_ values: [String: JSONValue]) async throws {
        try await auth.updateUserExtra(values, for: self)
    }

    public func downloadAvatar() async throws -> Data {
        try await auth.fetchUserAvatar(for: self)
    }

    func apply(_ record: UserPayload) {
        guard isAuthenticated, record.principal == principal else { return }
        if let incoming = record.updated {
            if let updated, incoming < updated { return }
            updated = incoming
        }
        guard id != record.id
                || collectionID != record.collectionId
                || name != record.name
                || avatar != record.avatar
                || accountType != record.accountType
                || status != record.status
                || extra != record.extra else { return }

        id = record.id
        collectionID = record.collectionId
        name = record.name
        avatar = record.avatar
        accountType = record.accountType
        status = record.status
        extra = record.extra
        publish(.updated)
    }

    func applySignedOut() {
        guard isAuthenticated else { return }
        isAuthenticated = false
        publish(.signedOut)
    }

    private func publish(_ change: UserChange) {
        for observer in observers.values { observer(change) }
    }
}

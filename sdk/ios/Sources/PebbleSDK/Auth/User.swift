import Foundation
import Observation
internal import PebbleBindings

@MainActor
@Observable
final class AccountView {
    private(set) var user: CurrentUser?
    var generation: UInt64? { user?.generation }
    @ObservationIgnored var didChangeGeneration: ((UInt64?) -> Void)?
    @ObservationIgnored private var closed = false
    @ObservationIgnored private let endpoint: URL

    init(endpoint: URL) { self.endpoint = endpoint }

    func synchronize(_ snapshot: AuthSnapshot?, service: PebbleService) {
        guard !closed, service.currentGeneration() == snapshot?.generation else { return }
        guard let snapshot else {
            replace(nil)
            return
        }
        if let user, user.generation == snapshot.generation {
            user.apply(snapshot.record, endpoint: endpoint)
        } else {
            replace(CurrentUser(generation: snapshot.generation, payload: snapshot.record, endpoint: endpoint))
        }
    }

    func close() {
        closed = true
        replace(nil)
        didChangeGeneration = nil
    }

    private func replace(_ next: CurrentUser?) {
        guard user?.generation != next?.generation else { return }
        let retired = user?.generation
        user?.invalidate()
        user = next
        didChangeGeneration?(retired)
    }
}

/// 当前账号的可观察资料，同一会话内持续更新同一个对象。
@MainActor
@Observable
public final class CurrentUser: Identifiable {
    public var isAnonymous: Bool { accountType == "anonymous" }
    public private(set) var email: String?
    public private(set) var phone: String?
    public nonisolated let id: String
    public nonisolated let collectionID: String
    public private(set) var name: String
    public private(set) var avatarURL: URL?
    public private(set) var accountType: String
    public private(set) var status: String
    public private(set) var extra: [String: Value]
    public private(set) var isAuthenticated = true
    let generation: UInt64

    init(generation: UInt64, payload: UserPayload, endpoint: URL) {
        email = payload.email
        phone = payload.phone
        id = payload.id
        collectionID = payload.collectionId
        self.generation = generation
        name = payload.name
        avatarURL = profileURL(payload.avatarURL, endpoint: endpoint)
        accountType = payload.accountType
        status = payload.status
        extra = payload.extra
    }

    func apply(_ payload: UserPayload, endpoint: URL) {
        if email != payload.email { email = payload.email }
        if phone != payload.phone { phone = payload.phone }
        if name != payload.name { name = payload.name }
        let url = profileURL(payload.avatarURL, endpoint: endpoint)
        if avatarURL != url { avatarURL = url }
        if accountType != payload.accountType { accountType = payload.accountType }
        if status != payload.status { status = payload.status }
        if extra != payload.extra { extra = payload.extra }
    }

    func invalidate() {
        isAuthenticated = false
        name = ""
        email = nil
        phone = nil
        avatarURL = nil
        extra = [:]
    }
}

func profileURL(_ raw: String?, endpoint: URL) -> URL? {
    guard let raw, !raw.isEmpty,
          let url = URL(string: raw, relativeTo: endpoint.appending(path: "", directoryHint: .isDirectory))?.absoluteURL,
          let scheme = url.scheme?.lowercased(), scheme == "https" || scheme == "http",
          url.host != nil, url.user == nil, url.password == nil else { return nil }
    return url
}

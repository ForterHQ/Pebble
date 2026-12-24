import Foundation
import Observation
internal import PebbleBindings

/// 资料请求和可见性状态。
public enum UserProfileState: Sendable {
    case loading, available, stale, unavailable, invalidated
}

struct ProfileSnapshot: Decodable, Sendable {
    let name: String
    let avatarURL: String?
    enum CodingKeys: String, CodingKey { case name; case avatarURL = "avatar_url" }
}

/// 持续更新的用户展示资料。
@MainActor
@Observable
public final class UserProfile {
    public nonisolated let id: String
    public private(set) var name: String?
    public private(set) var avatarURL: URL?
    public private(set) var state: UserProfileState = .loading
    @ObservationIgnored private let release: @Sendable () -> Void

    init(id: String, release: @escaping @Sendable () -> Void) {
        self.id = id
        self.release = release
    }

    deinit { release() }

    func apply(_ snapshot: ProfileSnapshot?, endpoint: URL) {
        if name != snapshot?.name { name = snapshot?.name }
        let url = profileURL(snapshot?.avatarURL, endpoint: endpoint)
        if avatarURL != url { avatarURL = url }
        let next: UserProfileState = snapshot == nil ? .unavailable : .available
        if state != next { state = next }
    }

    func disconnect() {
        if state != .stale { state = .stale }
    }

    func invalidate() {
        name = nil
        avatarURL = nil
        state = .invalidated
    }
}

/// 请求及观察当前账号可访问的用户展示资料。
@MainActor
public final class UsersClient {
    private final class Entry {
        weak var model: UserProfile?
        let token: UUID
        init(_ model: UserProfile, token: UUID) {
            self.model = model
            self.token = token
        }
    }

    private var entries: [String: Entry] = [:]
    private var subscriptions: [[String]: Task<Void, Never>] = [:]
    private var rebuildTask: Task<Void, Never>?
    private var foreground = true
    private var closed = false
    private let account: AccountView
    private let native: PebbleService
    private let endpoint: URL

    init(account: AccountView, native: PebbleService, endpoint: URL) {
        self.account = account
        self.native = native
        self.endpoint = endpoint
    }

    deinit {
        rebuildTask?.cancel()
        for subscription in subscriptions.values { subscription.cancel() }
    }

    /// 开始观察指定用户。只要调用方仍持有资料对象，后续调用就返回同一个实例。
    public func get(_ id: String) throws -> UserProfile {
        try validate([id])
        return model(id)
    }

    /// 批量开始观察，返回按用户 ID 索引的资料对象。重用已持有的实例。
    public func getMany(_ ids: [String]) throws -> [String: UserProfile] {
        try validate(ids)
        var result: [String: UserProfile] = [:]
        for id in ids where result[id] == nil { result[id] = model(id) }
        return result
    }

    private func validate(_ ids: [String]) throws {
        guard !closed else { throw CancellationError() }
        guard let generation = native.currentGeneration() else { throw PebbleError.unauthenticated }
        guard account.generation == generation else { throw PebbleError.accountMismatch }
        guard ids.allSatisfy({ id in
            !id.isEmpty && id.utf8.count <= 64 && id.utf8.allSatisfy { (97...122).contains($0) || (48...57).contains($0) }
        }) else { throw PebbleError.invalidArgument("用户 ID 格式无效") }
    }

    private func model(_ id: String) -> UserProfile {
        if let existing = entries[id]?.model { return existing }
        let token = UUID()
        let result = UserProfile(id: id) { [weak self] in
            Task { @MainActor in self?.remove(id, token: token) }
        }
        entries[id] = Entry(result, token: token)
        scheduleRebuild()
        return result
    }

    private func remove(_ id: String, token: UUID) {
        guard entries[id]?.token == token else { return }
        entries[id] = nil
        scheduleRebuild()
    }

    private func scheduleRebuild() {
        guard foreground, !closed, rebuildTask == nil else { return }
        rebuildTask = Task { [weak self] in
            await Task.yield()
            guard !Task.isCancelled, let self else { return }
            self.rebuildTask = nil
            self.rebuild()
        }
    }

    private func rebuild() {
        guard let generation = account.generation else { return }
        var pending = Set(entries.compactMap { $0.value.model == nil ? nil : $0.key })
        var eligible: [[String]] = []
        for ids in Array(subscriptions.keys) {
            let remaining = ids.filter { pending.contains($0) }
            if remaining == ids {
                eligible.append(ids)
                pending.subtract(ids)
            } else {
                subscriptions.removeValue(forKey: ids)?.cancel()
            }
        }
        for ids in eligible where ids.count < 50 && !pending.isEmpty {
            let extra = Array(pending.sorted().prefix(50 - ids.count))
            subscriptions.removeValue(forKey: ids)?.cancel()
            subscribe((ids + extra).sorted(), generation: generation)
            pending.subtract(extra)
        }
        let ids = pending.sorted()
        for start in stride(from: 0, to: ids.count, by: 50) {
            subscribe(Array(ids[start..<min(start + 50, ids.count)]), generation: generation)
        }
    }

    private func subscribe(_ ids: [String], generation: UInt64) {
        let native = self.native
        subscriptions[ids] = Task { [weak self] in
            do {
                guard !Task.isCancelled, self?.account.generation == generation else { return }
                let observer = try native.liveProfiles(ids: ids, generation: generation)
                try await withTaskCancellationHandler {
                    while !Task.isCancelled, let data = await observer.next() {
                        let snapshots = try JSONDecoder().decode([String: ProfileSnapshot]?.self, from: data)
                        guard !Task.isCancelled, let self, self.account.generation == generation else { return }
                        for id in ids {
                            if let snapshots {
                                self.entries[id]?.model?.apply(snapshots[id], endpoint: self.endpoint)
                            } else {
                                self.entries[id]?.model?.disconnect()
                            }
                        }
                    }
                } onCancel: { observer.cancel() }
                observer.cancel()
            } catch {}
            guard !Task.isCancelled, let self, self.account.generation == generation else { return }
            self.subscriptions[ids] = nil
            for id in ids { self.entries[id]?.model?.disconnect() }
        }
    }

    func setForeground(_ value: Bool) {
        guard foreground != value else { return }
        foreground = value
        if value {
            scheduleRebuild()
        } else {
            stopSubscriptions()
            for entry in entries.values { entry.model?.disconnect() }
        }
    }

    func invalidate() {
        stopSubscriptions()
        for entry in entries.values { entry.model?.invalidate() }
        entries.removeAll()
    }

    func close() {
        closed = true
        invalidate()
    }

    private func stopSubscriptions() {
        rebuildTask?.cancel()
        rebuildTask = nil
        for subscription in subscriptions.values { subscription.cancel() }
        subscriptions.removeAll()
    }
}

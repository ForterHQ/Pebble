import SwiftUI

private struct ClientKey: EnvironmentKey {
    static let defaultValue: PebbleClient? = nil
}
private struct GenerationKey: EnvironmentKey {
    static let defaultValue: UInt64? = nil
}
extension EnvironmentValues {
    fileprivate var pebbleClient: PebbleClient? {
        get { self[ClientKey.self] }
        set { self[ClientKey.self] = newValue }
    }
    fileprivate var pebbleGeneration: UInt64? {
        get { self[GenerationKey.self] }
        set { self[GenerationKey.self] = newValue }
    }
    /// 读取祖先视图通过 .pebble(client) 注入的客户端。
    public var pebble: PebbleClient {
        guard let client = pebbleClient else { preconditionFailure("请在根视图调用 .pebble(client)") }
        return client
    }
}

@MainActor private struct ClientScope: ViewModifier {
    let client: PebbleClient
    func body(content: Content) -> some View {
        content.environment(\.pebbleClient, client)
            .environment(\.pebbleGeneration, client.database.scope.generation)
    }
}

extension View {
    /// 注入客户端，账号切换时重新绑定子视图的查询。
    @MainActor public func pebble(_ client: PebbleClient) -> some View {
        modifier(ClientScope(client: client))
    }
}

public enum ModelStore { case synced, device, account }

public struct QuerySort<M: PebbleEntity> {
    let apply: @MainActor (ModelQuery<M>) -> ModelQuery<M>
    /// 按属性降序排列。
    public static func descending<V>(_ key: KeyPath<M, V>) -> Self { Self { $0.order(key, .descending) } }
    /// 按属性升序排列。
    public static func ascending<V>(_ key: KeyPath<M, V>) -> Self { Self { $0.order(key) } }
}

public struct QueryInclude<M: PebbleEntity> {
    let apply: @MainActor (ModelQuery<M>) -> ModelQuery<M>
    /// 预加载此关联属性。
    public static func relation<T: PebbleEntity>(_ key: KeyPath<M, ToOne<T>>) -> Self { Self { $0.include(key) } }
    /// 批量预取多关联计数，与列表使用同一读快照。
    public static func count<T: PebbleEntity>(_ key: KeyPath<M, ToMany<T>>) -> Self { Self { $0.withCount(key) } }
}

@MainActor @Observable
public final class QueryState<M: PebbleEntity> {
    public private(set) var isLoading = true
    public private(set) var error: Error?
    public private(set) var hasMore = false
    public var isEmpty: Bool { items.isEmpty }
    private(set) var items: [M] = []
    @ObservationIgnored private var task: Task<Void, Never>?
    @ObservationIgnored private var signature: Data?
    @ObservationIgnored private var database: Database?
    @ObservationIgnored private var scope: RowScope?
    @ObservationIgnored private var base: ModelQuery<M>?
    @ObservationIgnored private var size: UInt32?
    @ObservationIgnored private var limit: UInt32?
    deinit { task?.cancel() }

    func bind(_ query: ModelQuery<M>?, size: UInt32?) {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        let next = query.flatMap { try? encoder.encode($0.plan) }
        guard
            task == nil || database !== query?.database || scope != query?.scope || size != self.size
                || next != signature
                || base?.includes.map({ $0.map(\.name) }) != query?.includes.map({ $0.map(\.name) })
        else { return }
        signature = next
        database = query?.database
        scope = query?.scope
        self.size = size
        limit = size
        base = query
        observe(reset: true)
    }
    private func observe(reset: Bool) {
        task?.cancel()
        task = Task { [weak self, base, limit] in
            guard !Task.isCancelled else { return }
            if reset {
                self?.items = []
                self?.hasMore = false
            }
            self?.error = nil
            self?.isLoading = true
            guard let base else {
                self?.error = ModelError.invalidQuery("视图缺少 PebbleClient")
                self?.isLoading = false
                return
            }
            let q = limit.map { base.limit($0 == .max ? $0 : $0 + 1) } ?? base
            do {
                for try await values in q.watch() {
                    guard !Task.isCancelled, let self else { return }
                    let count = limit.map(Int.init) ?? values.count
                    self.hasMore = values.count > count
                    self.items = Array(values.prefix(count))
                    self.isLoading = false
                }
            } catch {
                guard !Task.isCancelled else { return }
                self?.error = error
                self?.isLoading = false
            }
        }
    }
    /// 增加一页并继续观察当前窗口。
    public func loadMore() {
        guard let limit, let size, hasMore, !isLoading else { return }
        self.limit = UInt32(clamping: UInt64(limit) + UInt64(size))
        observe(reset: false)
    }
    /// 手动重建失败的观察。
    public func retry() { observe(reset: false) }
}

/// 根据环境中的客户端和当前账号自动观察模型列表。
@MainActor @propertyWrapper
public struct PebbleQuery<M: PebbleEntity>: @preconcurrency DynamicProperty {
    @Environment(\.pebbleClient) private var client
    @Environment(\.pebbleGeneration) private var generation
    @State private var state = QueryState<M>()
    private let store: ModelStore
    private let filter: ((M.Fields) -> ModelPredicate)?
    private let order: [QuerySort<M>]
    private let include: [QueryInclude<M>]
    private let pageSize: UInt32?

    public init(
        _ type: M.Type = M.self, store: ModelStore = .synced,
        filter: ((M.Fields) -> ModelPredicate)? = nil, order: [QuerySort<M>] = [],
        include: [QueryInclude<M>] = [], pageSize: UInt32? = nil
    ) {
        self.store = store
        self.filter = filter
        self.order = order
        self.include = include
        self.pageSize = pageSize.map { max(1, $0) }
    }

    public var wrappedValue: [M] {
        guard store == .device || state.items.first?._record.scope.generation == generation else { return [] }
        return state.items
    }
    public var projectedValue: QueryState<M> { state }

    public mutating func update() {
        guard let client else {
            state.bind(nil, size: pageSize)
            return
        }
        let database: Database
        switch store {
        case .synced: database = client.database
        case .device: database = client.localStore.device
        case .account: database = client.localStore.account
        }
        var query = database.from(M.self)
        if let filter { query = query.filter(filter) }
        for key in order { query = key.apply(query) }
        for relation in include { query = relation.apply(query) }
        state.bind(query, size: pageSize)
    }
}

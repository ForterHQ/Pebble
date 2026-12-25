import Foundation
internal import PebbleBindings

/// Pebble iOS SDK 的入口。认证、同步和 SQLite 操作由 Rust 执行。
@MainActor
public final class PebbleClient {
    public let auth: AuthClient
    public let database: Database
    public let localStore: LocalStore
    public let sync: SyncClient
    public let assets: AssetClient
    public let functions: FunctionsClient
    public let users: UsersClient
    private let account: AccountView
    private let storage: RowStorage
    private var closed = false
    private static var activeNamespaces = Set<String>()
    private var namespace: String?
    private var lifecycle: Lifecycle?

    private func observeLifecycle() {
        lifecycle = Lifecycle { [weak self] active in try? await self?.setForeground(active) }
    }

    /// 初始化服务地址、同步表、两类本地表及客户端行为。
    public struct Configuration: Sendable {
        let url: URL
        let environment: PebbleEnvironment
        let database: DatabaseConfiguration?
        let authorization: OAuthAuthorization?
        let localStore: LocalStoreConfiguration
        let storage: StorageConfiguration
        let sync: SyncConfiguration
        let notificationLanguage: @Sendable () -> NotificationLanguage

        /// 建立配置。默认使用应用支持目录，将会话保存至 Keychain，并启用默认同步流。
        public init(url: URL, environment: PebbleEnvironment = .current, database: DatabaseConfiguration? = nil,
                    localStore: LocalStoreConfiguration = .init(), storage: StorageConfiguration = .init(),
                    sync: SyncConfiguration = .init(),
                    authorization: OAuthAuthorization? = nil,
                    notificationLanguage: @escaping @Sendable () -> NotificationLanguage = { .current }) {
            self.url = url
            self.authorization = authorization
            self.environment = environment
            self.database = database
            self.localStore = localStore
            self.storage = storage
            self.sync = sync
            self.notificationLanguage = notificationLanguage
        }
    }

    /// 同步数据库的表、字段及索引定义。
    public struct DatabaseConfiguration: @unchecked Sendable {
        let schema: Schema

        /// 设置 App 随包发布的同步 Schema。
        let models: [any PebbleEntity.Type]
        init(schema: Schema) { self.schema = schema; self.models = [] }
        /// 从已生成的模型加载字段、索引与关联。
        public init(models: [any PebbleEntity.Type]) {
            self.models = models
            self.schema = Schema(manifest: Data())
        }
    }

    /// 设备共享和当前账号各自的本地数据库定义。
    public struct LocalStoreConfiguration: @unchecked Sendable {
        let deviceSchema: LocalSchema
        let accountSchema: LocalSchema

        /// 声明两类本地表。
        let deviceModels: [any PebbleEntity.Type]
        let accountModels: [any PebbleEntity.Type]
        /// 注册设备共享模型和账号私有模型。
        public init(deviceModels: [any PebbleEntity.Type] = [], accountModels: [any PebbleEntity.Type] = []) {
            self.deviceModels = deviceModels
            self.accountModels = accountModels
            self.deviceSchema = .init()
            self.accountSchema = .init()
        }
        init(deviceSchema: LocalSchema = .init(), accountSchema: LocalSchema) {
            self.deviceModels = []
            self.accountModels = []
            self.deviceSchema = deviceSchema
            self.accountSchema = accountSchema
        }
    }

    /// 本地文件和登录状态的存储选项。
    public struct StorageConfiguration: Sendable {
        let directory: URL

        /// 指定数据库根目录。
        public init(directory: URL = .applicationSupportDirectory) {
            self.directory = directory
        }
    }

    /// 新账号打开数据库时采用的同步选项。
    public struct SyncConfiguration: Sendable {
        let enabledByDefault: Bool
        let includeDefaultStreams: Bool
        let subscriptions: [DatabaseSubscription]

        /// 设置初始同步开关、默认同步流和额外订阅。
        public init(enabledByDefault: Bool = true, includeDefaultStreams: Bool = true,
                    subscriptions: [DatabaseSubscription] = []) {
            self.enabledByDefault = enabledByDefault
            self.includeDefaultStreams = includeDefaultStreams
            self.subscriptions = subscriptions
        }
    }

    /// 打开 SDK、初始化设备库并恢复上次保留的登录状态。
    public static func open(_ options: Configuration) async throws -> PebbleClient {
        let key = fileKey(options.url.absoluteString + "|" + options.environment.rawValue)
        guard activeNamespaces.insert(key).inserted else {
            throw PebbleError.invalidArgument("该服务环境已有打开的客户端，请复用客户端或先关闭")
        }
        do {
            let client = try await open(options, storage: nil)
            client.namespace = key
            return client
        } catch {
            activeNamespaces.remove(key)
            throw error
        }
    }

    static func open(_ options: Configuration, storage injected: (any PlatformStorage)?) async throws -> PebbleClient {
        guard options.storage.directory.isFileURL else {
            throw PebbleError.invalidArgument("数据库根目录必须是本地目录")
        }
        let synced = options.database?.models ?? []
        let local = options.localStore
        let groups = [synced, local.deviceModels, local.accountModels]
        func relationIndexes(_ models: [any PebbleEntity.Type]) throws -> [String: [[String]]] {
            var indexes: [String: [[String]]] = [:]
            for model in models {
                for relation in model.modelSchema.collections {
                    let route = try relation.route(owner: model.modelSchema)
                    let columns = [route.owner_field] + (route.target_field.map { [$0] } ?? []) + ["id"]
                    indexes[route.table, default: []].append(columns)
                }
            }
            return indexes
        }
        for (index, models) in groups.enumerated() {
            try Database.validateSchema(models, synced: index == 0)
        }
        let syncedIndexes = try relationIndexes(synced)
        let deviceIndexes = try relationIndexes(local.deviceModels)
        let accountIndexes = try relationIndexes(local.accountModels)
        let schema = try (options.database?.schema.manifest.isEmpty == false
            ? options.database!.schema : Schema(tables: synced.map {
                $0.modelSchema.syncTable(adding: syncedIndexes[$0.tableName] ?? [])
            })).prepared()
        let endpoint = options.url
        let namespace = fileKey(endpoint.absoluteString + "|" + options.environment.rawValue)
        let root = options.storage.directory.appending(path: "Pebble", directoryHint: .isDirectory)
            .appending(path: namespace, directoryHint: .isDirectory)
        let keychain = injected ?? AppleStorage(root: root, namespace: namespace)
        let streamOptions = StreamConfiguration(include_defaults: options.sync.includeDefaultStreams, subscriptions: options.sync.subscriptions)
        let device = try JSONEncoder().encode(DeviceInfoProvider.requestFields())
        let native: PebbleService
        do {
            native = try await PebbleService.openConfigured(endpoint: endpoint.absoluteString,
                environment: options.environment.rawValue, acceptLanguage: options.notificationLanguage().acceptLanguage,
                deviceJson: device, databaseDirectory: root.path, streamsJson: JSONEncoder().encode(streamOptions),
                schema: schema, enabledByDefault: options.database != nil && options.sync.enabledByDefault, storage: keychain)
        } catch { throw translate(error) }
        let account = AccountView(endpoint: endpoint)
        let auth = AuthClient(native: native, account: account, authorization: options.authorization,
                              notificationLanguage: options.notificationLanguage)
        let storage = RowStorage(auth: auth,
            deviceSchema: local.deviceModels.isEmpty ? local.deviceSchema : .init(tables: local.deviceModels.map { $0.modelSchema.localTable(adding: deviceIndexes[$0.tableName] ?? []) }),
            accountSchema: local.accountModels.isEmpty ? local.accountSchema : .init(tables: local.accountModels.map { $0.modelSchema.localTable(adding: accountIndexes[$0.tableName] ?? []) }))
        let client = PebbleClient(endpoint: endpoint, native: native, auth: auth, account: account, storage: storage)
        do {
            for (db, models) in zip([client.database, client.localStore.device, client.localStore.account], groups) {
                db.models = Dictionary(uniqueKeysWithValues: models.map { ($0.tableName, $0) })
            }
            try await storage.openDevice()
            await auth.updateSession()
            try await auth.setForeground(true)
            client.observeLifecycle()
            return client
        } catch {
            await client.close()
            throw translate(error)
        }
    }

    private init(endpoint: URL, native: PebbleService, auth: AuthClient, account: AccountView, storage: RowStorage) {
        self.auth = auth
        self.account = account
        self.storage = storage
        database = Database(storage: storage, identity: account, kind: .synced)
        localStore = LocalStore(storage: storage, identity: account)
        let databaseClient = DatabaseClient(auth: auth)
        sync = SyncClient(auth: auth, database: databaseClient)
        assets = AssetClient(database: databaseClient)
        functions = FunctionsClient(auth: auth)
        let users = UsersClient(account: account, native: native, endpoint: endpoint)
        self.users = users
        let status = sync.status
        account.didChangeGeneration = { [weak users, weak storage, weak account, weak database, weak accountStore = localStore.account] retired in
            database?.invalidate()
            accountStore?.invalidate()
            status.follow(account?.generation == nil ? nil : databaseClient)
            users?.invalidate()
            if let retired { Task { await storage?.invalidateAccount(generation: retired) } }
        }
    }

    /// 获取当前会话的可观察用户资料。未登录时返回 nil。
    public func currentUser() -> CurrentUser? { account.user }

    /// 切换前后台状态，控制网络持续同步和资料观察。
    func setForeground(_ active: Bool) async throws {
        try await auth.setForeground(active)
        users.setForeground(active)
    }

    /// 关闭数据库、网络同步和资料观察，释放 SDK 资源。
    public func close() async {
        guard !closed else { return }
        closed = true
        lifecycle = nil
        for db in [database, localStore.device, localStore.account] {
            db.closed = true
            db.invalidate()
        }
        sync.status.stop()
        users.close()
        await auth.close()
        await storage.close()
        if let namespace { Self.activeNamespaces.remove(namespace) }
        namespace = nil
    }

    deinit {
        guard let namespace else { return }
        let auth = auth
        let storage = storage
        Task { @MainActor in
            await auth.close()
            await storage.close()
            Self.activeNamespaces.remove(namespace)
        }
    }
}


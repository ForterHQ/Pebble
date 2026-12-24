import Foundation
internal import PebbleBindings

struct StreamConfiguration: Codable {
    let include_defaults: Bool
    let subscriptions: [DatabaseSubscription]
}

/// 管理同步开关、订阅、状态及失败记录。
@MainActor
public struct SyncClient: Sendable {
    let auth: AuthClient
    let database: DatabaseClient
    public let status = SyncStatus()

    /// 读取当前账号的同步开关。
    public func enabled() async throws -> Bool { try await database.syncEnabled() }

    /// 设置当前账号的同步开关。
    public func setEnabled(_ enabled: Bool) async throws { try await database.setSyncEnabled(enabled) }

    /// 运行同步直到收到当前检查点。
    @discardableResult
    public func synchronize() async throws -> SyncCheckpoint {
        do {
            let report = try await auth.service().synchronizeWithReport()
            return SyncCheckpoint(revision: report.checkpoint.revision, acceptedWrite: report.checkpoint.acceptedWrite,
                                  confirmedTransactions: report.confirmed, rejectedTransactions: report.rejected)
        } catch { throw translate(error) }
    }

    /// 持续观察连接状态、待上传事务、重试和失败。
    public func observeStatus() async throws -> AsyncStream<DatabaseSyncStatus> { try await database.syncStatuses() }

    /// 读取当前额外同步流及其参数。
    public func getSubscriptions() async throws -> [DatabaseSubscription] {
        do {
            let data = try await auth.service().subscriptions()
            return try JSONDecoder().decode(StreamConfiguration.self, from: data).subscriptions
        } catch { throw translate(error, context: .sync) }
    }

    /// 重新连接并提交仍在队列中的事务，校验失败的事务需要修正后重新提交。
    public func retryFailedWrites() async throws {
        do { try await auth.service().retryFailedWrites() }
        catch { throw translate(error, context: .sync) }
    }

    /// 查询当前账号已经被服务端拒绝的本地事务。
    public func getUploadFailures(limit: UInt32 = 1000) async throws -> [UploadFailure] {
        try await database.syncFailures(limit: limit).map {
            UploadFailure(transactionID: Int64($0.transaction) ?? 0, code: $0.code, message: $0.message,
                          fields: (try? JSONDecoder().decode([APIFieldIssue].self, from: Data($0.fieldsJson.utf8))) ?? [])
        }
    }

    /// 替换额外同步流订阅，并设置是否加入服务端默认流。
    public func setSubscriptions(_ subscriptions: [DatabaseSubscription], includeDefaults: Bool = true) async throws {
        let options = StreamConfiguration(include_defaults: includeDefaults, subscriptions: subscriptions)
        do { try await auth.service().setSubscriptions(streams: JSONEncoder().encode(options)) }
        catch { throw translate(error) }
    }
}


/// 本次同步发布的检查点和调用开始时已进入队列的事务结果。
public struct SyncCheckpoint: Sendable {
    public let revision: String
    public let acceptedWrite: String?
    public let confirmedTransactions: [Int64]
    public let rejectedTransactions: [Int64]
}

/// 服务端拒绝某一笔本地事务时的详情。
public struct UploadFailure: Sendable {
    public let transactionID: Int64
    public let code: String
    public let message: String
    public let fields: [APIFieldIssue]
}

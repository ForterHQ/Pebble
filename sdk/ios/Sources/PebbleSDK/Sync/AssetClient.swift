import Foundation
internal import PebbleBindings

public struct AssetTransfer: Decodable, Equatable, Sendable {
    public enum State: String, Decodable, Sendable {
        case pending, submitting, committed, failed
    }

    public let transactionID: Int64
    public let assetID: String
    public let collection: String
    public let recordID: String
    public let field: String
    public let name: String
    public let state: State
    public let bytesSent: Int64
    public let size: Int64
    public let attempts: Int
    public let lastError: String?
    public let localURL: URL
    public var fractionCompleted: Double { size > 0 ? Double(bytesSent) / Double(size) : 0 }
}

/// 读取当前账号的附件队列。确认同步后，附件会从队列移除。
@MainActor
public struct AssetClient: Sendable {
    let database: DatabaseClient

    public func transfers() async throws -> [AssetTransfer] {
        do {
            let replica = try await database.replica()
            return try await Self.read(replica)
        } catch { throw translate(error) }
    }

    private static func read(_ replica: PebbleReplica) async throws -> [AssetTransfer] {
        let data = try await replica.assetTransfers()
        return try JSONDecoder().decode([AssetTransfer].self, from: data)
    }

    /// 订阅当前账号的队列变化。退出账号时结束观察。
    public func observeProgress() -> AsyncThrowingStream<[AssetTransfer], Error> {
        AsyncThrowingStream(bufferingPolicy: .bufferingNewest(1)) { continuation in
            let task = Task {
                do {
                    let replica = try await database.replica()
                    var last: [AssetTransfer]?
                    while !Task.isCancelled {
                        let current = try await Self.read(replica)
                        if current != last {
                            continuation.yield(current)
                            last = current
                        }
                        try await Task.sleep(for: .milliseconds(current.isEmpty ? 1000 : 250))
                    }
                    continuation.finish()
                } catch is CancellationError {
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: translate(error))
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    /// 对明确失败的整笔写入重新排队，保留原附件和版本检查。
    @discardableResult
    public func retry(transactionID: Int64) async throws -> Int64 {
        do {
            return try await database.replica().resolveFailedAssets(transaction: transactionID, retry: true)
        } catch { throw translate(error) }
    }

    /// 放弃失败事务并移除本机保留的附件副本。
    public func discard(transactionID: Int64) async throws {
        do {
            _ = try await database.replica().resolveFailedAssets(transaction: transactionID, retry: false)
        } catch { throw translate(error) }
    }
}

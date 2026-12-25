import Foundation
internal import PebbleBindings

/// 同一字段的并发修改。一个冲突对应整笔原子事务。
public struct ModelConflict: Identifiable, Sendable {
    /// 失败事务中涉及的记录及提交时的值。
    public struct Change: Decodable, Sendable {
        public let collection: String
        public let id: String
        public let action: String
        public let values: [String: Value]?
        public let baseline: [String: Value]?

        enum CodingKeys: String, CodingKey {
            case collection, action, values
            case id = "row_id"
            case baseline = "preconditions"
        }
    }
    public let id: Int64
    public let fields: [APIFieldIssue]
    public let changes: [Change]
    fileprivate let generation: UInt64
    fileprivate let owner: DatabaseClient
}

public enum ConflictResolution: Sendable {
    /// 采用已下发的远端版本，清除原事务。
    case remote
    /// 保留本次修改，基于最新可见字段创建新的同步事务。
    case local
}

extension SyncClient {
    /// 获取当前账号尚未处理的模型字段冲突。
    public func conflicts() async throws -> [ModelConflict] {
        struct Batch: Decodable { let mutations: [ModelConflict.Change] }
        let generation = try await auth.activeGeneration()
        let failures = try await database.syncFailures(limit: .max)
        guard try await auth.activeGeneration() == generation else { throw PebbleError.accountMismatch }
        let decoder = JSONDecoder()
        return try failures.filter { $0.code == "FIELD_CONFLICT" }.map { failure in
            guard let id = Int64(failure.transaction) else { throw PebbleError.invalidResponse }
            let batch = try decoder.decode(Batch.self, from: Data(failure.requestJson.utf8))
            let fields = try decoder.decode([APIFieldIssue].self, from: Data(failure.fieldsJson.utf8))
            return ModelConflict(
                id: id, fields: fields, changes: batch.mutations, generation: generation, owner: database)
        }
    }

    /// 处理整笔事务。选择保留本地修改时返回新事务号，可用 transactionStatus 查询。
    @discardableResult
    public func resolve(_ conflict: ModelConflict, using resolution: ConflictResolution) async throws -> Int64? {
        guard conflict.owner === database else { throw PebbleError.accountMismatch }
        let replica = try await database.replica()
        guard try await auth.activeGeneration() == conflict.generation else { throw PebbleError.accountMismatch }
        do {
            let id = try await replica.resolveModelConflict(transaction: conflict.id, keepLocal: resolution == .local)
            return id == 0 ? nil : id
        } catch { throw translate(error, context: .sync) }
    }
}

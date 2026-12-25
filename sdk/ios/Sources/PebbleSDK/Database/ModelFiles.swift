import Foundation
import Observation
internal import PebbleBindings

/// 文件引用仅持久化 ID。私有链接由 Rust 按需刷新。
@MainActor @Observable
public final class PebbleFile: Identifiable {
    public nonisolated let id: String
    let input: FileInput?
    weak var database: Database?
    let scope: RowScope?
    public private(set) var info: FileInfo?
    public var name: String? { info?.name ?? sourceName }
    public var size: Int64? { info?.size }
    public var width: Int64? { info?.width }
    public var height: Int64? { info?.height }
    public var mimeType: String? { info?.mimeType }
    public var transferState: AssetTransfer.State? { database?.transfers[id]?.state }
    public var progress: Double { database?.transfers[id]?.fractionCompleted ?? (input == nil ? 1 : 0) }
    private var sourceName: String? {
        switch input {
        case .data(_, let name): return name
        case .url(let url): return url.lastPathComponent
        case nil: return nil
        }
    }
    init(id: String, record: ModelRecord) {
        self.id = id
        database = record.database
        scope = record.scope
        input = nil
    }
    private init(input: FileInput) {
        id = UUID().uuidString
        scope = nil
        self.input = input
    }
    /// 将本地文件加入待保存草稿。
    public static func file(url: URL) -> PebbleFile { .init(input: .url(url)) }
    /// 将内存数据加入待保存草稿。
    public static func data(_ data: Data, name: String) -> PebbleFile { .init(input: .data(data, name: name)) }
    /// 获取当前账号可用的地址，同时加载文件名、大小和图片信息。
    public func url() async throws -> URL {
        if case .url(let url) = input { return url }
        guard let database, let scope, database.scope == scope else { throw ModelError.invalidated }
        let replica = try await database.storage.replica(scope)
        do {
            let data = try await replica.assetInfo(ids: [id])
            guard database.scope == scope, !database.closed else { throw PebbleError.accountMismatch }
            guard let item = try JSONDecoder().decode([FileInfo].self, from: data).first else {
                throw ModelError.recordNotFound
            }
            info = item
            return item.url
        } catch { throw translate(error) }
    }
}

extension ModelRecord {
    /// 供宏将附件变更记录到草稿。
    public func setFiles(_ name: String, _ item: PebbleFile?) {
        guard editable else { return }
        cells[name]?.error =
            item.map { $0.input == nil && ($0.database !== database || $0.scope != scope) } == true
            ? "附件属于其他数据库或账号" : nil
        cells[name]?.decoded = item as Any
        if let input = item?.input {
            cells[name]?.raw = .attachments([input], append: false)
        } else {
            cells[name]?.raw = item.map { .string($0.id) } ?? .null
        }
    }
    /// 供宏将附件变更记录到草稿。
    public func setFiles(_ name: String, _ items: [PebbleFile]) {
        guard editable, let cell = cells[name] else { return }
        cell.decoded = items
        let inputs = items.compactMap(\.input)
        let existing = items.filter { $0.input == nil }.map(\.id)
        cell.error =
            items.contains { $0.input == nil && ($0.database !== database || $0.scope != scope) } ? "附件属于其他数据库或账号" : nil
        if inputs.isEmpty {
            cell.raw = .array(existing.map(Value.string))
        } else if existing.isEmpty
            || (existing == cell.originalIDs && items.prefix(existing.count).allSatisfy({ $0.input == nil }))
        {
            cell.raw = .attachments(inputs, append: !existing.isEmpty)
        } else {
            cell.error = "请分开提交附件移除与追加"
        }
    }
}

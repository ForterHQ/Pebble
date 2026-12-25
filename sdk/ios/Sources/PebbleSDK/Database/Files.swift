import Foundation
internal import PebbleBindings

/// 文件内容只用于本地写入。执行事务时 SDK 会持久化一份独立副本。
public enum FileInput: Sendable, Equatable {
    case data(Data, name: String)
    case url(URL)
}

extension Value {
    static func file(_ data: Data, name: String = "file") -> Self {
        .attachments([.data(data, name: name)], append: false)
    }

    static func file(url: URL) -> Self {
        .attachments([.url(url)], append: false)
    }

    static func files(_ data: [Data]) -> Self {
        .attachments(data.map { .data($0, name: "file") }, append: false)
    }

    static func files(urls: [URL]) -> Self {
        .attachments(urls.map(FileInput.url), append: false)
    }

    static func appendFiles(_ data: [Data]) -> Self {
        .attachments(data.map { .data($0, name: "file") }, append: true)
    }

    static func appendFiles(urls: [URL]) -> Self {
        .attachments(urls.map(FileInput.url), append: true)
    }

    /// 按当前记录返回的本地或远端 URL 移除，忽略查询参数。
    static func removeFiles(_ urls: [URL]) -> Self {
        .object(["$file": "remove", "ids": .array(urls.map { .text($0.lastPathComponent) })])
    }
}

extension DataStatement {
    func assetStep(_ sources: inout [AssetSource]) throws -> DataStep {
        guard case .plan(var plan) = source else { return try nativeStep() }
        for index in plan.values.indices {
            for (field, value) in plan.values[index] {
                guard case .attachments(let files, let append) = value else { continue }
                var inputs: [Value] = []
                for file in files {
                    inputs.append(.integer(Int64(sources.count)))
                    switch file {
                    case .data(let data, let name):
                        sources.append(.init(name: name, data: data, path: nil))
                    case .url(let url):
                        guard url.isFileURL else { throw PebbleError.invalidArgument("上传需要本地文件 URL") }
                        sources.append(.init(name: url.lastPathComponent, data: nil, path: url.path))
                    }
                }
                plan.values[index][field] = .object([
                    "$file": .text(append ? "append" : "replace"), "inputs": .array(inputs)
                ])
            }
        }
        return .query(plan: try JSONEncoder().encode(plan))
    }
}

public struct FileInfo: Decodable, Sendable, Equatable {
    public let id: String
    public let name: String
    public let size: Int64
    public let mimeType: String?
    public let checksum: String
    public let url: URL
    public let metadata: [String: Value]?
    public var width: Int64? {
        if case .integer(let value) = metadata?["width"] { return value }
        return nil
    }
    public var height: Int64? {
        if case .integer(let value) = metadata?["height"] { return value }
        return nil
    }

    enum CodingKeys: String, CodingKey {
        case id, name, size, checksum, url, metadata
        case mimeType = "mime_type"
    }
}

extension Row {
    /// 本地待上传文件返回 file URL。私有远端地址过期后重新读取即可。
    public func url(_ field: String) async throws -> URL? {
        try await fileInfo(field)?.url
    }

    public func urls(_ field: String) async throws -> [URL] {
        try await fileInfos(field).map(\.url)
    }

    public func fileInfo(_ field: String) async throws -> FileInfo? {
        try await fileInfos(field).first
    }

    public func fileInfos(_ field: String) async throws -> [FileInfo] {
        guard let value = self[field], value != .null else { return [] }
        guard case .text(let raw) = value, let replica else {
            throw PebbleError.invalidArgument("需要同步库的文件字段")
        }
        if raw.isEmpty { return [] }
        let ids = raw.hasPrefix("[") ? try JSONDecoder().decode([String].self, from: Data(raw.utf8)) : [raw]
        if ids.isEmpty { return [] }
        do {
            let data = try await replica.assetInfo(ids: ids)
            return try JSONDecoder().decode([FileInfo].self, from: data)
        } catch {
            throw translate(error)
        }
    }
}

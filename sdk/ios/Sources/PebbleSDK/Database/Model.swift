import Foundation
import Observation
internal import PebbleBindings

public enum ModelState: Sendable { case available, deleted, unavailable, invalidated }
public enum ModelSyncState: String, Decodable, Sendable {
    case localOnly, pending, uploading, awaitingConfirmation, synced, conflict, rejected, blocked, cancelled
}
public enum RelationState: Sendable { case empty, unloaded, loading, loaded, partial, unavailable }

public struct FieldIssue: Sendable, Equatable {
    public let model: String
    public let recordID: String
    public let index: Int
    public let field: String
    public let code: String
    public let message: String
}

public enum ModelError: LocalizedError {
    case validationFailed([FieldIssue])
    case modelNotRegistered(String)
    case schemaMismatch(String)
    case recordNotFound, invalidated, conflict, transactionTooLarge, timeout
    case syncRejected(Int64)
    case invalidQuery(String)
    public var errorDescription: String? {
        switch self {
        case .validationFailed(let errors):
            return errors.map { "第 \($0.index+1) 项 \($0.model).\($0.field)（\($0.recordID)）\($0.message)" }.joined(
                separator: "\n")
        case .modelNotRegistered(let table): return "当前数据库未注册模型 \(table)"
        case .schemaMismatch(let field): return "字段缺失或类型不匹配 \(field)"
        case .recordNotFound: return "找不到对应的记录"
        case .invalidated: return "对象或编辑会话已经失效"
        case .conflict: return "记录已被修改或删除，请重新读取后合并"
        case .transactionTooLarge: return "同步事务超过 2 MiB，请分批导入"
        case .timeout: return "等待服务器确认超时"
        case .syncRejected(let id): return "同步事务 \(id) 被拒绝"
        case .invalidQuery(let message): return message
        }
    }
}

/// @PebbleModel 根据属性生成此协议的实现。
public protocol PebbleEntity: AnyObject, Identifiable, Observable where ID == String {
    associatedtype Fields
    associatedtype Draft: ModelDraft<Self>
    associatedtype Snapshot: Sendable
    static var tableName: String { get }
    static var fields: Fields { get }
    @MainActor static var modelSchema: ModelSchema { get }
    @MainActor static func _snapshot(_ record: ModelRecord) -> Snapshot
    var _record: ModelRecord { get }
    init(_record: ModelRecord)
}

extension PebbleEntity {
    /// 本地对象当前是否可用。
    @MainActor public var state: ModelState { _record.state }
    @MainActor public var isValid: Bool { state == .available && _record.valid }
    @MainActor public var isDeleted: Bool { state == .deleted }
    /// 当前记录的同步进度。
    @MainActor public var syncState: ModelSyncState { _record.syncState }
    /// 以当前版本为基线创建独立的可编辑草稿。
    @MainActor public func edit() throws -> Draft {
        try _record.check()
        return Draft(record: _record, new: false)
    }
    /// 返回可跨隔离域传递的不可变值。关联、附件仅保留 ID。
    @MainActor public func snapshot() -> Snapshot { Self._snapshot(_record) }
    /// 区分未加载的关联、无关联和本地缺少的关联。
    @MainActor public func relationState<V>(_ path: KeyPath<Self, V>) -> RelationState {
        guard let field = Self.modelSchema.column(path) else { return .unavailable }
        return _record.relationState(field.name)
    }
}

@MainActor @Observable
final class ModelCell {
    var raw: Value?
    var stored: Value?
    var mergeRelation = false
    var decoded: Any?
    var links: [any PebbleEntity]?
    var error: String?
    var loading = false
    var originalIDs: [String] = []
    func copy() -> ModelCell {
        let cell = ModelCell()
        cell.raw = raw
        cell.stored = stored
        cell.mergeRelation = mergeRelation
        cell.decoded = decoded
        cell.links = links
        cell.error = error
        cell.originalIDs = originalIDs
        return cell
    }
}

/// 宏展开后的属性以字段为单位进行观察。
@MainActor @Observable
public final class ModelRecord {
    public nonisolated let id: String
    let schema: ModelSchema
    let scope: RowScope
    weak var database: Database?
    var state = ModelState.available
    var syncState: ModelSyncState
    @ObservationIgnored var cells: [String: ModelCell]
    @ObservationIgnored var editable = false
    @ObservationIgnored var lease: (() -> Void)?

    init(id: String, database: Database?, schema: ModelSchema, scope: RowScope) {
        self.id = id
        self.database = database
        self.schema = schema
        self.scope = scope
        syncState = scope.storage == .synced ? .synced : .localOnly
        cells = Dictionary(uniqueKeysWithValues: schema.fields.map { ($0.name, ModelCell()) })
    }
    deinit { lease?() }

    var valid: Bool { database?.scope == scope && database?.closed == false }
    func check() throws {
        guard valid else { throw PebbleError.accountMismatch }
        guard state == .available else { throw ModelError.invalidated }
    }
    func copy() -> ModelRecord {
        let record = ModelRecord(id: id, database: database, schema: schema, scope: scope)
        record.cells = cells.mapValues { $0.copy() }
        return record
    }
    var raw: [String: Value] { cells.compactMapValues(\.raw) }

    /// 供模型宏按属性的声明类型读取值。
    public func value<T>(_ name: String, as: T.Type) -> T {
        // 实例仅在所有必需字段完成解码后交给调用者。
        cells[name]!.decoded as! T
    }

    /// 返回已保存的关联或附件 ID。
    public func ids(_ name: String) -> [String] {
        switch cells[name]?.raw {
        case .string(let id) where !id.isEmpty: return [id]
        case .array(let ids): return ids.compactMap(\.string)
        default: return []
        }
    }

    /// 获取已加载的单关联对象。
    public func one<T: PebbleEntity>(_ name: String, as: T.Type) -> T? {
        cells[name]?.links?.first as? T
    }
    /// 获取已加载的多关联对象。
    public func many<T: PebbleEntity>(_ name: String, as: T.Type) -> [T] {
        cells[name]?.links as? [T] ?? []
    }
    /// 根据正向字段创建反向查询。
    public func backlink<T: PebbleEntity, V>(_ path: KeyPath<T, V>) -> Backlink<T> {
        Backlink(record: self, field: T.modelSchema.column(path))
    }

    func relationState(_ name: String) -> RelationState {
        if cells[name]?.loading == true { return .loading }
        let count = ids(name).count
        guard count > 0 else { return .empty }
        guard let loaded = cells[name]?.links else { return .unloaded }
        if loaded.isEmpty { return .unavailable }
        return loaded.count == count ? .loaded : .partial
    }

    /// 供宏编码草稿属性，并保留验证错误。
    public func put<V: Encodable>(_ name: String, _ item: V) {
        guard editable, let cell = cells[name] else { return }
        cell.decoded = item as Any
        do {
            cell.raw = try ModelCodec.encode(item, local: scope.storage != .synced)
            cell.error = nil
        } catch { cell.error = error.localizedDescription }
    }

    /// 供宏更新草稿中的单关联。
    public func setOne<T: PebbleEntity>(_ name: String, _ item: T?) {
        setLinks(name, item.map { [$0] } ?? [], many: false)
    }
    /// 供宏更新草稿中的多关联。
    public func setMany<T: PebbleEntity>(_ name: String, _ items: [T]) {
        setLinks(name, items, many: true)
    }
    func setLinks(_ name: String, _ items: [any PebbleEntity], many: Bool, replace: Bool = false) {
        guard editable, let cell = cells[name] else { return }
        cell.mergeRelation = false
        let old = ids(name)
        let visible = Set((cell.links ?? []).map { $0.id })
        let invalid = items.contains { $0._record.scope != scope || $0._record.database !== database || !$0.isValid }
        cell.error = invalid ? "关联对象属于其他数据库或账号" : nil
        var next = items.map { $0.id }
        if many && !replace {
            // 部分加载的数组只替换可见成员，按原始位置保留未下发的关联。
            for (index, id) in old.enumerated() where !visible.contains(id) && !next.contains(id) {
                next.insert(id, at: min(index, next.count))
            }
        }
        var seen = Set<String>()
        next = next.filter { seen.insert($0).inserted }
        cell.links = items
        cell.raw = many ? .array(next.map(Value.string)) : next.first.map(Value.string) ?? .null
    }

    func apply(_ other: ModelRecord) {
        for (name, cell) in cells {
            guard let incoming = other.cells[name] else { continue }
            if incoming.raw == cell.raw {
                if cell.stored != incoming.stored { cell.stored = incoming.stored }
                continue
            }
            cell.raw = incoming.raw
            cell.stored = incoming.stored
            cell.originalIDs = incoming.originalIDs
            cell.decoded = incoming.decoded
            cell.error = nil
            cell.links = incoming.links
        }
        if state != .available { state = .available }
    }

    func read(_ row: Row) throws {
        for (offset, field) in schema.fields.enumerated() {
            let name = field.name
            // 通常按模型顺序读取，迁移后 SQLite 物理列顺序可能变化。
            let index = offset + 1
            let valueAtColumn = index < row.columns.count && row.columns[index] == name ? row.values[index] : row[name]
            guard let cell = cells[name], let stored = valueAtColumn else {
                throw ModelError.schemaMismatch("\(schema.table).\(name)")
            }
            var value = try stored.modelValue(kind: field.kind)
            cell.stored = try stored.modelValue(kind: .text)
            if field.kind == .date || field.kind == .relation || field.kind == .file {
                if value == .string("") { value = .null }
            }
            cell.raw = value
            do {
                if field.kind.file {
                    cell.originalIDs = ids(name)
                    let files = ids(name).map { PebbleFile(id: $0, record: self) }
                    if field.kind == .file { cell.decoded = files.first as Any } else { cell.decoded = files }
                } else if let decode = field.decode {
                    cell.decoded = try decode(value)
                }
            } catch {
                throw ModelError.schemaMismatch("\(schema.table).\(name)（\(id)）")
            }
        }
    }
}

extension DatabaseValue {
    func modelValue(kind: ModelKind) throws -> Value {
        switch self {
        case .null: return .null
        case .integer(let value): return kind == .bool ? .bool(value != 0) : .integer(value)
        case .real(let value): return .number(value)
        case .text(let text) where kind.json:
            return try JSONDecoder().decode(Value.self, from: Data(text.utf8))
        case .text(let text): return .string(text)
        case .blob(let data): return .string(data.base64EncodedString())
        }
    }
}

/// 可编辑的独立字段副本。每次成功提交后更新编辑基线。
@MainActor
open class ModelDraft<M: PebbleEntity>: Observable {
    public let _record: ModelRecord
    var baseline: ModelRecord
    public private(set) var isNew: Bool
    public var id: String { _record.id }
    public var changedFields: [String] {
        _record.schema.fields.filter {
            $0.writable
                && (_record.cells[$0.name]?.raw != baseline.cells[$0.name]?.raw || _record.cells[$0.name]?.error != nil)
        }.map(\.name)
    }
    public var hasChanges: Bool { isNew || !changedFields.isEmpty }
    public var validationErrors: [FieldIssue] { issues(index: 0) }
    var busy = false

    public required init(record: ModelRecord, new: Bool) {
        self._record = record.copy()
        self._record.editable = true
        self.baseline = record.copy()
        self.isNew = new
    }
    public convenience init(newIn database: Database) throws {
        try database.validate(M.self, scope: database.scope)
        let record = ModelRecord(
            id: try modelRecordId(), database: database, schema: M.modelSchema, scope: database.scope)
        self.init(record: record, new: true)
    }

    /// 从已保存的模型或新对象草稿建立单关联，支持同一事务内的新建对象。
    public func link<T: PebbleEntity>(_ path: KeyPath<M, T?>, to draft: ModelDraft<T>) throws {
        guard let field = M.modelSchema.column(path), field.target == T.self, field.writable else {
            throw ModelError.invalidQuery("需要可写的关联字段")
        }
        _record.setOne(field.name, T(_record: draft._record))
    }
    /// 追加多关联。服务端按 ID 合并其他设备同期追加的对象。
    public func append<T: PebbleEntity>(_ path: KeyPath<M, [T]>, _ item: T) throws {
        try changeLink(path, item, adding: true)
    }
    /// 移除一个关联对象，保留其余成员和原始顺序。
    public func remove<T: PebbleEntity>(_ path: KeyPath<M, [T]>, _ item: T) throws {
        try changeLink(path, item, adding: false)
    }
    private func changeLink<T: PebbleEntity>(_ path: KeyPath<M, [T]>, _ item: T, adding: Bool) throws {
        try _record.check()
        guard let field = M.modelSchema.column(path), field.kind == .relationArray, field.writable,
            let cell = _record.cells[field.name]
        else { throw ModelError.invalidQuery("需要可写的多关联字段") }
        guard item.isValid, item._record.database === _record.database else { throw ModelError.invalidated }
        var ids = _record.ids(field.name)
        guard ids.contains(item.id) != adding else { return }
        let merge = cell.mergeRelation || cell.raw == baseline.cells[field.name]?.raw
        if adding {
            ids.append(item.id)
            cell.links = (cell.links ?? []) + [item]
        } else {
            ids.removeAll { $0 == item.id }
            cell.links?.removeAll { $0.id == item.id }
        }
        cell.raw = .array(ids.map(Value.string))
        cell.mergeRelation = merge
    }
    /// 用指定记录完整覆盖多关联，包括未加载的 ID。
    public func replace<T: PebbleEntity>(_ path: KeyPath<M, [T]>, with items: [T]) throws {
        guard let field = M.modelSchema.column(path), field.target == T.self, field.writable else {
            throw ModelError.invalidQuery("需要可写的关联字段")
        }
        _record.setLinks(field.name, items, many: true, replace: true)
    }
    /// 丢弃未提交的修改。
    public func reset() {
        guard !busy else { return }
        for (key, cell) in baseline.cells {
            let target = _record.cells[key]
            target?.decoded = cell.decoded
            target?.raw = cell.raw
            target?.stored = cell.stored
            target?.mergeRelation = false
            target?.links = cell.links
            target?.error = cell.error
            target?.originalIDs = cell.originalIDs
        }
    }
    /// 记录新建草稿的初始值，供 reset 使用。
    public func _finishCreation() { baseline = _record.copy() }
    func committed(_ record: ModelRecord, submitted: ModelRecord) {
        for (name, cell) in _record.cells where cell.raw == submitted.cells[name]?.raw {
            cell.raw = record.cells[name]?.raw
            cell.stored = record.cells[name]?.stored
            cell.mergeRelation = false
            cell.decoded = record.cells[name]?.decoded
            cell.originalIDs = record.cells[name]?.originalIDs ?? []
            cell.links = record.cells[name]?.links
        }
        baseline = record.copy()
        isNew = false
    }
    /// 校验所有已编辑字段并返回定位信息。
    public func validate() throws {
        try _record.check()
        let errors = validationErrors
        if !errors.isEmpty { throw ModelError.validationFailed(errors) }
    }
    func issues(index: Int) -> [FieldIssue] {
        var errors: [FieldIssue] = []
        let changed = Set(changedFields)
        for field in _record.schema.fields where field.writable && (isNew || changed.contains(field.name)) {
            let cell = _record.cells[field.name]
            let raw = cell?.raw ?? .null
            func issue(_ code: String, _ message: String) {
                errors.append(
                    .init(
                        model: M.tableName, recordID: id, index: index, field: field.name, code: code, message: message)
                )
            }
            if let error = cell?.error {
                issue("INVALID_VALUE", error)
                continue
            }
            if field.required && (raw == .null || raw == .string("") || raw == .array([])) {
                issue("REQUIRED", "不能为空")
                continue
            }
            if field.required && _record.scope.storage == .synced {
                if field.kind == .bool && raw == .bool(false) {
                    issue("REQUIRED", "必须为 true")
                    continue
                }
                if [.integer, .number].contains(field.kind) && (raw == .integer(0) || raw == .number(0)) {
                    issue("REQUIRED", "不能为零")
                    continue
                }
            }
            if raw == .null { continue }
            var size: Double?
            var codes = [raw]
            switch raw {
            case .integer(let x): size = Double(x)
            case .number(let x): size = x
            case .string(let text):
                size = field.kind == .relation || field.kind == .file ? 1 : Double(text.unicodeScalars.count)
            case .array(let items):
                size = Double(items.count)
                codes = items
            case .attachments(let inputs, let append):
                size = Double(inputs.count + (append ? cell?.originalIDs.count ?? 0 : 0))
            default: break
            }
            if let size {
                if let min = field.min, size < min { issue("MIN", "小于下限 \(min)") }
                if let max = field.max, size > max { issue("MAX", "超过上限 \(max)") }
                if field.integerOnly && (abs(size) > 9_007_199_254_740_991 || size.rounded() != size) {
                    issue("INTEGER", "超出可精确表示的整数范围")
                }
            }
            if !field.choices.isEmpty && codes.contains(where: { !field.choices.contains($0) }) {
                issue("INVALID_ENUM", "选择值不在可用选项中")
            }
        }
        return errors
    }
}

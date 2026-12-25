import Foundation
import SwiftCompilerPlugin
import SwiftSyntax
import SwiftSyntaxBuilder
import SwiftSyntaxMacros

@main
struct PebblePlugin: CompilerPlugin {
    let providingMacros: [Macro.Type] = [ModelMacro.self, PropertyMacro.self, MarkerMacro.self]
}

struct MarkerMacro: PeerMacro {
    static func expansion(
        of node: AttributeSyntax, providingPeersOf declaration: some DeclSyntaxProtocol,
        in context: some MacroExpansionContext
    ) throws -> [DeclSyntax] { [] }
}

extension AttributeSyntax {
    fileprivate func argument(_ label: String? = nil) -> String? {
        guard case .argumentList(let args) = arguments else { return nil }
        return args.first { $0.label?.text == label }?.expression.trimmedDescription
    }
}

private struct Column {
    let name: String
    let type: String
    let attributes: [String: AttributeSyntax]
    let initial: String?

    init?(_ declaration: some DeclSyntaxProtocol) {
        guard let variable = declaration.as(VariableDeclSyntax.self),
            !variable.modifiers.contains(where: { ["static", "class"].contains($0.name.text) }),
            let binding = variable.bindings.first,
            binding.accessorBlock == nil,
            let identifier = binding.pattern.as(IdentifierPatternSyntax.self),
            let annotation = binding.typeAnnotation
        else { return nil }
        var attrs: [String: AttributeSyntax] = [:]
        for element in variable.attributes {
            if let attr = element.as(AttributeSyntax.self) {
                attrs[attr.attributeName.trimmedDescription] = attr
            }
        }
        guard attrs["Transient"] == nil else { return nil }
        name = identifier.identifier.trimmedDescription
        type = annotation.type.trimmedDescription
        initial = binding.initializer?.value.trimmedDescription
        attributes = attrs
    }

    var optional: Bool { type.hasSuffix("?") }
    var scalar: String { optional ? String(type.dropLast()) : type }
    var many: Bool { scalar.hasPrefix("[") && scalar.hasSuffix("]") }
    var item: String {
        if relation && scalar.hasPrefix("ToOne<") { return String(scalar.dropFirst(6).dropLast()) }
        return many ? String(scalar.dropFirst().dropLast()) : scalar
    }
    var relation: Bool { attributes["Relation"] != nil }
    var file: Bool { attributes["File"] != nil }
    var back: String? { attributes["Backlink"]?.argument() }
    var through: String? { attributes["Through"]?.argument() }
    var isCollection: Bool { back != nil || through != nil }
    var countField: String { (attributes["Backlink"] ?? attributes["Through"])?.argument("count") ?? "nil" }
    func route(_ model: String) -> String {
        let path = "\\\(model).\(name)"
        if let back { return ".inverse(\(path), name: \(key), via: \(back), count: \(countField))" }
        let target = attributes["Through"]?.argument("target") ?? "nil"
        return ".through(\(path), name: \(key), via: \(through!), target: \(target), count: \(countField))"
    }
    var readOnly: Bool {
        attributes["UpdatedAt"] != nil || attributes["CreatedAt"] != nil || attributes["ReadOnly"] != nil
    }
    var key: String {
        for marker in ["Field", "Relation", "File", "JSON", "CreatedAt", "UpdatedAt"] {
            if let field = attributes[marker]?.argument() { return field }
        }
        if attributes["CreatedAt"] != nil { return "\"created\"" }
        if attributes["UpdatedAt"] != nil { return "\"updated\"" }
        return "\"\(name.replacingOccurrences(of:"\u{60}",with:""))\""
    }
    var kind: String {
        if relation { return "relation" }
        if file { return many ? "fileArray" : "file" }
        if attributes["JSON"] != nil { return "json" }
        if let kind = attributes["Field"]?.argument("kind") { return String(kind.dropFirst()) }
        switch scalar {
        case "String", "URL": return "text"
        case "Int", "Int64", "Int32": return "integer"
        case "Double", "Float": return "number"
        case "Bool": return "bool"
        case "Date": return "date"
        case "GeoPoint": return "geo"
        case "Data": return "blob"
        default: return "json"
        }
    }
    var fallback: String? {
        if let initial { return initial }
        if optional { return "nil" }
        if many { return "[]" }
        return nil
    }

    func descriptor(_ model: String) -> String {
        let required = attributes["Field"]?.argument("required") ?? "false"
        let params =
            "\\\(model).\(name), name: \(key), kind: .\(kind), required: \(required), writable: \(!readOnly), indexed: \(attributes["Index"] != nil)"

        let options = ["min", "max", "fieldID", "integerOnly", "choices", "deleteRule"].compactMap { (label: String) in
            (attributes["Field"]?.argument(label)).map { ", \(label): \($0)" }
        }.joined()
        if relation { return ".link(\(params), to: \(item).self\(options))" }
        if file { return ".attachment(\(params)\(options))" }
        return ".column(\(params), optional: \(optional)\(options))"
    }
    var read: String {
        if isCollection { return "_record.collection(Self.self, name: \(key))" }
        if relation { return "_record.reference(\(key), as: \(item).self)" }
        return "_record.value(\(key), as: \(type).self)"
    }
    var ids: String { (many && name.hasSuffix("s") ? String(name.dropLast()) : name) + (many ? "IDs" : "ID") }
}

struct PropertyMacro: AccessorMacro {
    static func expansion(
        of node: AttributeSyntax, providingAccessorsOf declaration: some DeclSyntaxProtocol,
        in context: some MacroExpansionContext
    ) throws -> [AccessorDeclSyntax] {
        guard let column = Column(declaration) else { return [] }
        return ["get { \(raw: column.read) }"]
    }
}

struct ModelMacro: MemberMacro, MemberAttributeMacro, ExtensionMacro {
    static func expansion(
        of node: AttributeSyntax, attachedTo declaration: some DeclGroupSyntax,
        providingAttributesFor member: some DeclSyntaxProtocol,
        in context: some MacroExpansionContext
    ) throws -> [AttributeSyntax] {
        guard Column(member) != nil else { return [] }
        return ["@MainActor", "@_PebbleStored"]
    }

    static func expansion(
        of node: AttributeSyntax, attachedTo declaration: some DeclGroupSyntax,
        providingExtensionsOf type: some TypeSyntaxProtocol, conformingTo protocols: [TypeSyntax],
        in context: some MacroExpansionContext
    ) throws -> [ExtensionDeclSyntax] {
        [try ExtensionDeclSyntax("extension \(type): PebbleEntity {}")]
    }

    static func expansion(
        of node: AttributeSyntax, providingMembersOf declaration: some DeclGroupSyntax,
        conformingTo protocols: [TypeSyntax], in context: some MacroExpansionContext
    ) throws -> [DeclSyntax] {
        guard let cls = declaration.as(ClassDeclSyntax.self),
            cls.modifiers.contains(where: { $0.name.text == "final" }),
            let table = node.argument()
        else { throw MacroExpansionErrorMessage("请在 final class 上声明 @PebbleModel(\"表名\")") }
        for member in cls.memberBlock.members {
            guard let variable = member.decl.as(VariableDeclSyntax.self),
                !variable.modifiers.contains(where: { ["static", "class"].contains($0.name.text) }),
                variable.bindings.first?.accessorBlock == nil,
                !variable.attributes.contains(where: {
                    $0.as(AttributeSyntax.self)?.attributeName.trimmedDescription == "Transient"
                })
            else { continue }
            guard variable.bindingSpecifier.text == "var", variable.bindings.count == 1,
                let column = Column(variable)
            else {
                throw MacroExpansionErrorMessage("每个持久化属性须单独声明为 var 并指定类型，临时属性请使用 @Transient")
            }
            if column.relation && (!column.type.hasPrefix("ToOne<") || !column.type.hasSuffix(">") || column.initial != nil) {
                throw MacroExpansionErrorMessage("\(column.name) 请声明为 ToOne<T>，多关联请用 @Backlink 或 @Through")
            }
            if column.isCollection && (!column.type.hasPrefix("ToMany<") || !column.type.hasSuffix(">") || column.initial != nil) {
                throw MacroExpansionErrorMessage("\(column.name) 请声明为 ToMany<T>")
            }
            if column.file && column.many == column.optional {
                throw MacroExpansionErrorMessage("\(column.name) 请使用可选单值或非可选数组声明")
            }
            if column.name == "id" { throw MacroExpansionErrorMessage("id 已由 @PebbleModel 自动生成") }
        }
        let model = cls.name.text
        let properties = cls.memberBlock.members.compactMap { Column($0.decl) }
        let columns = properties.filter { !$0.isCollection }
        let routes = properties.filter(\.isCollection).map { $0.route(model) }.joined(separator: ",\n")
        let access = cls.modifiers.contains(where: { $0.name.text == "public" }) ? "public " : ""
        var body: [DeclSyntax] = []
        func member(_ source: String) { body.append(DeclSyntax(stringLiteral: source)) }
        member("\(access)let _record: ModelRecord")
        member("\(access)nonisolated let id: String")
        member("\(access)init(_record: ModelRecord) { self._record = _record; self.id = _record.id }")
        member("\(access)static let tableName = \(table)")
        let descriptors = columns.map { $0.descriptor(model) }.joined(separator: ",\n")
        let indexes = node.argument("indexes") ?? "[]"
        member(
            "@MainActor \(access)static let modelSchema = ModelSchema(table: \(table), fields: [\(descriptors)], indexes: \(indexes), collections: [\(routes)])"
        )
        var fields = "\(access)let id = QueryField<String>(\"id\")\n"
        var edits = ""
        var snapshot = "\(access)let id: String\n"
        var copy = "self.id = record.id\n"
        var args: [String] = []
        var assign = ""
        for c in columns {
            let type = c.relation ? "RelationField<\(c.item)>" : "QueryField<\(c.scalar)>"
            fields += "\(access)let \(c.name) = \(type)(\(c.key))\n"
            if c.relation || c.file {
                let ids = c.many ? "record.ids(\(c.key))" : "record.ids(\(c.key)).first"
                let idType = c.many ? "[String]" : "String?"
                if c.file { member("@MainActor \(access)var \(c.ids): \(idType) { _\(ids) }") }
                snapshot += "\(access)let \(c.ids): \(idType)\n"
                copy += "self.\(c.ids) = \(ids)\n"
            } else {
                snapshot += "\(access)let \(c.name): \(c.type)\n"
                copy += "self.\(c.name) = record.value(\(c.key), as: \(c.type).self)\n"
            }
            if c.readOnly { continue }
            let method = c.relation ? "setOne" : (c.file ? "setFiles" : "put")
            let draftType = c.relation ? "\(c.item)?" : c.type
            let draftRead = c.relation ? "_record.one(\(c.key), as: \(c.item).self)" : c.read
            edits += """
                \(access)var \(c.name): \(draftType) {
                    get { \(draftRead) }
                    set { _record.\(method)(\(c.key), newValue) }
                }

                """
            let defaultValue = c.relation ? " = nil" : (c.fallback.map { " = \($0)" } ?? "")
            args.append(", \(c.name): \(draftType)\(defaultValue)")
            assign += "_pebbleDraft.\(c.name) = \(c.name)\n"
        }
        member("\(access)struct Fields: Sendable { \(fields) \(access)init() {} }")
        member("\(access)static let fields = Fields()")
        member("@MainActor \(access)final class Draft: ModelDraft<\(model)> { \(edits) }")
        member(
            "\(access)struct Snapshot: Sendable { \(snapshot) @MainActor \(access)init(_ record: ModelRecord) { \(copy) } }"
        )
        member("@MainActor \(access)static func _snapshot(_ record: ModelRecord) -> Snapshot { Snapshot(record) }")
        member(
            """
            /// 在指定数据库内新建独立草稿并分配正式 ID。调用 save 后持久化。
            @MainActor \(access)static func new(in _pebbleDatabase: Database\(args.joined())) throws -> Draft {
                let _pebbleDraft = try Draft(newIn: _pebbleDatabase)
                \(assign)
                _pebbleDraft._finishCreation()
                return _pebbleDraft
            }
            """)
        return body
    }
}

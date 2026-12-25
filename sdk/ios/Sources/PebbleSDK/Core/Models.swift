import Foundation

/// 服务端环境。调试构建默认为开发环境，发行构建默认为生产环境。
public enum PebbleEnvironment: String, Codable, Sendable {
    case development
    case production

    public static var current: PebbleEnvironment {
        #if DEBUG
        .development
        #else
        .production
        #endif
    }
}

public enum Value: Codable, Sendable, Equatable {
    case string(String), integer(Int64), number(Double), bool(Bool), null
    case array([Value]), object([String: Value])
    case attachments([FileInput], append: Bool)
    /// 将 JSON 文档编码为 SQLite TEXT。SQLite 空值与 JSON 文档 null 分别表示。
    public static func sqliteJSON(_ document: Value) throws -> Value {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        return .string(String(decoding: try encoder.encode(document), as: UTF8.self))
    }

    public init(from decoder: Decoder) throws {
        if var sequence = try? decoder.unkeyedContainer() {
            var elements: [Value] = []
            elements.reserveCapacity(sequence.count ?? 0)
            while !sequence.isAtEnd {
                elements.append(try sequence.decode(Value.self))
            }
            self = .array(elements)
            return
        }
        let scalar = try decoder.singleValueContainer()
        if scalar.decodeNil() {
            self = .null
            return
        }
        let decoders: [() -> Value?] = [
            { (try? scalar.decode(Bool.self)).map(Self.bool) },
            { (try? scalar.decode(Int64.self)).map(Self.integer) },
            { (try? scalar.decode(Double.self)).map(Self.number) },
            { (try? scalar.decode(String.self)).map(Self.string) }
        ]
        if let value = decoders.lazy.compactMap({ $0() }).first {
            self = value
        } else {
            self = .object(try scalar.decode([String: Value].self))
        }
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        switch self {
        case .null: try c.encodeNil()
        case .string(let x): try c.encode(x)
        case .integer(let x): try c.encode(x)
        case .number(let x): try c.encode(x)
        case .bool(let x): try c.encode(x)
        case .array(let x): try c.encode(x)
        case .object(let x): try c.encode(x)
        case .attachments: throw PebbleError.invalidArgument("文件只能写入同步库的文件字段")
        }
    }
}

public struct DatabaseSubscription: Codable, Sendable, Equatable {
    public let stream: String
    public let parameters: [String: Value]?
    public let priority: Int?

    /// 创建同步流订阅并传入可选参数和优先级。
    public init(stream: String, parameters: [String: Value]? = nil, priority: Int? = nil) {
        self.stream = stream
        self.parameters = parameters
        self.priority = priority
    }

    enum CodingKeys: String, CodingKey {
        case stream, parameters
        case priority = "override_priority"
    }
}

extension Value: ExpressibleByStringLiteral, ExpressibleByIntegerLiteral,
    ExpressibleByFloatLiteral, ExpressibleByBooleanLiteral, ExpressibleByArrayLiteral,
    ExpressibleByDictionaryLiteral, ExpressibleByNilLiteral {
    public init(stringLiteral value: String) { self = .string(value) }
    public init(integerLiteral value: Int64) { self = .integer(value) }
    public init(floatLiteral value: Double) { self = .number(value) }
    public init(booleanLiteral value: Bool) { self = .bool(value) }
    public init(arrayLiteral elements: Value...) { self = .array(elements) }
    public init(dictionaryLiteral elements: (String, Value)...) {
        self = .object(Dictionary(elements, uniquingKeysWith: { _, new in new }))
    }
    public init(nilLiteral: ()) { self = .null }
    /// 读取 JSON 对象的属性。
    public subscript(_ key: String) -> Value? {
        guard case .object(let fields) = self else { return nil }
        return fields[key]
    }
    /// 读取文本，其他类型返回 nil。
    public var string: String? {
        guard case .string(let value) = self else { return nil }
        return value
    }
}

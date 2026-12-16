import PebbleSDK

enum TodoSchema {
    static let streams = ["todos", "tags"]
    static let schema: [String: JSONValue] = [
        "tables": .array([
            table("todos", columns: ["title", "note", "status", "completed_at", "created", "tag_ids"]),
            table("tags", columns: ["name", "color"]),
        ])
    ]

    private static func table(_ name: String, columns: [String]) -> JSONValue {
        .object([
            "name": .string(name),
            "ignore_empty_update": .bool(true),
            "columns": .array(columns.map { .object(["name": .string($0), "type": .string("text")]) }),
        ])
    }
}


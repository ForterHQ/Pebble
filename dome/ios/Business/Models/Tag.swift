import GRDB

struct Tag: Identifiable, Equatable, Sendable, FetchableRecord, TableRecord {
    static let databaseTableName = "tags"
    let id: String
    var name: String
    var color: String

    init(row: Row) throws {
        id = try row.decode(forColumn: "id")
        name = (try row.decode(forColumn: "name") as String?) ?? ""
        color = (try row.decode(forColumn: "color") as String?) ?? "blue"
    }
}

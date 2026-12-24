import PebbleRustDatabase

struct Tag: Identifiable, Equatable, Sendable {
    static let databaseTableName = "tags"
    let id: String
    var name: String
    var color: String

    init(_ value: PebbleRustDatabase.Tag) {
        id = value.id
        name = value.name
        color = value.color
    }
}

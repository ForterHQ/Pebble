import Foundation

/// Read for each request so changes to the app's language/region take effect.
/// Apps with an in-app language picker can supply this context to AuthClient.
public struct NotificationLanguage: Sendable {
    public let languages: [String]
    public let region: String

    public init(languages: [String], region: String) {
        self.languages = languages
        self.region = region
    }

    public static var current: NotificationLanguage {
        NotificationLanguage(languages: Locale.preferredLanguages, region: Locale.current.region?.identifier ?? "")
    }

    public var locale: String { languages.first ?? "" }

    public var acceptLanguage: String {
        languages.prefix(10).enumerated().map { index, language in
            index == 0 ? language : "\(language);q=0.\(10-index)"
        }.joined(separator: ", ")
    }
}

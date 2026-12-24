import Foundation

/// 用于验证码与认证通知的语言和区域。支持应用内的语言设置。
public struct NotificationLanguage: Sendable {
    public let languages: [String]
    public let region: String

    /// 使用应用的语言优先顺序和地区标识创建通知设置。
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

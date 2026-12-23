import SwiftUI

enum Palette {
    static let ink = Color.primary
    static let accent = Color(red: 0.27, green: 0.39, blue: 0.34)
    static let surface = Color(uiColor: .secondarySystemGroupedBackground)
    static let background = Color(uiColor: .systemGroupedBackground)
    static func tag(_ name: String) -> Color {
        if name.count == 7, name.hasPrefix("#"), let rgb = UInt32(name.dropFirst(), radix: 16) {
            return Color(red: Double(rgb >> 16) / 255, green: Double((rgb >> 8) & 255) / 255, blue: Double(rgb & 255) / 255)
        }
        switch name {
        case "green": return .green
        case "orange": return .orange
        case "pink": return .pink
        case "purple": return .purple
        case "red": return .red
        default: return .blue
        }
    }
    static let colors = ["blue", "green", "orange", "pink", "purple", "red"]
    static func colorName(_ name: String) -> String {
        switch name {
        case "green": "绿色"
        case "orange": "橙色"
        case "pink": "粉色"
        case "purple": "紫色"
        case "red": "红色"
        default: "蓝色"
        }
    }
}


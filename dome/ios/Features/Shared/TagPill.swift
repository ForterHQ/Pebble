import SwiftUI

struct TagPill: View {
    let tag: Tag
    var body: some View {
        HStack(spacing: 4) { Circle().fill(Palette.tag(tag.color)).frame(width: 6, height: 6); Text(tag.name) }
            .font(.caption2.weight(.medium)).foregroundStyle(Palette.tag(tag.color))
            .padding(.horizontal, 8).padding(.vertical, 5)
            .background(Palette.tag(tag.color).opacity(0.10), in: Capsule())
    }
}


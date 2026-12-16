import SwiftUI

struct TagEditorSheet: View {
    @Environment(\.dismiss) private var dismiss
    let tag: Tag?
    let onSave: (String, String) async throws -> Void
    @State private var name: String
    @State private var color: String
    @State private var saving = false
    @State private var error: String?

    init(tag: Tag?, onSave: @escaping (String, String) async throws -> Void) {
        self.tag = tag; self.onSave = onSave
        _name = State(initialValue: tag?.name ?? "")
        _color = State(initialValue: tag?.color ?? "blue")
    }
    var body: some View {
        NavigationStack {
            Form {
                Section("标签名称") { TextField("例如：工作、生活", text: $name) }
                Section("颜色") {
                    HStack(spacing: 18) {
                        ForEach(Palette.colors, id: \.self) { option in
                            Button { color = option } label: {
                                ZStack { Circle().fill(Palette.tag(option)).frame(width: 32, height: 32)
                                    if color == option { Image(systemName: "checkmark").font(.caption.bold()).foregroundStyle(.white) }
                                }
                            }.buttonStyle(.plain).accessibilityLabel(Palette.colorName(option)).accessibilityAddTraits(color == option ? .isSelected : [])
                        }
                    }.padding(.vertical, 4)
                }
            }
            .navigationTitle(tag == nil ? "新建标签" : "编辑标签")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("取消") { dismiss() }.disabled(saving) }
                ToolbarItem(placement: .confirmationAction) {
                    Button("保存") { Task { await save() } }
                        .disabled(name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || saving)
                }
            }
            .alert("保存失败", isPresented: Binding(get: { error != nil }, set: { if !$0 { error = nil } })) {
                Button("好", role: .cancel) { error = nil }
            } message: { Text(error ?? "") }
        }
        .tint(Palette.accent)
        .presentationDetents([.medium, .large])
    }
    @MainActor private func save() async {
        guard !saving else { return }
        saving = true; defer { saving = false }
        do { try await onSave(name, color) } catch { self.error = error.localizedDescription }
    }
}

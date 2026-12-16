import ImageIO
import PhotosUI
import SwiftUI
import PebbleSDK

struct ProfileEditorView: View {
    @Environment(SessionModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @Bindable private var user: User
    @State private var originalID: String
    @State private var originalName: String
    @State private var originalExtra: [String: JSONValue]
    @State private var name: String
    @State private var photo: PhotosPickerItem?
    @State private var avatarJPEG: Data?
    @State private var loadingPhoto = false
    @State private var edits: [String: String] = [:]
    @State private var validationError: String?

    init(user: User) {
        _user = Bindable(wrappedValue: user)
        _originalID = State(initialValue: user.id)
        _originalName = State(initialValue: user.name)
        _originalExtra = State(initialValue: user.extra)
        _name = State(initialValue: user.name)
    }

    var body: some View {
        Form {
            Section {
                PhotosPicker(selection: $photo, matching: .images) {
                    HStack(spacing: 14) {
                        if let selectedImage = avatarJPEG.flatMap({ UIImage(data: $0) }) {
                            ProfileAvatar(image: selectedImage, size: 56)
                        } else {
                            ProfileAvatar(user: user, size: 56)
                        }
                        Text("更换头像")
                        Spacer()
                        if loadingPhoto { ProgressView() }
                    }
                    .padding(.vertical, 4)
                }
                TextField("昵称", text: $name)
                    .textContentType(.nickname)
                    .accessibilityLabel("昵称")
            }
            if !originalExtra.isEmpty {
                Section("扩展信息") {
                    ForEach(originalExtra.keys.sorted(), id: \.self) { key in
                        if let value = originalExtra[key] {
                            extraField(key, value: value)
                        }
                    }
                }
            }
            if let validationError = validationError ?? model.errorMessage {
                Section { Text(validationError).foregroundStyle(.red) }
            }
        }
        .disabled(model.working)
        .navigationTitle("个人信息")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .confirmationAction) {
                Button("保存", action: save)
                    .disabled(model.working || loadingPhoto || !hasChanges)
            }
        }
        .task(id: photo) { await loadPhoto(photo) }
        .onChange(of: user.name) { _, updatedName in
            guard name == originalName else { return }
            originalName = updatedName
            name = updatedName
        }
        .onChange(of: user.extra) { _, updatedExtra in
            guard edits.isEmpty else { return }
            originalExtra = updatedExtra
        }
    }

    @ViewBuilder
    private func extraField(_ key: String, value: JSONValue) -> some View {
        let input = binding(for: key, value: value)
        switch value {
        case .bool:
            Toggle(key, isOn: Binding(get: { input.wrappedValue == "true" }, set: { input.wrappedValue = String($0) }))
        case .integer, .number:
            LabeledContent(key) {
                TextField("输入数字", text: input)
                    .multilineTextAlignment(.trailing)
                    .autocorrectionDisabled()
                    .accessibilityLabel(key)
            }
        case .string:
            LabeledContent(key) {
                TextField("输入内容", text: input)
                    .multilineTextAlignment(.trailing)
                    .accessibilityLabel(key)
            }
        case .null, .array, .object:
            VStack(alignment: .leading, spacing: 6) {
                Text(key)
                TextField("JSON 值", text: input, axis: .vertical)
                    .font(.system(.subheadline, design: .monospaced))
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .lineLimit(1...6)
                    .accessibilityLabel(key)
            }
        }
    }

    private func binding(for key: String, value: JSONValue) -> Binding<String> {
        let baseline = text(for: value)
        return Binding {
            edits[key] ?? baseline
        } set: { updated in
            edits[key] = updated == baseline ? nil : updated
            validationError = nil
        }
    }

    private var hasChanges: Bool {
        name != originalName || avatarJPEG != nil || !edits.isEmpty
    }

    private func text(for value: JSONValue) -> String {
        if case .string(let text) = value { return text }
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        return (try? encoder.encode(value)).map { String(decoding: $0, as: UTF8.self) } ?? "null"
    }

    private func save() {
        validationError = nil
        let nickname = name.trimmingCharacters(in: .whitespacesAndNewlines)
        let updatedName = nickname == originalName ? nil : nickname
        if let updatedName, updatedName.isEmpty || updatedName.unicodeScalars.count > 255 {
            validationError = "昵称需为 1 至 255 个字符。"
            return
        }
        var extra: [String: JSONValue] = [:]
        for (key, input) in edits {
            guard let previous = originalExtra[key] else { continue }
            let updated: JSONValue
            switch previous {
            case .string:
                updated = .string(input)
            case .bool:
                updated = .bool(input == "true")
            case .integer, .number:
                let text = input.trimmingCharacters(in: .whitespacesAndNewlines)
                if let integer = Int64(text) {
                    updated = .integer(integer)
                } else if let number = Double(text), number.isFinite {
                    updated = .number(number)
                } else {
                    validationError = "\(key) 需要填写有效数字。"
                    return
                }
            case .array, .object, .null:
                guard let json = try? JSONDecoder().decode(JSONValue.self, from: Data(input.utf8)) else {
                    validationError = "\(key) 的 JSON 格式有误。"
                    return
                }
                updated = json
            }
            if updated != previous { extra[key] = updated }
        }
        guard updatedName != nil || avatarJPEG != nil || !extra.isEmpty else {
            dismiss()
            return
        }
        Task {
            if await model.saveProfile(name: updatedName, avatarJPEG: avatarJPEG, extra: extra.isEmpty ? nil : extra) {
                dismiss()
            }
        }
    }

    private func loadPhoto(_ photo: PhotosPickerItem?) async {
        guard let photo else { return }
        loadingPhoto = true
        defer { if self.photo == photo { loadingPhoto = false } }
        do {
            guard let data = try await photo.loadTransferable(type: Data.self) else { throw DemoError.message("无法读取照片。") }
            let jpeg = try await Task.detached(priority: .userInitiated) {
                guard let source = CGImageSourceCreateWithData(data as CFData, nil),
                      let thumbnail = CGImageSourceCreateThumbnailAtIndex(source, 0, [
                        kCGImageSourceCreateThumbnailFromImageAlways: true,
                        kCGImageSourceCreateThumbnailWithTransform: true,
                        kCGImageSourceThumbnailMaxPixelSize: 768
                      ] as CFDictionary),
                      let jpeg = UIImage(cgImage: thumbnail).jpegData(compressionQuality: 0.85), jpeg.count <= 1_048_576 else {
                    throw DemoError.message("无法处理头像，请选择另一张照片。")
                }
                return jpeg
            }.value
            guard !Task.isCancelled, self.photo == photo else { return }
            avatarJPEG = jpeg
            validationError = nil
        } catch {
            guard !Task.isCancelled, self.photo == photo else { return }
            validationError = error.localizedDescription
        }
    }
}

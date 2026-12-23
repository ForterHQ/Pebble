import AVFoundation
import CoreImage.CIFilterBuiltins
import SwiftUI
import VisionKit

private enum InviteCode {
    static let prefix = "withday:invite:v1:"
    static func userID(_ code: String) -> String? {
        guard code.hasPrefix(prefix) else { return nil }
        let id = String(code.dropFirst(prefix.count))
        return id.wholeMatch(of: /[A-Za-z0-9_-]{1,80}/) == nil ? nil : id
    }
}

struct PersonalInviteCode: View {
    let userID: String
    @State private var image: UIImage?
    var body: some View {
        VStack(spacing: 20) {
            if let image {
                Image(uiImage: image).interpolation(.none).resizable().scaledToFit()
                    .frame(width: 220, height: 220).padding(20)
                    .background(.white, in: RoundedRectangle(cornerRadius: 16))
                    .accessibilityLabel("个人邀请二维码")
            }
            Text("请对方在分组管理中扫码。只有你同意邀请后才会加入分组。")
                .multilineTextAlignment(.center).foregroundStyle(.secondary)
            Text(userID).font(.footnote.monospaced()).textSelection(.enabled)
            ShareLink(item: userID) { Label("分享用户 ID", systemImage: "square.and.arrow.up") }
        }
        .padding().navigationTitle("我的二维码")
        .task(id: userID) {
            let filter = CIFilter.qrCodeGenerator()
            filter.message = Data((InviteCode.prefix + userID).utf8)
            if let output = filter.outputImage, let cg = CIContext().createCGImage(output, from: output.extent) {
                image = UIImage(cgImage: cg)
            }
        }
    }
}

struct InvitationInbox: View {
    let store: TodoStore
    @State private var names: [String: String] = [:]
    @State private var busy = false
    @State private var message: String?
    @State private var error: String?

    var body: some View {
        List {
            if let error = error ?? store.error { Text(error).foregroundStyle(.red) }
            if let message { Text(message).foregroundStyle(.secondary) }
            if store.incomingInvites.isEmpty {
                ContentUnavailableView("暂无待处理邀请", systemImage: "envelope.open")
            }
            ForEach(store.incomingInvites) { item in
                Section(item.groupName) {
                    let sender = names[item.inviterID].flatMap { $0.isEmpty ? nil : $0 } ?? item.inviterID
                    Text("\(sender) 邀请你加入分组。")
                    HStack {
                        Button("拒绝", role: .destructive) { reply(item, accept: false) }.buttonStyle(.bordered)
                        Spacer()
                        Button("同意加入") { reply(item, accept: true) }.buttonStyle(.borderedProminent)
                    }.disabled(busy)
                }
            }
        }
        .navigationTitle("分组邀请")
        .task(id: store.incomingInvites.map(\.inviterID)) { names = await store.names(store.incomingInvites.map(\.inviterID)) }
    }

    private func reply(_ item: WorkspaceInvite, accept: Bool) {
        guard !busy else { return }
        busy = true
        Task {
            defer { busy = false }
            error = nil
            message = nil
            do {
                try await store.respond(item.id, accept ? "accepted" : "declined")
                message = accept ? "已提交同意。同步成功后，分组会自动出现在列表里。" : "已提交拒绝，等待同步。"
            } catch { self.error = error.localizedDescription }
        }
    }
}

struct InviteScannerSheet: View {
    @Environment(\.dismiss) private var dismiss
    @State private var enabled = false
    @State private var error: String?
    let onScan: (String) -> Void

    var body: some View {
        NavigationStack {
            Group {
                if enabled {
                    InviteScanner(onScan: onScan) { message, fatal in
                        error = message
                        if fatal { enabled = false }
                    }.overlay(alignment: .bottom) {
                        Text(error ?? "将对方的 WithDay 二维码放入画面").padding(12).background(.regularMaterial, in: Capsule()).padding()
                    }
                } else if let error {
                    ContentUnavailableView("无法扫码", systemImage: "qrcode.viewfinder", description: Text(error))
                } else { ProgressView() }
            }
            .navigationTitle("扫描用户二维码").navigationBarTitleDisplayMode(.inline)
            .toolbar { ToolbarItem(placement: .cancellationAction) { Button("关闭") { dismiss() } } }
        }
        .task {
            guard DataScannerViewController.isSupported else { error = "此设备不支持扫码，请改用用户 ID。"; return }
            guard await AVCaptureDevice.requestAccess(for: .video), DataScannerViewController.isAvailable else {
                error = "请在系统设置中允许相机访问，或改用用户 ID。"; return
            }
            enabled = true
        }
    }
}

private struct InviteScanner: UIViewControllerRepresentable {
    let onScan: (String) -> Void
    let onError: (String, Bool) -> Void

    func makeCoordinator() -> Coordinator { Coordinator(self) }
    func makeUIViewController(context: Context) -> DataScannerViewController {
        let controller = DataScannerViewController(recognizedDataTypes: [.barcode(symbologies: [.qr])])
        controller.delegate = context.coordinator
        Task { @MainActor [weak controller] in
            do { try controller?.startScanning() }
            catch { onError("相机启动失败，请改用用户 ID。", true) }
        }
        return controller
    }
    func updateUIViewController(_ controller: DataScannerViewController, context: Context) { context.coordinator.view = self }
    static func dismantleUIViewController(_ controller: DataScannerViewController, coordinator: Coordinator) { controller.stopScanning() }

    @MainActor final class Coordinator: NSObject, DataScannerViewControllerDelegate {
        var view: InviteScanner
        private var finished = false
        init(_ view: InviteScanner) { self.view = view }
        func dataScanner(_ scanner: DataScannerViewController, didAdd addedItems: [RecognizedItem], allItems: [RecognizedItem]) {
            guard !finished else { return }
            for item in addedItems {
                if case .barcode(let barcode) = item, let text = barcode.payloadStringValue, let id = InviteCode.userID(text) {
                    finished = true
                    scanner.stopScanning()
                    view.onScan(id)
                    return
                }
            }
            view.onError("这不是 WithDay 用户二维码。", false)
        }
        func dataScanner(_ scanner: DataScannerViewController, becameUnavailableWithError error: DataScannerViewController.ScanningUnavailable) {
            view.onError("相机不可用，请改用用户 ID。", true)
        }
    }
}

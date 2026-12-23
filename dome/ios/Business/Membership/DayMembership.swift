import Observation
import StoreKit
import SwiftUI

@MainActor
@Observable
final class DayMembership {
    private(set) var products: [Product] = []
    private(set) var active = false
    private(set) var busy = false
    var message: String?
    private let ids = Bundle.main.object(forInfoDictionaryKey: "WithDaySubscriptionProducts") as? String ?? ""
    private var productIDs: Set<String> {
        Set(ids.split(separator: ",").map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }.filter { !$0.isEmpty })
    }
    var configured: Bool { !productIDs.isEmpty }

    func observe() async {
        await refresh()
        for await result in Transaction.updates {
            guard !Task.isCancelled else { break }
            if case .verified(let transaction) = result, productIDs.contains(transaction.productID) {
                await refresh()
                await transaction.finish()
            }
        }
    }

    func refresh() async {
        let now = Date.now
        var entitled = false
        for await result in Transaction.currentEntitlements {
            if case .verified(let transaction) = result, productIDs.contains(transaction.productID),
               transaction.revocationDate == nil, !transaction.isUpgraded,
               transaction.expirationDate.map({ $0 > now }) ?? true {
                entitled = true
            }
        }
        active = entitled
    }

    func load() async {
        guard configured, !busy else { return }
        await run {
            products = try await Product.products(for: productIDs).sorted { $0.price < $1.price }
            await refresh()
        }
    }

    func purchase(_ product: Product) async {
        await run {
            switch try await product.purchase() {
            case .success(.verified(let transaction)):
                await refresh()
                await transaction.finish()
                message = "购买已完成。"
            case .success(.unverified): message = "无法验证购买，未启用权益。"
            case .pending: message = "购买正在等待批准。"
            case .userCancelled: break
            @unknown default: message = "暂时无法确认购买状态。"
            }
        }
    }

    func restore() async {
        await run {
            try await AppStore.sync()
            await refresh()
            message = active ? "已恢复会员权益。" : "没有可恢复的有效订阅。"
        }
    }

    private func run(_ action: () async throws -> Void) async {
        guard !busy else { return }
        busy = true
        defer { busy = false }
        do { try await action() } catch is CancellationError {} catch { message = error.localizedDescription }
    }
}

struct DayMembershipView: View {
    @Environment(DayMembership.self) private var membership

    var body: some View {
        List {
            Section("WithDay Pro") {
                Label(membership.active ? "会员已生效" : "尚未订阅", systemImage: "crown")
                Text("创建更多协作分组、添加更多成员、置顶倒数日。")
            }
            Section("订阅方案") {
                if membership.busy { ProgressView() }
                if !membership.configured {
                    Text("此开发构建尚未配置 App Store 商品。")
                } else if membership.products.isEmpty && !membership.busy {
                    Text("没有可售商品。请检查当前构建的商品 ID 和测试商店。")
                    Button("重试") { Task { await membership.load() } }
                }
                ForEach(membership.products) { product in
                    Button {
                        Task { await membership.purchase(product) }
                    } label: {
                        VStack(alignment: .leading) {
                            LabeledContent(product.displayName, value: product.displayPrice)
                            Text(product.description).font(.caption).foregroundStyle(.secondary)
                        }
                    }.disabled(membership.busy)
                }
                Button("恢复购买") { Task { await membership.restore() } }.disabled(membership.busy || !membership.configured)
                Button("管理订阅") { Task { await manage() } }.disabled(!membership.configured)
                if let text = membership.message { Text(text).font(.footnote).foregroundStyle(.secondary) }
            }
        }.navigationTitle("会员订阅").task { await membership.load() }
    }

    private func manage() async {
        guard let window = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene }).first(where: { $0.activationState == .foregroundActive }) else { return }
        do { try await AppStore.showManageSubscriptions(in: window) }
        catch { membership.message = error.localizedDescription }
    }
}

struct MembershipPrompt: View {
    @Environment(\.dismiss) private var dismiss
    var body: some View {
        NavigationStack {
            DayMembershipView().toolbar { ToolbarItem(placement: .cancellationAction) { Button("关闭") { dismiss() } } }
        }
    }
}

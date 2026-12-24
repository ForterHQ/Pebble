import Foundation
#if canImport(UIKit)
import UIKit
import Network
#endif

/// 将系统前后台和可达性事件合并后传递给 Rust。
@MainActor
final class Lifecycle {
    private var observers: [NSObjectProtocol] = []
    #if canImport(UIKit)
    private let monitor = NWPathMonitor()
    private var foreground = UIApplication.shared.applicationState != .background
    private var online = true
    private var last = true
    private var pending: Task<Void, Never>?
    #endif
    private let update: @MainActor (Bool) async -> Void

    init(update: @escaping @MainActor (Bool) async -> Void) {
        self.update = update
        #if canImport(UIKit)
        for (name, active) in [(UIApplication.didEnterBackgroundNotification, false),
                               (UIApplication.willEnterForegroundNotification, true)] {
            observers.append(NotificationCenter.default.addObserver(forName: name, object: nil, queue: .main) { [weak self] _ in
                Task { @MainActor in
                    self?.foreground = active
                    self?.refresh()
                }
            })
        }
        monitor.pathUpdateHandler = { [weak self] path in
            Task { @MainActor in
                self?.online = path.status != .unsatisfied
                self?.refresh()
            }
        }
        monitor.start(queue: DispatchQueue(label: "pebble.network"))
        refresh()
        #endif
    }

    #if canImport(UIKit)
    private func refresh() {
        let active = foreground && online
        guard active != last else { return }
        last = active
        let previous = pending
        pending = Task { [weak self] in
            await previous?.value
            await self?.update(active)
        }
    }
    #endif

    deinit {
        #if canImport(UIKit)
        monitor.cancel()
        pending?.cancel()
        #endif
        for observer in observers { NotificationCenter.default.removeObserver(observer) }
    }
}

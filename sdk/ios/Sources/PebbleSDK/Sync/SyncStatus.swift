import Foundation
import Observation

/// 可直接在 SwiftUI 中读取的同步进度，随账号切换自动重置。
@Observable @MainActor
public final class SyncStatus {
    public private(set) var isEnabled = false
    public private(set) var isConnected = false
    public private(set) var isSyncing = false
    public private(set) var pendingWrites: Int64 = 0
    public private(set) var failedWrites: Int64 = 0
    public private(set) var lastSyncedAt: Date?
    public private(set) var lastError: DatabaseSyncError?
    @ObservationIgnored private var task: Task<Void, Never>?

    deinit { task?.cancel() }

    func stop() {
        task?.cancel()
        task = nil
        isEnabled = false
        isConnected = false
        isSyncing = false
        pendingWrites = 0
        failedWrites = 0
        lastError = nil
        lastSyncedAt = nil
    }

    func follow(_ database: DatabaseClient?) {
        stop()
        guard let database else { return }
        task = Task { [weak self] in
            do {
                for await status in try await database.syncStatuses() {
                    guard !Task.isCancelled, let self else { return }
                    if let date = status.lastSyncedAt { lastSyncedAt = date }
                    isEnabled = status.syncEnabled
                    isConnected = status.connected
                    isSyncing = status.connecting || (status.connected && status.queuedTransactions > 0)
                    pendingWrites = status.queuedTransactions
                    failedWrites = status.failedTransactions
                    lastError = status.downloadError ?? status.uploadError
                }
            } catch {
                if !Task.isCancelled {
                    self?.lastError = .init(status: 0, message: error.localizedDescription, retryable: false)
                }
            }
        }
    }
}

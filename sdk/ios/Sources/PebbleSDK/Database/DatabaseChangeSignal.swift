import CryptoKit
import Foundation
import notify

/// Announces a committed SQLite change to SDK instances sharing this file.
/// The transaction's revisions are stored in SQLite, so deliveries may coalesce.
final class DatabaseChangeSignal: @unchecked Sendable {
    private let name: String
    private var token: Int32 = NOTIFY_TOKEN_INVALID

    init(url: URL, suffix: String = "") {
        let path = url.resolvingSymlinksInPath().standardizedFileURL.path
        name = "com.pebble.sqlite." + SHA256.hash(data: Data(path.utf8)).map { String(format: "%02x", $0) }.joined() + suffix
    }

    func listen(_ onChange: @escaping @Sendable () -> Void) {
        stop()
        let result = notify_register_dispatch(name, &token, .global(qos: .utility)) { _ in onChange() }
        if result != NOTIFY_STATUS_OK {
            token = NOTIFY_TOKEN_INVALID
            PebbleLogger.log("Sync", "Could not subscribe to shared SQLite changes (\(result))")
        }
    }

    func post() { notify_post(name) }

    func removeListener() { stop() }

    private func stop() {
        guard token != NOTIFY_TOKEN_INVALID else { return }
        notify_cancel(token)
        token = NOTIFY_TOKEN_INVALID
    }

    deinit { stop() }
}

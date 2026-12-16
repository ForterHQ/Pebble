import CryptoKit
import Foundation

/// Stores the session in the app's Application Support directory.
struct SessionStore: Sendable {
    static let installationMarker = "Pebble.SessionStore.installation.v1"
    private static let lock = NSLock()

    private let root: URL
    private let key: String
    private let defaultsSuite: String?

    init(endpoint: URL, directory: URL? = nil, defaultsSuite: String? = nil) {
        root = (directory ?? URL.applicationSupportDirectory)
            .appending(path: "Pebble/Sessions", directoryHint: .isDirectory)
        let identity = endpoint.absoluteString + "|" + Pebble.environment.rawValue
        key = SHA256.hash(data: Data(identity.utf8)).map { String(format: "%02x", $0) }.joined()
        self.defaultsSuite = defaultsSuite
    }

    private var file: URL { root.appending(path: key + ".json", directoryHint: .notDirectory) }

    private func prepareInstallation() throws {
        let defaults = defaultsSuite.flatMap(UserDefaults.init(suiteName:)) ?? .standard
        guard !defaults.bool(forKey: Self.installationMarker) else { return }
        try removeIfPresent(root)
        defaults.set(true, forKey: Self.installationMarker)
    }

    func save(_ session: AuthSession) throws {
        try Self.lock.withLock {
            try prepareInstallation()
            try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
            var directory = root
            var resources = URLResourceValues()
            resources.isExcludedFromBackup = true
            try directory.setResourceValues(resources)
            let data = try JSONEncoder().encode(session)
            #if os(iOS)
            try data.write(to: file, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
            #else
            try data.write(to: file, options: .atomic)
            #endif
        }
    }

    func load() throws -> AuthSession? {
        try Self.lock.withLock {
            try prepareInstallation()
            do {
                return try JSONDecoder().decode(AuthSession.self, from: Data(contentsOf: file))
            } catch let error as CocoaError where error.code == .fileReadNoSuchFile {
                return nil
            } catch is DecodingError {
                try removeIfPresent(file)
                return nil
            }
        }
    }

    func delete() throws {
        try Self.lock.withLock {
            try prepareInstallation()
            try removeIfPresent(file)
        }
    }

    private func removeIfPresent(_ url: URL) throws {
        do {
            try FileManager.default.removeItem(at: url)
        } catch let error as CocoaError where error.code == .fileNoSuchFile {
            return
        }
    }
}

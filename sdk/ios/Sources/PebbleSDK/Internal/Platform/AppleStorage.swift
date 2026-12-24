import Foundation
import CryptoKit
import Security
internal import PebbleBindings

/// Rust 指定每项存储的用途。安全存储的访问失败必须与缺失区分。
final class AppleStorage: PlatformStorage, Sendable {
    private let namespace: String
    private let marker: URL

    init(root: URL, namespace: String) {
        self.namespace = (Bundle.main.bundleIdentifier ?? "Pebble") + ".Pebble." + namespace
        marker = root.appending(path: "installation.marker")
    }

    func read(key: String) -> StorageRead {
        do {
            let data: Data?
            switch key {
            case "preferences":
                data = UserDefaults.standard.data(forKey: namespace)
            case "marker":
                do { data = try Data(contentsOf: marker) }
                catch let error as CocoaError where error.code == .fileReadNoSuchFile { return .missing }
            default:
                data = try loadKeychain(key)
            }
            return data.map { .data(bytes: $0) } ?? .missing
        } catch { return .failed(reason: error.localizedDescription) }
    }

    func write(key: String, bytes: Data?) -> String? {
        do {
            switch key {
            case "preferences":
                UserDefaults.standard.set(bytes, forKey: namespace)
            case "marker":
                guard let bytes else { return "安装标记无效" }
                let directory = marker.deletingLastPathComponent()
                try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
                var properties = URLResourceValues()
                properties.isExcludedFromBackup = true
                var file = marker
                try bytes.write(to: file, options: .atomic)
                try file.setResourceValues(properties)
            default:
                if let bytes { try saveKeychain(key, bytes) }
                else { try check(SecItemDelete(query(key) as CFDictionary), missingAllowed: true) }
            }
            return nil
        } catch { return error.localizedDescription }
    }

    private func query(_ key: String) -> [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: namespace,
            kSecAttrSynchronizable as String: false,
            kSecAttrAccount as String: key,
        ]
    }

    private func saveKeychain(_ key: String, _ data: Data) throws {
        let value: [String: Any] = [kSecValueData as String: data]
        let query = query(key)
        let result = SecItemUpdate(query as CFDictionary, value as CFDictionary)
        if result == errSecItemNotFound {
            var item = query.merging(value) { _, new in new }
            item[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
            try check(SecItemAdd(item as CFDictionary, nil))
        } else {
            try check(result)
        }
    }

    private func loadKeychain(_ key: String) throws -> Data? {
        var item = query(key)
        item[kSecMatchLimit as String] = kSecMatchLimitOne
        item[kSecReturnData as String] = true
        var data: CFTypeRef?
        let status = SecItemCopyMatching(item as CFDictionary, &data)
        try check(status, missingAllowed: true)
        return data as? Data
    }

    private func check(_ status: OSStatus, missingAllowed: Bool = false) throws {
        if status != errSecSuccess && !(missingAllowed && status == errSecItemNotFound) {
            throw NSError(domain: NSOSStatusErrorDomain, code: Int(status))
        }
    }

}

func fileKey(_ identity: String) -> String {
    SHA256.hash(data: Data(identity.utf8)).map { String(format: "%02x", $0) }.joined()
}

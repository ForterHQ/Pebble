import Foundation
import Security
import Darwin
#if canImport(UIKit)
import UIKit
#endif

/// Stable per-app-installation identity used only to group sign-in sessions.
/// It is random and is not a hardware identifier or an authentication factor.
enum InstallationDevice {
    static func requestFields() throws -> [String: String] {
        let bundle = Bundle.main
        let id = try installationID(service: "Pebble.Device.v1." + (bundle.bundleIdentifier ?? "app"))
        #if canImport(UIKit)
        let platform = "iOS"
        let model = Self.marketingModelName()
        let os = UIDevice.current.systemVersion
        #else
        let platform = "macOS"
        let model = "Mac"
        let version = ProcessInfo.processInfo.operatingSystemVersion
        let os = "\(version.majorVersion).\(version.minorVersion).\(version.patchVersion)"
        #endif
        let appVersion = bundle.infoDictionary?["CFBundleShortVersionString"] as? String
        let appBuild = bundle.infoDictionary?["CFBundleVersion"] as? String
        return [
            "device_id": id,
            "device_platform": platform,
            "device_model": model,
            "device_os_version": os,
            "app_version": appVersion.flatMap { $0.isEmpty ? nil : $0 } ?? "1.0",
            "app_build": appBuild.flatMap { $0.isEmpty ? nil : $0 } ?? "1",
        ]
    }

    private static func marketingModelName() -> String {
        var info = utsname()
        guard uname(&info) == 0 else { return "iPhone" }
        let machine = info.machine
        let hardwareIdentifier = withUnsafeBytes(of: machine) { bytes in
            String(cString: bytes.baseAddress!.assumingMemoryBound(to: CChar.self))
        }
        #if targetEnvironment(simulator)
        let identifier = ProcessInfo.processInfo.environment["SIMULATOR_MODEL_IDENTIFIER"] ?? hardwareIdentifier
        #else
        let identifier = hardwareIdentifier
        #endif
        // UIKit exposes only the device family ("iPhone"). Map hardware IDs
        // to the Model Name shown in Settings; unknown IDs remain explicit.
        let names = [
            "iPhone19,2": "iPhone 18 Pro",
            "iPhone19,3": "iPhone 18 Pro Max",
            "iPhone18,1": "iPhone 17 Pro",
            "iPhone18,2": "iPhone 17 Pro Max",
        ]
        return names[identifier] ?? identifier
    }

    private static func installationID(service: String) throws -> String {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: "installation-id",
        ]
        var lookup = query
        lookup[kSecReturnData as String] = true
        lookup[kSecMatchLimit as String] = kSecMatchLimitOne
        var result: CFTypeRef?
        let status = SecItemCopyMatching(lookup as CFDictionary, &result)
        if status == errSecSuccess, let data = result as? Data, let value = String(data: data, encoding: .utf8) {
            return value
        }
        guard status == errSecItemNotFound else { throw KeychainError(status: status) }
        let value = UUID().uuidString.lowercased()
        var item = query
        item[kSecValueData as String] = Data(value.utf8)
        item[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
        let added = SecItemAdd(item as CFDictionary, nil)
        guard added == errSecSuccess else { throw KeychainError(status: added) }
        return value
    }
}

public struct KeychainError: LocalizedError {
    public let status: OSStatus
    public var errorDescription:String? {"无法访问系统安全凭证存储（\(status)）：\(SecCopyErrorMessageString(status,nil) as String? ?? "请检查 App 签名和 Keychain 权限")"}
}

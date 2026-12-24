import Foundation
import Darwin
#if canImport(UIKit)
import UIKit
#endif

/// 采集当前设备及应用版本，设备标识由 Rust 生成。
enum DeviceInfoProvider {
    @MainActor
    static func requestFields() -> [String: String] {
        let bundle = Bundle.main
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

}

// swift-tools-version: 6.1
import PackageDescription

let package = Package(
    name: "PebbleSDK",
    platforms: [.iOS(.v17), .macOS(.v14)],
    products: [.library(name: "PebbleSDK", targets: ["PebbleSDK"])],
    targets: [
        .binaryTarget(name: "PebbleCore", path: "Frameworks/PebbleCore.xcframework"),
        .target(name: "PebbleBindings", dependencies: ["PebbleCore"]),
        .target(name: "PebbleSDK", dependencies: ["PebbleBindings"]),
        .testTarget(name: "PebbleSDKTests", dependencies: ["PebbleSDK", "PebbleBindings"])
    ],
    swiftLanguageModes: [.v5]
)

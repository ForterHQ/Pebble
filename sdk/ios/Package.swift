// swift-tools-version: 6.1
import PackageDescription
import CompilerPluginSupport

let package = Package(
    name: "PebbleSDK",
    platforms: [.iOS(.v17), .macOS(.v14)],
    products: [.library(name: "PebbleSDK", targets: ["PebbleSDK"])],
    dependencies: [
        .package(url: "https://github.com/swiftlang/swift-syntax.git", exact: "601.0.1")
    ],
    targets: [
        .macro(name: "PebbleMacros", dependencies: [
            .product(name: "SwiftSyntaxMacros", package: "swift-syntax"),
            .product(name: "SwiftCompilerPlugin", package: "swift-syntax")
        ]),
        .binaryTarget(name: "PebbleCore", path: "Frameworks/PebbleCore.xcframework"),
        .target(name: "PebbleBindings", dependencies: ["PebbleCore"]),
        .target(name: "PebbleSDK", dependencies: ["PebbleBindings", "PebbleMacros"]),
        .testTarget(name: "PebbleSDKTests", dependencies: ["PebbleSDK", "PebbleBindings"])
    ],
    swiftLanguageModes: [.v5]
)

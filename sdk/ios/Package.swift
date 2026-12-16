// swift-tools-version: 6.1
import PackageDescription

let package = Package(
    name: "PebbleSDK",
    platforms: [.iOS(.v17), .macOS(.v14)],
    products: [.library(name: "PebbleSDK", targets: ["PebbleSDK"])],
    dependencies: [.package(url: "https://github.com/groue/GRDB.swift.git", exact: "7.12.1")],
    targets: [
        .binaryTarget(name: "PebbleSync", path: "Frameworks/PebbleSync.xcframework"),
        .target(name: "PebbleSDK", dependencies: ["PebbleSync", .product(name: "GRDB", package: "GRDB.swift")]),
        .testTarget(name: "PebbleSDKTests", dependencies: ["PebbleSDK"])
    ],
    swiftLanguageModes: [.v5]
)

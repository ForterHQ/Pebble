import SwiftUI

@main
struct SyncDemoApp: App {
    @State private var session = SessionModel()

    var body: some Scene {
        WindowGroup { AppRootView().environment(session) }
    }
}

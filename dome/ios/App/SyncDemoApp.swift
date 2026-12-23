import SwiftUI

@main
struct SyncDemoApp: App {
    @UIApplicationDelegateAdaptor(DayAppDelegate.self) private var delegate
    @State private var session = SessionModel()

    var body: some Scene {
        WindowGroup { AppRootView().environment(session) }
    }
}

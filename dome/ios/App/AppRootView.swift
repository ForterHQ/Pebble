import SwiftUI

struct AppRootView: View {
    @Environment(SessionModel.self) private var model
    @Environment(\.scenePhase) private var scenePhase

    var body: some View {
        Group {
            if model.restoring {
                ProgressView("正在恢复登录")
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else if let user = model.user {
                TabView {
                    NavigationStack { HomeView() }
                        .tabItem { Label("清单", systemImage: "checklist") }
                    NavigationStack { ProfileView() }
                        .tabItem { Label("我的", systemImage: "person.crop.circle") }
                }
                .tint(Color(red: 0.27, green: 0.39, blue: 0.34))
                .id(user.principal)
            } else {
                NavigationStack { AuthenticationView() }
                #if DEBUG
                    .id(model.endpoint)
                #endif
            }
        }
        .task { await model.restore() }
        .onChange(of: scenePhase) { _, phase in
            model.setSceneActive(phase == .active)
        }
    }
}

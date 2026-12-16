import Observation
import SwiftUI
import PebbleSDK

struct ProfileView: View {
    @Environment(SessionModel.self) private var model
    #if DEBUG
    @State private var configuring = false
    #endif

    var body: some View {
        List {
            if let user = model.user {
                ProfileIdentityView(user: user)
            }
            #if DEBUG
            Section {
                Button { configuring = true } label: {
                    Label("开发连接", systemImage: "network")
                }
                .disabled(model.working || model.restoring)
            }
            #endif
        }
        .listStyle(.insetGrouped)
        .navigationTitle("我的")
        .navigationBarTitleDisplayMode(.inline)
        #if DEBUG
        .sheet(isPresented: $configuring) { ConfigurationView(initialEndpoint: model.endpoint) }
        #endif
        .toolbar {
            ToolbarItem(placement: .navigationBarTrailing) {
                NavigationLink {
                    AccountSettingsView()
                } label: {
                    Label("设置", systemImage: "gearshape")
                }
            }
        }
    }
}

private struct ProfileIdentityView: View {
    @State var user: User

    var body: some View {
        HStack(spacing: 16) {
            ProfileAvatar(user: user, size: 70)
            Text(user.name.isEmpty ? "未设置昵称" : user.name)
                .font(.title2.bold())
                .accessibilityAddTraits(.isHeader)
        }
        .padding(.vertical, 12)
    }
}

struct ProfileAvatar: View {
    private let user: User?
    let image: UIImage?
    let size: CGFloat
    @State private var downloadedImage: UIImage?

    init(user: User, size: CGFloat) {
        self.user = user
        self.image = nil
        self.size = size
    }

    init(image: UIImage?, size: CGFloat) {
        self.user = nil
        self.image = image
        self.size = size
    }

    private var avatarIdentity: String? {
        guard let user, let avatar = user.avatar, !avatar.isEmpty else { return nil }
        return "\(user.principal)/\(avatar)"
    }

    var body: some View {
        let displayedImage = image ?? downloadedImage
        Group {
            if let displayedImage {
                Image(uiImage: displayedImage).resizable().scaledToFill()
            } else {
                ZStack {
                    Circle().fill(Color.accentColor.opacity(0.12))
                    Image(systemName: "person.fill")
                        .font(.system(size: size * 0.40, weight: .semibold))
                        .foregroundStyle(Color.accentColor)
                }
            }
        }
        .frame(width: size, height: size)
        .clipShape(Circle())
        .accessibilityLabel("头像")
        .task(id: avatarIdentity) {
            guard let user, avatarIdentity != nil else {
                downloadedImage = nil
                return
            }
            do {
                let data = try await user.downloadAvatar()
                guard !Task.isCancelled, self.user === user else { return }
                downloadedImage = UIImage(data: data)
            } catch {
                downloadedImage = nil
            }
        }
    }
}

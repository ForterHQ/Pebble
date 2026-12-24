/// 纯本地数据，设备库和账号库拥有各自的表空间。
@MainActor
public struct LocalStore {
    /// 当前安装下所有账号共享，包括尚未登录时。
    public let device: Database
    /// 当前账号的私有数据。切换账号时自动切换数据库。
    public let account: Database

    init(storage: RowStorage, identity: AccountView) {
        device = Database(storage: storage, identity: identity, kind: .device)
        account = Database(storage: storage, identity: identity, kind: .account)
    }
}

# Pebble iOS SDK

在仓库根目录运行 `make build-sync-apple` 生成原生库。将 `sdk/ios` 加入 Xcode 的 Swift Package 依赖并选择 `PebbleSDK`。最低版本为 iOS 17。SDK 也支持在 macOS 14 及以上运行 SwiftPM 测试。

## 初始化

在管理后台的「集合 → 同步规则 → 客户端模型」选择 Swift，生成预览并将下载的 `AppModels.swift` 加入应用 target。模型使用当前已发布规则，多条规则投影到同一张表时导出共有列。也可以下载 Schema 后用命令行生成。

```sh
pebble models generate --schema pebble.schema.json --language swift -o AppModels.swift
```

```swift
import Foundation
import PebbleSDK

@PebbleModel("preferences")
final class Preferences {
    var compact: Bool = false
}

@PebbleModel("drafts")
final class PrivateDraft {
    @Field("body", required: true, fieldID: "draft_body") var body: String
    var savedAt: Date?
    var thumbnail: Data?
}

@MainActor
func start(serverURL: URL) async throws -> PebbleClient {
    try await PebbleClient.open(.init(
        url: serverURL,
        environment: .production,
        database: .init(models: AppModels.synced),
        localStore: .init(
            deviceModels: [Preferences.self],
            accountModels: [PrivateDraft.self]
        ),
        sync: .init(enabledByDefault: true, includeDefaultStreams: true)
    ))
}
```

`client.database` 读写当前账号的同步记录。`client.localStore.device` 在本次安装中共享，`client.localStore.account` 只保存当前账号的本地记录。账号切换后旧账号的对象、草稿、游标、回执和查询失效。

只用认证、用户资料和云方法时，调用 `try await PebbleClient.open(.init(url: serverURL))`。同一服务和环境复用已打开的客户端。退出应用服务时调用 `await client.close()`。

Rust Core 生成设备 ID。Keychain 保存设备 ID、安装 ID 和会话凭证。启动时比对 Keychain、UserDefaults 和排除备份的安装标记文件。重新安装后保留 Keychain 中有效的设备 ID，生成新的安装 ID，清除旧登录，并切换本地数据库目录。安全存储暂时不可读时，`open` 抛出 `PebbleError`，错误码为 `.secureStorageUnavailable`，恢复访问后可重试。

## 模型与字段

手写模型时把类型注册为 `.init(models: [Project.self, Todo.self])`。每个持久化字段单独声明为带显式类型的 `var`。宏提供文本主键 `id`、查询字段 `Fields`、可编辑的 `Draft` 和可跨任务传递的 `Snapshot`。

```swift
@PebbleModel("projects")
final class Project {
    @Index var name: String
    @Backlink(\Todo.project) var tasks: ToMany<Todo>
}

@PebbleModel("todos", indexes: [["done", "title"]])
final class Todo {
    @Field(required: true, max: 120) var title: String
    var done: Bool = false
    var due: Date?
    @JSON var tags: [String] = []
    @Relation var project: ToOne<Project>
    @File var cover: PebbleFile?
    @File var attachments: [PebbleFile]
    @UpdatedAt var updated: Date?
}
```

| 后台字段 | Swift 属性 |
| --- | --- |
| 文本、富文本、URL、邮件 | `String` |
| 数字 | `Double`，仅整数用 `Int64` 和 `@Field(kind: .number, integerOnly: true)` |
| 布尔 | `Bool` |
| 日期、自动日期 | `Date?`、`@CreatedAt` 或 `@UpdatedAt` |
| JSON、坐标 | `@JSON` 加 Codable 类型、`GeoPoint?` |
| 数字或文本选择 | 枚举，单选可选、多选用数组。`rawValue` 为编码，`label` 为备注，未识别值保存在 `.unknown` |
| 单关联 | `@Relation var project: ToOne<Project>` 保存目标 ID，按需加载目标对象 |
| 多关联 | `@Backlink` 或 `@Through` 生成 `ToMany<T>`，支持计数和分页 |
| 单文件、多文件 | `@File` 加 `PebbleFile?` 或 `[PebbleFile]` |

`@ReadOnly` 字段只读，`@Transient` 属性留在 Swift 对象中。本地库还支持 `Data`。本地模型可增加表、可空列及索引，持有稳定 `fieldID` 的列可改名。删除字段或改变类型会中止自动迁移。本地关联用 `@Field(deleteRule: .deny)` 设置删除行为，另有 `.nullify` 和 `.cascade`。同步库遵循服务端集合规则。

## 数据库与事务

在主隔离域操作实时对象，Rust 异步执行 SQLite 和网络操作。同一数据库内同一记录的实例在存活期间复用。`edit()` 创建副本，`reset()` 放弃修改，`save` 成功后刷新基线。`validationErrors` 可定位到记录、字段和批次索引。

```swift
let db = client.database
let project = try Project.new(in: db, name: "发布")
let task = try Todo.new(in: db, title: "整理资料")
try task.link(\.project, to: project)
let receipt = try await db.transaction { tx in
    tx.save(task)
    tx.save(project)
}
let todo = try await db.from(Todo.self).filter { $0.id == task.id }.include(\.project).single()
let draft = try todo.edit()
draft.title = "发布资料"
try await db.save(draft)
try await db.update(todo) { $0.done = true }
let copy = todo.snapshot()
let owner = try await todo.project.require()
let siblings = try await owner.tasks.page(size: 30)
```

`todo.project.id` 立即返回关联 ID。`get()` 读取目标，`require()` 要求目标可见，`loaded` 读取当前缓存的对象。`state` 区分空值、未加载和不可用。`watch()` 观察关联指向及目标资料。`draft.setLink(\.project, id: nil)` 清空关联。

## 大型关联

一对多由子集合的单关联建立索引。多对多建立独立集合，例如 `project_members`，为 `project` 和 `user` 配置两个单关联和联合唯一索引。关系有角色等属性时可以随中间模型一起编辑。

```swift
@PebbleModel("projects")
final class Project {
    var name: String
    @ReadOnly @Field(kind: .number, integerOnly: true) var memberCount: Int64?
    @Through(\ProjectMember.project, target: \ProjectMember.user, count: \Project.memberCount)
    var members: ToMany<MemberUser>
}

@PebbleModel("project_members")
final class ProjectMember {
    @Relation @Field(required: true) var project: ToOne<Project>
    @Relation @Field(required: true) var user: ToOne<MemberUser>
    var role: String
}

@PebbleModel("member_users")
final class MemberUser {
    var name: String
}
```

注册三个模型。父对象的读取和快照成本与关联数量无关。`withCount(\.members)` 在同一读快照提供列表计数，结果可读自 `project.members.cachedCount`。

```swift
let projects = try await db.from(Project.self).withCount(\.members).page(size: 30)
let summary = try await project.members.count()
let members = try await project.members.page(size: 50)
let ids = try await project.members.ids(size: 50)
let next = try await project.members.ids(size: 50, after: ids.nextCursor)

for try await summary in project.members.watchCount() {
    print(summary.value.map(String.init) ?? "等待计数")
}
```

`summary.source` 区分设备库的 `.local`、已下发目标的 `.replica` 和服务端发布的 `.serverSnapshot`。服务端摘要尚未同步时 `value` 为 nil，真实空集合返回 0。服务端摘要可以离线读取，待上传的关系编辑反映在 `localCount()`，服务端摘要在确认发布后更新。

`members.query()` 复用 Model 的条件、排序、投影和观察。关联查询每页或观察窗口最多 200 条。`exists()` 和 `contains(id:)` 检查当前数据库里可见的目标。`links(through:)` 查询中间 Model。

```swift
let link = try project.members.newLink(through: ProjectMember.self, to: userID)
link.role = "member"
let receipt = try await db.transaction { tx in
    tx.save(link)
}
let matchingLink = try await project.members.links(through: ProjectMember.self)
    .filter { $0.user.contains(user) }.first()
if let matchingLink {
    try await db.delete(matchingLink)
}
```

管理后台先在父集合新增启用「关联计数（只读）」的数字字段。编辑中间集合指向父集合的单关联，在「反向关联属性」「中间集合的目标字段」「目标集合的计数字段」填写对应属性，导出 Swift Model 随即生成访问器。关联边作为单独的集合来配置同步规则。父集合默认同步名称和计数，可将中间集合设置为按父 ID 参数订阅。使用 `client.sync.setSubscriptions` 增加或移除明细订阅，保留应用需要的其他订阅。计数随父集合的可读权限公开，明细遵循中间集合和目标集合各自的同步权限。

现有数组关联需要在业务库创建独立关系记录后重新导出模型。对于本地持久化模型，替换关系字段前先导出需要保留的离线数据。

```swift
let query = db.from(Todo.self)
    .filter { ($0.done == false && $0.title.contains("资料")) || $0.tags.contains("重要") }
    .filter { $0.project.any { $0.name == "发布" } }
    .order(\.title)
let page = try await query.page(size: 20)
if let cursor = page.nextCursor {
    let next = try await query.after(cursor).page(size: 20)
    print(next.items.count)
}
let titles = try await query.values(\.title)
let copies = try await query.fetchSnapshots()
try await query.update { $0.done = true }
try await db.delete(todo)
```

`fetch`、`first`、`single`、`maybeSingle` 分别返回列表、首项、恰好一条和至多一条。`count`、`exists`、`distinct`、`sum`、`average`、`min`、`max` 在数据库内执行。`watch()` 交付初始及后续列表，`watchChanges()` 还返回新增、更新、移除和移动的 ID。

`db.save([draft1, draft2])` 批量原子保存。`db.transaction` 支持多表混合写入，可用 `tx.update(query, requireChangedCount: 2)` 检查匹配行数。任一步失败整笔回滚。条件删除使用 `query.delete()`，清空整表需显式调用 `db.from(Todo.self).deleteAll()`。`importMany(_:batchSize:)` 分批提交，检查返回值中的失败数量和错误。单笔同步请求上限为 2 MiB。

## SwiftUI

根视图使用 `TodoList().pebble(client)`，界面可直接观察模型属性。编辑表单使用 `@Bindable var draft: Todo.Draft`。

```swift
import SwiftUI

struct TodoList: View {
    @Environment(\.pebble) var client
    @PebbleQuery(Todo.self, filter: { $0.done == false },
                 order: [.ascending(\.title)], include: [.relation(\.project)],
                 pageSize: 30) var todos: [Todo]

    var body: some View {
        List {
            ForEach(todos) { todo in Text(todo.title) }
            if $todos.isLoading { ProgressView() }
            if $todos.error != nil { Button("重试") { $todos.retry() } }
            if $todos.hasMore { Button("更多") { $todos.loadMore() } }
        }
    }
}
```

## 同步与冲突

`save` 和 `transaction` 在本地提交后返回。通过 `receipt.status()` 查看状态，`try await receipt.waitForSync(timeout: .seconds(30))` 等待确认。超时后写入仍在队列中。重启后可用 `db.transactionStatus(id)` 查询本机事务号。网络与开关由 `client.sync.status`、`setEnabled`、`setSubscriptions` 和 `synchronize` 管理。

草稿只提交变化字段。本机提交旧版本时若同一字段已被修改会抛出 `ModelError.conflict`。跨设备编辑不同字段可以合并。同一字段的提交被服务端拒绝后，整笔事务回滚，可读取 `try await client.sync.conflicts()` 获取修改内容、基线和字段错误。

- `try await client.sync.resolve(conflict, using: .remote)` 接受远端结果。
- `try await client.sync.resolve(conflict, using: .local)` 基于本地当前可见版本重新排队，并返回新事务号。若服务端再次修改同一字段，仍会检测冲突。
- 手动合并时，先读取最新对象，结合 `conflict.changes` 编辑新草稿。确认新事务成功后，使用 `.remote` 清除旧失败记录。

## 同步附件

```swift
let upload = try Todo.new(in: db, title: "旅行",
    cover: .data(imageData, name: "封面.jpg"),
    attachments: localURLs.map { .file(url: $0) })
let saved = try await db.save(upload)
let address = try await saved.cover?.url()
let width = saved.cover?.width
try await db.update(saved) { $0.attachments.append(.file(url: anotherURL)) }
try await db.update(saved) { $0.cover = nil }
```

- 保存时 Rust 将内容复制到当前账号的持久化目录。事务成功后可释放原始 Data 或删除源文件。大文件建议传本地 URL，空文件会被拒绝。
- 多文件用空数组清空。移除已有文件和追加新文件需要分次提交。
- 本地待上传文件使用 `file://`。同步确认后重新获取地址。`url()` 同时加载 `info`，包含文件名、长度、MIME 类型、校验值和图片尺寸。本地文件可能尚无 MIME 类型和尺寸。
- 公开文件可直接访问。私有文件要求有效会话和记录查看权限，URL 有效期为 120 秒，SDK 在内存中最多缓存 90 秒。每次加载重新调用 `url()`，避免持久化带票据的地址。离线且没有有效票据时无法申请新地址。

### 进度与失败恢复

```swift
for try await batch in client.assets.observeProgress() {
    for item in batch {
        print(item.name, item.state, item.fractionCompleted, item.lastError ?? "")
    }
}
```

`try await client.assets.transfers()` 返回当前队列快照。状态依次为 `pending`（等待或传输中）、`submitting`（提交整笔事务）、`committed`（等待检查点）。确认后移出队列。上传进度达到 100% 时，业务记录仍可能提交失败。

网络中断后 SDK 自动探测服务端偏移并续传。服务端明确拒绝或本地文件无法读取时，整笔写入回滚，队列标记为 `failed`。通过 `try await client.sync.getUploadFailures()` 按事务 ID 查看原因。每个失败事务只需处理一次。

- 原因已消除时，调用 `try await client.assets.retry(transactionID: id)`，返回新事务 ID。已暂存且未过期的附件会被复用。
- 遇到大小超限或 `ASSET_CONFLICT`，先通过 `localURL` 保留需要的内容，再读取最新记录并重新提交修改。原样重试仍会检查原来的附件版本。
- 调用 `try await client.assets.discard(transactionID: id)` 会放弃整笔失败写入并删除其本机副本。已上传但未绑定的文件由服务端自动回收。

## 登录、注册和验证码

应用决定展示哪些登录按钮，服务端校验对应渠道和用途。邮箱使用 `.email(email)`，手机号使用带国际区号的 `.phone(phone)`。验证码输入页面持有 `sendOTP` 返回的凭据，使用 `maskedDestination`、`expiresAt`、`retryAfter` 展示目标、期限和重发倒计时。

```swift
let challenge = try await client.auth.sendOTP(to: .email(email), purpose: .signUp)
// 用户在验证码页面输入 code 后继续
let session = try await client.auth.signUp(challenge, code: code, password: password, name: "小林")
```

| 验证码用途 | 输入验证码后调用 | 结果 |
| --- | --- | --- |
| `.signUp` | `signUp(challenge, code: code, password: password, name: name)` | 注册并登录，初始密码和昵称可省略 |
| `.signIn` | `verifyOTP(challenge, code: code)` | 登录已有账号 |
| `.recovery` | `resetPassword(challenge, code: code, newPassword: newPassword)` | 重置密码，撤销旧会话，用户需重新登录 |
| `.linkIdentity` | `linkIdentity(challenge, code: code)` | 绑定邮箱或手机号 |
| `.reauthentication` | `reauthenticate(challenge, code: code)` | 返回当前会话的重新验证有效期 |

`signInWithPassword(email:password:)` 和 `signInWithPassword(phone:password:)` 支持密码登录，`signInAnonymously()` 创建游客账号。用 `signInWithOAuth(provider: .apple)` 调用系统 Apple 授权，`.google` 使用浏览器授权。`.wechat` 需在初始化配置的 `authorization` 闭包中接入微信 SDK，返回授权码及回调中的原始 state。闭包返回 nil 时 Apple、Google 使用默认系统流程。

## 更新个人资料和扩展字段

```swift
let user = try await client.auth.updateUser(.profile(
    name: "小林",
    extra: ["department": "设计"]
))
try await client.auth.updateUser(.profile(extra: ["department": "研发"]))
try await client.auth.updateUser(.avatar(jpegData))
try await client.auth.updateUser(.removeAvatar)
```

`extra` 的键对应后台 users 表中已配置的可写业务字段。仅提交需要修改的字段。服务端拒绝密码字段、隐藏字段、内置字段和未知字段，任一字段错误会拒绝整次修改。头像使用最大 1 MiB、长宽均不超过 768 像素的 JPEG。

## 修改密码

```swift
let verification = try await client.auth.reauthenticate(password: currentPassword)
try await client.auth.changePassword(newPassword)
```

也可用 `.reauthentication` 验证码进行身份验证。请在 `verification.validUntil` 前提交新密码，成功后 SDK 接收新会话。忘记密码时使用上表的 `.recovery` 流程。

## 用户观察与会话管理

```swift
let current = client.currentUser()
let teammate = try client.users.get(teammateID)
let profiles = try client.users.getMany([teammateID, reviewerID])
for await event in await client.auth.authStateChanges {
    if case .signedOut = event { break }
}
```

`currentUser()` 返回可观察的 `CurrentUser?`。SwiftUI 读取 `name`、`email`、`phone`、`avatarURL`、`status` 或 `extra` 时会跟踪变化。退出后 `currentUser()` 返回 nil，旧对象的 `isAuthenticated` 变为 false 并清空个人资料。

`users.get`、`getMany` 返回可观察的 `UserProfile`。只要应用还持有对象，同一账号下相同 ID 会复用实例。通过 `state` 区分加载中、可用、离线、不可访问和已失效。头像可以直接交给 `AsyncImage(url: profile.avatarURL)`。

| 方法 | 用途 |
| --- | --- |
| `auth.getUser()` | 请求最新资料并更新当前对象 |
| `auth.refreshSession()`、`auth.signOut()` | 主动刷新或退出，SDK 也会按需刷新 |
| `auth.getIdentities()`、`auth.linkIdentity(provider:)`、`auth.unlinkIdentity(_:)` | 查看、绑定和解绑身份 |
| `auth.getDevices()`、`auth.getSessions()`、`auth.revokeDevice(_:)`、`auth.revokeSession(_:)` | 查看及撤销设备或会话 |
| `functions.list()`、`functions.invoke(_:body:)` | 列出云方法并以 `Value` 传参调用 |

处理业务错误时捕获 `PebbleError`，依据 `code` 区分 `.otpExpired`、`.otpInvalid`、`.reauthenticationRequired` 等情况，使用 `message` 和 `fields` 展示错误详情。

运行 `swift test --package-path sdk/ios` 执行 SDK 测试。运行 `make test-e2e` 启动临时服务，验证认证、资料观察、头像和双向同步。也可以运行 `python3 scripts/e2e.py --ios-simulator <UDID>` 在指定的 iOS 模拟器里完成联调。

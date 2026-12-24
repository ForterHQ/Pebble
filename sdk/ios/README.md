# Pebble iOS SDK

在仓库根目录运行 `make build-sync-apple` 生成原生库。将 `sdk/ios` 加入 Xcode 的 Swift Package 依赖并选择 `PebbleSDK`。最低版本为 iOS 17。SDK 也支持在 macOS 14 及以上运行 SwiftPM 测试。

## 初始化

```swift
import Foundation
import PebbleSDK

let synced = try Schema(tables: [
    .table("projects", columns: [.text("name")]),
    .table("todos", columns: [
        .text("title", required: true),
        .bool("done", default: false),
        .date("due"),
        .json("details"),
        .relation("project", to: "projects"),
        .select("priority", type: .int),
        .select("labels", type: .text, multiple: true)
    ], indexes: [["project", "due"]])
])
let client = try await PebbleClient.open(.init(
    url: URL(string: "https://api.example.com")!,
    environment: .production,
    database: .init(schema: synced),
    localStore: .init(
        deviceSchema: .init(tables: [
            .table("settings", columns: [.bool("compact", default: false)])
        ]),
        accountSchema: .init(tables: [
            .table("drafts", columns: [.text("body", required: true), .date("edited_at")])
        ])
    ),
    storage: .init(directory: .applicationSupportDirectory),
    sync: .init(enabledByDefault: true, includeDefaultStreams: true)
))
```

只使用认证、用户资料和云方法时，调用 `let client = try await PebbleClient.open(.init(url: serverURL))` 即可。相同地址和环境复用同一个客户端。iOS 自动跟踪前后台和网络变化，应用释放 SDK 时调用 `await client.close()`。

Rust Core 生成设备 ID。Keychain 保存设备 ID、安装 ID 和会话凭证。启动时比对 Keychain、UserDefaults 和排除备份的安装标记文件。重新安装后保留 Keychain 中有效的设备 ID，生成新的安装 ID，清除旧登录，并切换本地数据库目录。安全存储暂时不可读时，`open` 抛出 `PebbleError`，错误码为 `.secureStorageUnavailable`，恢复访问后可重试。

### Schema 与后台字段

可通过管理接口 `GET /api/sync-rules/v1/client-schema` 导出已发布字段，随 App 打包为 `schema.json`，通过 `try Schema.load(resource: "schema")` 读取，也可传入 `Schema(manifest: data)`。同步连接会校验声明的字段及其逻辑类型。所有同步表都包含文本主键 `id`。Swift 链式 API 使用 JSON 值，原生 SQL 使用 SQLite 值。

| 后台字段 | 同步 Schema | 链式写入 |
| --- | --- | --- |
| 文本、富文本、URL、邮件 | `.text`、`.editor`、`.url`、`.email` | `.text("value")` |
| 整数、浮点数 | `.integer`、`.number` | `.integer(2)`、`.number(2.5)` |
| 布尔 | `.bool` | `.bool(true)` |
| 日期、自动日期 | `.date`、`.autoDate` | `.date(date)`，自动日期由服务端维护 |
| JSON、地理点 | `.json`、`.geoPoint` | `.object(...)`、`.array(...)` 等 JSON 值 |
| 单值关联 | `.relation("project", to: "projects")` | ID 文本或 `.null` |
| 多值关联 | `.relation("members", to: "members", multiple: true)` | 关联 ID 数组 |
| 文件 | `.file("cover")`、`.file("photos", multiple: true)` | 由服务端维护 |
| 整数单选 | `.select("priority", type: .int)` | `.integer(0)` |
| 文本单选 | `.select("stage", type: .text)` | `.text("draft")` |
| 整数多选 | `.select("codes", type: .int, multiple: true)` | `.array([.integer(0), .integer(2)])` |
| 文本多选 | `.select("labels", type: .text, multiple: true)` | `.array([.text("work")])` |

单选用 `.null` 清空，多选用 `.array([])` 清空。默认值和可用编码由后端集合定义。同步日期用 UTC 文本，本地 `.date` 列用 UTC 毫秒时间戳，通过 `.timestamp(date)` 构造。设备、账号本地表可声明文本、整数、浮点、布尔、日期、JSON、二进制字段与索引。提高本地 Schema 版本时，可用 `.init(to: 2, statements: ["ALTER TABLE drafts ADD COLUMN title TEXT"])` 声明逐版迁移。

## 数据库与事务

```swift
let todos = client.database.from("todos")
let pending = try await todos
    .select("id,title,project(*)")
    .or([
        .and([.eq("done", .bool(false)), .eq("priority", .integer(0))]),
        .and([.eq("done", .bool(false)), .eq("priority", .integer(2))])
    ])
    .order("due", nullsFirst: false)
    .range(from: 0, to: 19)
    .execute()
let title = pending.value.first?["title"]
let project = try pending.value.first?.json("project")

let batch = try await client.database.transaction { tx in
    tx.from("todos").insert(["title": "新增任务", "done": false]).select("id")
    tx.from("todos").update(["done": true]).in("id", values: ["a", "b"])
    tx.from("todos").delete().eq("id", value: "c")
}

let drafts = try await client.localStore.account.query(
    "SELECT body FROM drafts WHERE id = ?", parameters: ["draft-1"]
)
try await client.localStore.device.from("settings")
    .upsert(["id": "display", "compact": true]).execute()
```

`from` 选择表。直接执行查询或传入 `select()` 会读取全部声明列，`project(*)` 会读取目标表全部声明列。关联结果来自当前账号已同步的本地数据。缺失的单值关联返回空值，多值关联返回按 ID 顺序排列的数组。用 `row.json(...)` 读取嵌套对象、数组和 JSON 字段。

- `insert` 新增一行或多行。可省略 ID，由 Rust 分配。
- `upsert` 按传入的 ID 新增或更新，只修改传入字段。
- `update`、`delete` 根据条件更新或删除。写入后链式调用 `.select(...)` 可返回所选字段。
- `eq`、`neq`、`gt`、`gte`、`lt`、`lte`、`in`、`is`、`like`、`ilike`、`contains`、`overlaps` 支持条件查询。连续调用按 AND 组合，可用 `and`、`or`、`not` 嵌套。
- `order` 排序。`limit` 限制行数。`range` 从零开始并包含首尾位置。`count()` 统计筛选结果。`single` 要求一行，`maybeSingle` 允许零行或一行。
- `watch()` 发送当前快照及后续变化。在 SwiftUI 的 `.task` 中迭代返回的序列，取消任务时结束观察。
- `get`、`getOptional`、`query`、`executeSQL`、`watch` 支持带参数的 SQLite。原生 SQL 通过 `?` 和 `parameters` 传值。
- `readTransaction` 在一个快照中执行多条查询。`writeTransaction` 在一个事务中执行读写，步骤失败时回滚。同步库还会在同一个提交内写入上传队列。
- `client.localStore.device` 在登录前可用，`client.localStore.account` 按账号隔离。两个库支持同名表，均使用上面的查询、SQL 和事务接口。一次事务使用同一个数据库。构建时已绑定账号的查询在账号切换后失效。

`client.sync.enabled()` 读取开关，`setEnabled` 修改开关，`setSubscriptions` 替换流订阅，`observeStatus` 持续报告状态。`synchronize()` 等待检查点并报告调用时队列中已确认与被拒绝的事务。`getUploadFailures()` 返回对应事务 ID、错误及出错字段，`retryFailedWrites()` 重试失败写入。SwiftUI 可直接观察 `client.sync.status`。暂停同步期间可以继续在本地读写。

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

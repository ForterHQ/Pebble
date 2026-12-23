# Pebble Swift SDK

Pebble 是面向 iOS/macOS 应用的平台 SDK，不包含 Todo、打卡或其他具体业务模型。业务集合、Schema 和云方法由宿主应用定义；SDK 只提供平台能力。

## 模块结构

```text
Sources/PebbleSDK/
├── Pebble.swift                 # 统一初始化入口
├── Auth/                        # 认证、会话、用户资料
├── Realtime/                    # Go 同步客户端桥接
├── Database/                    # 同步集合与本地 SQLite 投影
├── Functions/                   # 云方法调用
├── Storage/                     # 文件访问
└── Core/                        # 签名、协议模型、共享错误和配置
```

先运行 `make build-sync-apple` 生成 SDK 使用的 Go XCFramework。应用通过 `Pebble` 配置服务地址、认证会话和环境：

```swift
let pebble = Pebble(url: URL(string: "https://api.example.com")!)

try await pebble.auth.restoreSession()
let user = try await pebble.auth.user()

let notes = try await pebble.subscribe("notes")
try await pebble.setSyncEnabled(true)
try await pebble.database.synchronize()
let rows = try await notes.rows(in: "notes")

await notes.unsubscribe()

let observation = user.observeChanges { change in
    // 在主线程处理资料变更或登出。
}
try await pebble.realtime.start()
let result = try await pebble.functions.invoke(
    "profile.update",
    input: .object(["display_name": .string("Pebble")])
)
```

会话默认保存在应用的 Application Support 目录，按服务地址和环境隔离。可在初始化时设置 `persistSession: false` 使用内存会话。`restoreSession()` 从本地读取会话，随后可离线打开账号的 SQLite 数据。访问令牌默认有效 1 小时。SDK 在连接或请求需要时自动刷新，临时网络错误保留本地会话。退出后，本地数据库和待上传写入保留给原账号。

订阅名与服务端 YAML 中的流名对应。流可投影多个业务表，读取时传入表名。

```swift
let projectNotes = try await pebble.subscribe(
    "project_notes",
    parameters: ["project": .string(projectID)],
    priority: 1
)
let rows = try await projectNotes.rows(in: "notes")
```

`Pebble` 初始化时可通过 `syncParameters` 提供连接参数，通过 `includeDefaultStreams` 控制是否启用服务端的默认流。

## 同步开关

登录后调用 `try await pebble.syncEnabled()` 读取当前设置，调用 `try await pebble.setSyncEnabled(_:) ` 开启或暂停同步。默认暂停，设置随本机账号数据库保存，重启应用或重新登录同一账号后继续生效。

暂停时，本地 SQLite 仍可读写和观察，待上传修改会留在队列里。重新开启后，SDK 在后台补传并继续接收服务端修改。可通过 `database.syncStatuses()` 观察 `syncEnabled`、待上传事务数和连接状态。暂停时手动同步、主动请求检查点和重同步会返回 `PebbleError.syncPaused`。用户资料推送和其他 HTTP API 照常运行。

## SQLite 表和离线写入

使用 Pebble SDK 的 JSON Schema 描述本地 SQLite 表。同步列从服务端流的投影取得，`id` 由 Go 同步引擎提供。本地 SQL 查询和写事务通过 GRDB 运行。同一个 SQLite 写事务同时提交业务修改与上传队列，Go 同步引擎继续处理桶与检查点。对 raw table 使用 `writeTransaction` 执行应用定义的 SQL。

单个同步事务编码后的上限为 2 MiB。超限的新事务会整体回滚。已排队但被拒绝的事务可通过 `database.syncFailures()` 查看原始 CRUD 和原因，应用可修正数据后通过正常写入接口提交新事务。`database.triggerResync(redownload: true)` 会保留待上传数据和当前可见记录，直到下载并应用新的检查点。

发布同步规则时，`/api/sync-rules/v1/validate` 和 `/api/sync-rules/v1/deploy` 的 JSON 请求可以同时提交 `content` 和与 `replaceSchema` 相同格式的 `client_schema`。提交后会检查托管同步表的投影列，以及直接投影可确定的 SQLite 类型。

```swift
try await pebble.database.replaceSchema([
    "tables": .array([.object([
        "name": .string("notes"),
        "columns": .array([.object(["name": .string("title"), "type": .string("text")])])
    ])])
])
try await pebble.database.writeTransaction([
    DatabaseSQL("INSERT INTO notes(id,title) VALUES(?,?)", args: [.string(noteID), .string("离线笔记")])
])
let notes = try await pebble.database.query(DatabaseSQL("SELECT id,title FROM notes"))
```

### 使用 GRDB 读取本地数据

应用在目标中引入 `GRDB` 后，可以通过 `reader()` 使用 SQL、`FetchableRecord`、Query Interface 或 `ValueObservation`。首次读取直接使用当前账号的本地 SQLite。离线写入和同步下载提交后，观察会重新读取受影响的表。

```swift
import GRDB
import PebbleSDK

let reader = try await pebble.database.reader()
let titles = try await reader.read { db in
    try String.fetchAll(db, sql: "SELECT title FROM notes ORDER BY id")
}

let observation = ValueObservation.tracking { db in
    try String.fetchAll(db, sql: "SELECT title FROM notes ORDER BY id")
}.removeDuplicates()

for try await titles in observation.values(in: reader, bufferingPolicy: .bufferingNewest(1)) {
    // 用本地查询结果更新界面。
}
```

将观察任务绑定到页面和当前登录账号，退出页面或切换账号时取消任务。重新登录后调用 `reader()` 获取当前账号的 reader。写入使用 `database.execute` 或 `database.writeTransaction`，让业务数据和待上传 CRUD 在同一事务内提交。

JSON、地理坐标和多值字段在同步表里都声明为 `text`。`rows(in:)` 和 SQLite 查询返回 JSON 文本，可使用 `json_extract`、`json_each` 查询。使用 `DatabaseMutation` 时数组和对象自动编码为文本。写入 JSON 标量和绑定原生 SQL 参数时使用 `JSONValue.sqliteJSON`。例如 `try .sqliteJSON(.string("123"))` 会保留 JSON 字符串的引号，`try .sqliteJSON(.null)` 写入 JSON 文本 `null`，直接绑定 `.null` 表示 SQL NULL。

本版自动同步使用新的本地数据库文件并重新下载。旧数据库及其未上传操作保留在原文件中。

在表定义上使用 `direct: true` 可创建 SQLite 实体表。`local_only` 声明仅存本地的表。`replaceRawTables` 可配置应用自行创建的本地表映射。`syncDownloadProgress()` 返回当前检查点按优先级汇总的下载进度。

## 模块职责

- `auth` 提供邮箱/验证码、Apple OAuth、账号绑定、会话刷新、用户资料和 `AsyncStream<AuthEvent>`。认证 API 更新当前 `User` 并发送资料和会话事件。
- `realtime` 启动和停止 Go 同步客户端。客户端验证桶检查点后发布 SQLite 数据。
- `Pebble.subscribe` 创建订阅对象，对象提供 `state`、`events()`、`rows(in:)` 和 `unsubscribe()`。连接建立后可以继续增减订阅。
- 订阅在设备重启后恢复。`ttl` 以秒为单位，默认为 24 小时。`unsubscribe()` 释放当前句柄，`unsubscribeAll()` 移除同名且参数相同的订阅。
- `database` 管理本地 SQLite、离线 CRUD、写检查点和同步失败记录。`execute` 返回本地保存结果，`synchronize` 等待完整检查点，返回调用期间已提交到本地同步缓存的新增、更新和删除数量。
- `functions` 调用服务端已发布的云方法，传入 `JSONValue` 并取得 JSON 结果。
- `storage` 通过当前服务端已实现的用户资料接口上传头像 JPEG，并提供头像下载。通用文件桶/路径 API 需要服务端文件模块支持后再扩展。
- `core` 管理请求签名、环境标识、协议类型、错误和共享传输。

## 数据与环境

本地 SQLite 按服务地址、环境和账号隔离。上传使用 Pebble 会话认证。退订后，客户端在下一次完整检查点移除仅属于该订阅的行。其他已订阅桶仍包含的行继续可读。

Development/Production 由构建配置选择。Debug 请求标记 Development，Release 请求标记 Production。`Pebble.environment` 可读取当前构建环境；认证 Keychain 命名空间和本地 SQLite 缓存也按环境隔离，避免同一服务地址下两套账号或数据互相复用。SDK 只通过 `Pebble` 聚合入口提供服务模块，不保留旧 API 兼容层。

Debug 日志以 `Pebble:` 开头，覆盖连接、订阅状态、Schema、SQLite 写入和 HTTP 请求响应。日志会限制正文长度并遮蔽常见的凭证与个人信息字段。

## 验证

```sh
make test-swift
```

需要真实服务的认证和实时集成测试通过 `scripts/e2e.py` 运行。

## HTTP、HTTPS 与实时连接

Development 和 Production 均提供 HTTP API 和持续的 NDJSON 同步流。客户端沿用服务地址的 HTTP 或 HTTPS 连接，并为请求附加当前会话与签名。

业务数据变更通过 `database.execute(...)` 写入本地 SQLite。上线后，Go 客户端按序上传事务。服务端应用集合的 Create/Update/Delete 权限，通过后写入 Turso。客户端在收取覆盖该写入的检查点后确认同步。被拒绝的写入可通过 `database.syncFailures()` 查看。

服务端通过 Sync Streams YAML 配置下行授权、过滤和字段投影。`users` 由 Auth 模块管理。Schema 发布仍用于把 Development 的集合结构部署到 Production。

### Synced enum columns

A single-choice enum uses `integer` or `text` according to its server field definition. For multiple-choice enums, declare a `text` column with `logical_type` from the server schema. Use `enum_int_array` for integer codes and `enum_text_array` for text codes.

```swift
.object(["name": .string("tags"), "type": .string("text"), "logical_type": .string("enum_int_array")])
```

SQLite stores the multi-select value as JSON text, such as `[0,2]`. Synchronization sends the value as a JSON array. An empty single selection is SQL `NULL`. An empty multiple selection is `[]`.

## 获取其他用户的展示资料

`pebble.users.get` 按 ID 查单人，`getMany` 一次查询最多 50 个不同的 ID。结果只包含登录者可见的展示资料。

```swift
// SwiftUI 使用 .task 并在视图离开时自动取消观察。
.task(id: senderIDs) {
    let stream = await pebble.users.watchMany(senderIDs)
    do {
        for try await snapshot in stream { profiles = snapshot }
    } catch { loadError = error }
}
.task(id: senderIDs) {
    do { _ = try await pebble.users.getMany(senderIDs) }
    catch { loadError = error }
}
.refreshable {
    do { _ = try await pebble.users.getMany(senderIDs, policy: .remoteAndStore) }
    catch { loadError = error }
}
```

默认 `.cacheFirst` 优先读新鲜缓存。`.localOnly` 只读本地，`.remoteOnly` 直接读远端，`.remoteAndStore` 读取后保存并通知本地观察者。用 `try await pebble.users.avatar(profile)` 获取头像数据，版本变化时重新加载。缓存按登录账号隔离，5 分钟内视为新鲜，离线最多展示 24 小时。查询确认用户不可见时清理本地资料和头像。

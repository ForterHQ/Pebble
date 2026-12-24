# Pebble Android

用 Android Studio 直接打开 `dome/android`，等待 Gradle 同步后运行应用。示例工程自动引用 `sdk/android/library`。Android 使用与 iOS、鸿蒙共用的 Rust 引擎，处理 SQLite、同步、认证和服务请求。

## 构建和集成

需要 JDK 17、Rust 工具链、Android SDK 36 和 NDK 28.2.13676358。Android 最低版本为 API 26。Gradle 使用 Android Studio 的 SDK 设置，也可通过 `ANDROID_HOME` 指定 SDK。自定义 NDK 路径可设置 `ANDROID_NDK_HOME`。

```sh
rustup target add aarch64-linux-android x86_64-linux-android
cd dome/android
./gradlew assembleDebug :sdk:assembleRelease
./gradlew :sdk:publishToMavenLocal
```

- Debug APK 位于仓库根目录下的 `dome/android/build/outputs/apk/debug/dome-debug.apk`。
- Release AAR 位于仓库根目录下的 `sdk/android/library/build/outputs/aar/sdk-release.aar`，内含 arm64-v8a 和 x86_64 的 Rust 引擎。
- 宿主应用可在 `defaultConfig.ndk.abiFilters` 选择 `arm64-v8a` 和 `x86_64`，使安装包的 ABI 与 Rust 库一致。
- Gradle 应用可通过 `mavenLocal()` 集成 `implementation("com.pebble:sdk-android:0.1.0")`，依赖由 POM 声明。SDK 也可从 Gradle 工程直接集成。
- Debug Demo 默认使用 Development 和 `http://10.0.2.2:8090`。真机请在「开发连接」填写服务端局域网地址。Release 以 `-PpebbleServerURL=https://…` 指定服务地址，使用 Production。
- 按 `dome/development/README.md` 配置 Demo 的服务端表和流。客户端字段和类型在 `sdk/rust/demo/src/lib.rs` 定义。将 `todos.tag_ids` 配置为 JSON 字段，本地由 SQLite TEXT 保存 JSON 文档。

## SDK 用法

```kotlin
val pebble = Pebble(applicationContext, "https://your-server.example")
pebble.auth.restoreSession() // 从本机恢复凭证与用户，即使暂时无法联网
if (pebble.auth.currentUser == null) {
    pebble.auth.login(target = email, password = password)
}

pebble.database.configureSchema(ReplicaSchema(listOf(
    ReplicaTable("notes", listOf(ReplicaColumn("title", ReplicaColumn.ColumnType.Text))),
)))
pebble.setForeground(true)
pebble.sync.setEnabled(true)

val created = pebble.database.mutate(ReplicaMutation(
    ReplicaMutation.Action.PUT, "notes",
    values = mapOf("title" to JsonPrimitive("买牛奶")),
))
val queries = listOf(DatabaseSQL("SELECT id, title FROM notes ORDER BY id"))
val snapshot = pebble.database.readSnapshot(queries)
val updates = pebble.database.watchSnapshot(queries)
```

默认使用服务端自动订阅。初始化时可通过 `includeDefaultStreams` 和 `subscriptions` 指定已发布的流及参数。同步开关按账号保存，首次默认关闭。应用切换前后台时调用 `setForeground(true)` 和 `setForeground(false)`，销毁客户端时调用 `close()`。`sync.synchronize()` 等待检查点并返回修订号和已确认的写检查点。

`readSnapshot` 在同一 SQLite 快照读取多条查询。`watchSnapshot` 返回 Flow，可在 Compose 中随页面生命周期观察。`writeTransaction` 提交多条记录变更，`writeSqlTransaction` 提交多条 SQL。业务数据和上传队列原子写入，两种接口均返回上传事务编号。`sync.observeStatus()` 提供连接、重试和队列状态，`sync.listUploadFailures()` 提供服务端拒绝的事务详情。

退出登录立即清除有效会话。本地数据库跟随服务地址、环境和账户隔离。重新登录同一账号可继续使用原有缓存及待上传事务。默认 SQLite 和 Keystore 加密凭证使用应用私有存储，不参与备份。

卸载会清除本地会话和 SQLite。设备登记 ID 由 Android 提供的应用范围标识派生，同一签名、用户和设备重装时可沿用；系统未提供标识时使用应用私有目录中的随机 ID。

云方法通过 `pebble.functions.invoke(name, input)` 调用。写入方法在 `input.requestId` 传入业务操作 ID，重试沿用相同 ID 和参数。HTTP 返回云方法结果，业务页面通过 SQLite 观察服务端同步的变更。调用失败时，`PebbleException.Server` 提供 HTTP 状态、业务错误码、字段问题和原始响应。

## Android 的 Apple 登录

在 Apple 平台将 Android 使用的 Services ID 关联到主 App ID。填写服务端环境变量 `PEBBLE_APPLE_ANDROID_CLIENT_ID`、`PEBBLE_APPLE_ANDROID_CLIENT_SECRET` 和 `PEBBLE_APPLE_ANDROID_REDIRECT_URI`。使用 HTTPS，在 Apple 控制台登记完整回调地址。Development 的路径为 `/api/auth/v1/oauth/apple/callback`，Production 为 `/api/auth/v1/oauth/apple/callback/production`。变量可加 `_DEVELOPMENT` 或 `_PRODUCTION` 后缀以配置不同环境。启动服务后在后台启用 Apple。仅使用 Android 时，Pebble 后台的 iOS 客户端 ID 和密钥可以留空。

Demo 的回跳是 `com.pebble.demo://oauth/apple`。其他应用可用 `PEBBLE_APPLE_ANDROID_APP_REDIRECT` 配置自己的 scheme 和回跳路径。在应用中打开 `auth.prepareOAuth("apple")` 返回的 `authorizationURL`，回跳时调用 `auth.resumeAppleLogin(state)`。默认会话存储会加密保存短期授权挑战，应用进程被回收后也能处理回跳。使用 `persistSession = false` 时，应用可保留原挑战并调用 `auth.completeOAuth(challenge, state)`。

## 验证

```sh
./gradlew :sdk:testDebugUnitTest connectedDebugAndroidTest
```

在仓库根目录运行 `python3 scripts/e2e.py --android-serial emulator-5554`，将序列号替换为 `adb devices` 列出的模拟器。脚本使用临时服务验证 Swift 和 Android SDK 的同步路径。

### Synced enum columns

A single-choice enum uses `integer` or `text` according to its server field definition. For multiple-choice enums, declare a `text` column with `logical_type` from the server schema. Use `enum_int_array` for integer codes and `enum_text_array` for text codes.

```kotlin
ReplicaColumn("tags", ReplicaColumn.ColumnType.Text, logicalType = "enum_int_array")
```

SQLite stores the multi-select value as JSON text, such as `[0,2]`. Synchronization sends the value as a JSON array. An empty single selection is SQL `NULL`. An empty multiple selection is `[]`.

## 获取其他用户的展示资料

`pebble.users.get` 按 ID 查单人，`getMany` 一次查询最多 50 个不同的 ID。结果只包含登录者可见的展示资料。

```kotlin
// 从 ViewModel 加载，Compose 使用 collectAsStateWithLifecycle 观察本地快照。
val profiles = pebble.users.watchMany(senderIds)
viewModelScope.launch { pebble.users.getMany(senderIds) }

// 下拉刷新时由 ViewModel 调用。保存后 profiles 会发出新快照。
viewModelScope.launch {
    pebble.users.getMany(senderIds, policy = UserFetchPolicy.RemoteAndStore)
}
```

默认 `CacheFirst` 优先读新鲜缓存。`LocalOnly` 只读本地，`RemoteOnly` 直接读远端，`RemoteAndStore` 读取后保存并通知本地观察者。用 `pebble.users.avatar(profile)` 获取头像字节，版本变化时重新加载。缓存按登录账号隔离，5 分钟内视为新鲜，离线最多展示 24 小时。查询确认用户不可见时清理本地资料和头像。

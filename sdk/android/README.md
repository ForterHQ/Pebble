# Pebble Android

用 Android Studio 直接打开 `dome/android`，等待 Gradle 同步后运行应用。示例工程自动引用 `sdk/android/library`。Android 和 iOS 共用 Go 引擎，负责读取本地 SQLite 和传输同步数据。

## 构建和集成

需要 JDK 17、Go 1.26、Android SDK 36 和 NDK 28.2.13676358。Android 最低版本为 API 26。Gradle 使用 Android Studio 的 SDK 设置，也可通过 `ANDROID_HOME` 指定 SDK。自定义 NDK 路径可设置 `ANDROID_NDK_HOME`。

```sh
cd dome/android
./gradlew assembleDebug :sdk:assembleRelease
./gradlew :sdk:publishToMavenLocal
```

- Debug APK 位于仓库根目录下的 `dome/android/build/outputs/apk/debug/dome-debug.apk`。
- Release AAR 位于仓库根目录下的 `sdk/android/library/build/outputs/aar/sdk-release.aar`，内含 arm64-v8a 和 x86_64 的 Go 引擎。
- Gradle 应用可通过 `mavenLocal()` 集成 `implementation("com.pebble:sdk-android:0.1.0")`，依赖由 POM 声明。SDK 也可从 Gradle 工程直接集成。
- Debug Demo 默认使用 Development 和 `http://10.0.2.2:8090`。真机请在「开发连接」填写服务端局域网地址。Release 以 `-PpebbleServerURL=https://…` 指定服务地址，使用 Production。
- 开发服务器上的 `todos` 和 `tags` 应启用并发布相应同名流。Demo 的字段和类型见 `TodoRepository.kt` 中的 `TodoSchema`。将 `todos.tag_ids` 配置为 JSON 字段，本地由 SQLite TEXT 保存 JSON 文档。

如果本机需要使用镜像，可在 `dome/android/pebble-local.properties` 中设置 `pebbleGoogleMaven` 和 `pebbleGoSumDB`。后者接受 Go 的 `GOSUMDB` 格式，例如 `sum.golang.org https://goproxy.cn/sumdb/sum.golang.org`。该本机配置同时适用于 Android Studio 和命令行。

## SDK 用法

```kotlin
val pebble = Pebble(applicationContext, "https://your-server.example")
pebble.auth.restoreSession() // 从本机恢复凭证与用户，即使暂时无法联网
if (pebble.auth.currentUser == null) {
    pebble.auth.login(target = email, password = password)
}

pebble.database.replaceSchema(schema)
val subscription = pebble.subscribe("todos")
pebble.realtime.start() // 启动前台用户 SSE，并按账户开关运行同步
pebble.setSyncEnabled(true) // 用户明确开启时调用，本地首次默认关闭

val todos = pebble.database.watch(DatabaseSQL("SELECT id, title FROM todos ORDER BY id"))
val reader = pebble.database.reader()
val snapshot = reader.read(listOf(
    DatabaseSQL("SELECT * FROM todos ORDER BY id"),
    DatabaseSQL("SELECT * FROM tags ORDER BY id"),
))
val created = pebble.database.execute(DatabaseMutation("todos", "create",
    data = mapOf("title" to JsonPrimitive("买牛奶"), "status" to JsonPrimitive("open"))))
subscription.unsubscribe() // 释放这个订阅的活动句柄
pebble.realtime.stop() // 应用进入后台时停止前台连接
```

`synchronize()` 等待完整检查点，返回调用期间已提交到本地同步缓存的新增、更新和删除数量。

`reader.read(listOf(...))` 在同一 SQLite 快照读多条查询，`reader.observe(...)` 可将快照映射成应用自己的模型。观察以提交后的表版本为依据。网络状态来自 `database.syncStatuses()`。

退出登录立即清除有效会话。本地数据库跟随服务地址、环境和账户隔离。重新登录同一账号可继续使用原有缓存及待上传事务。默认 SQLite 和 Keystore 加密凭证使用应用私有存储，不参与备份。

卸载会清除本地会话和 SQLite。设备登记 ID 由 Android 提供的应用范围标识派生，同一签名、用户和设备重装时可沿用；系统未提供标识时使用应用私有目录中的随机 ID。

云方法通过 `pebble.functions.invoke(name, input)` 调用。写入方法在 `input.requestId` 传入业务操作 ID，重试沿用相同 ID 和参数。HTTP 返回云方法结果，业务页面通过 SQLite 观察服务端同步的变更。调用失败时，`PebbleException.Server` 提供 HTTP 状态、业务错误码、字段问题和原始响应。

## Android 的 Apple 登录

在 Apple 平台将 Android 使用的 Services ID 关联到主 App ID。填写服务端环境变量 `PEBBLE_APPLE_ANDROID_CLIENT_ID`、`PEBBLE_APPLE_ANDROID_CLIENT_SECRET` 和 `PEBBLE_APPLE_ANDROID_REDIRECT_URI`。使用 HTTPS，在 Apple 控制台登记完整回调地址。Development 的路径为 `/api/auth/v1/oauth/apple/callback`，Production 为 `/api/auth/v1/oauth/apple/callback/production`。变量可加 `_DEVELOPMENT` 或 `_PRODUCTION` 后缀以配置不同环境。启动服务后在后台启用 Apple。仅使用 Android 时，Pebble 后台的 iOS 客户端 ID 和密钥可以留空。

Demo 的回跳是 `com.pebble.demo://oauth/apple`。其他应用可用 `PEBBLE_APPLE_ANDROID_APP_REDIRECT` 配置自己的 scheme 和回跳路径。在应用中打开 `auth.prepareOAuth("apple")` 返回的 `authorizationURL`，回跳时调用 `auth.resumeAppleLogin(state)`。默认会话存储会加密保存短期授权挑战，应用进程被回收后也能处理回跳。使用 `persistSession = false` 时，应用可保留原挑战并调用 `auth.completeAppleLogin(challenge, state)`。

## 验证

```sh
./gradlew :sdk:testDebugUnitTest connectedDebugAndroidTest
```

真服务测试需要一个独立 Development 环境、已注册的测试账户和已发布的 `todos` 流。给 Android 测试 Runner 传 `server`、`email`、`password`。云方法用例还需要 `todos.create`，该方法接受 `title` 并返回创建记录的 `id`。

跨端测试在同一环境运行 Android 的 `PebbleSyncTest#interoperatesWithAppleSdk` 和 Swift 的 `AndroidInteropTests`。Android 增加 `interop` 参数，Swift 增加相同值的 `PEBBLE_INTEROP_MARKER`。Swift 还需要 `PEBBLE_INTEROP_FIXTURE` 指向测试用 JSON 文件，包含 `base`、`email`、`password`。

### Synced enum columns

A single-choice enum uses `integer` or `text` according to its server field definition. For multiple-choice enums, declare a `text` column with `logical_type` from the server schema. Use `enum_int_array` for integer codes and `enum_text_array` for text codes.

```json
{"name":"tags","type":"text","logical_type":"enum_int_array"}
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

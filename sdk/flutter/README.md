# Pebble Flutter SDK

Flutter 客户端通过 Dart 实现认证、签名、上下行同步和本地投影，直接访问 Pebble HTTP API。业务数据、同步游标和离线写入队列存放在应用私有 SQLite 中。Pebble 的 Swift、Kotlin 和 Go 客户端引擎无需加入 Flutter 项目。

当前开发版随仓库提供。已用 Flutter 3.50.4 和 Dart 3.14.4 验证。示例配置为 iOS 15、Android API 26，Android 使用 JDK 21、Android SDK 36 和 NDK 28.2.13676358。SQLite 和 zstd 由 Dart Native Assets 加入构建，其中 zstd 在 Android 构建时使用 NDK 工具链。iOS 示例使用 Xcode 和 CocoaPods。Web 和桌面尚未纳入发布验收。

## 接入

在应用的 `pubspec.yaml` 加入包路径。上线应用应固定到自己验收过的版本。

```yaml
dependencies:
  pebble_flutter:
    path: ../sync/sdk/flutter
```

为 iOS Runner 配置 Keychain Sharing；Android 按应用备份策略排除安全存储和存在设备身份的数据库目录。默认会话使用 `flutter_secure_storage`，业务库使用应用支持目录。传入 `persistSession: false` 可用内存会话，业务库仍然持久化。测试可注入 `MemorySessionStore`、临时目录和 HTTP 客户端。注入的 HTTP 客户端需保留响应的原始压缩字节及 `Content-Encoding`。使用 Dart `HttpClient` 时将 `autoUncompress` 设为 `false`。

登录设备在 Android 使用 `ANDROID_ID` 和应用包名派生 UUID，与 Pebble 原生 Android SDK 使用相同规则。同一设备、系统用户、包名和签名下，清应用数据或重装后可重新获得这个标识。iOS 使用独立的本机 Keychain 条目保存随机 UUID，重装时能否复用取决于该条目是否仍可读取。新版首次登录会登记平台生成的 ID，旧 Flutter 随机文件对应的设备历史仍由服务器单独保存。`deviceFields` 用于机型和 App 版本等描述字段，测试或非移动宿主可通过 `deviceIdProvider` 显式指定设备 UUID。

```dart
import 'package:pebble_flutter/pebble_flutter.dart';

final pebble = Pebble(PebbleOptions(
  baseUrl: Uri.parse('https://pebble.example.com'),
  environment: PebbleEnvironment.development,
));

final user = await pebble.auth.restoreSession() ??
    await pebble.auth.loginWithPassword(email, password);
await pebble.database.replaceSchema({
  'tables': [
    {
      'name': 'todos',
      'columns': [{'name': 'title', 'type': 'text'}],
    },
  ],
});
final snapshots = pebble.database.watch(
  const DatabaseSql('SELECT id, title FROM todos ORDER BY id'),
);
final listener = snapshots.listen(renderTodos);

await pebble.realtime.start();
await pebble.setSyncEnabled(true);
await pebble.database.execute(
  const DatabaseMutation.create('todos', values: {'title': '买牛奶'}),
);

// 页面销毁时取消监听。应用退出时关闭 Pebble 实例。
await listener.cancel();
await pebble.close();
```

上例使用服务端已发布的 `todos` 自动订阅规则。默认配置会请求这些规则。`replaceSchema()` 定义本地 SQLite 表和列，`subscribe()` 用于按需请求额外的流，例如带项目 ID 参数的任务流。

将查询流存到 State 或状态管理层，可直接绑定 `StreamBuilder<List<DatabaseRow>>`。首次订阅立即查询 SQLite。本地写入或服务端下行发布修改相关表后，SDK 在事务提交后重跑 SQL 并发出快照。JOIN、普通视图、索引扫描由 SQLite `EXPLAIN` 的读游标映射到物理表。复杂查询可传 `readsFrom` 显式声明依赖。事务回滚和未发布的下载页不会通知表观察。用 `observe([queryA, queryB])` 从同一读事务获取多个结果。

默认每个 `Pebble` 实例启动一个长期运行的 worker isolate，负责网络、会话、同步和 SQLite。宿主 isolate 提供目录、安全存储及授权回调，接收查询快照和状态。注入自定义 HTTP 客户端或流解码器时，继续在宿主 isolate 使用注入对象，SQLite 仍在独立 isolate 运行。独立进程或扩展共享数据库时需要宿主提供提交后唤醒和版本核对。

## 主要入口

| 入口 | 用途 |
| --- | --- |
| `auth` | 能力发现，邮箱、手机、匿名账号，会话恢复和刷新，资料、身份、设备、OAuth |
| `database` | Schema、SQL、批量事务、查询、观察、同步状态、写检查点与缓存维护 |
| `subscribe` | 带参数、优先级和 TTL 的同步流 |
| `realtime.start / stop` | 将长连接绑定到应用生命周期 |
| `functions.list / invoke` | 获取并调用云方法。写入方法按其输入契约提供稳定的 `requestId` |
| `storage.uploadAvatar / downloadAvatar` | 当前账号头像，JPEG 最大 1 MiB、768 × 768 |

新账号同步开关默认暂停。SQLite 离线写入仍事务性更新界面并持久入队。同步打开后可通过 `database.syncStatuses()` 和 `database.syncFailures()` 查看队列、连接状态及拒绝原因。`synchronize()` 等待调用时的未确认写入和对应检查点，有写入被服务端拒绝时抛出 `SYNC_WRITE_REJECTED`。切换账号或环境会切换本地库。退出登录后，已有待确认写入仍归原账号。

`database.diagnostics()` 返回连接、队列计数和检查点摘要。`PebbleOptions.onDiagnostic` 回调提供 HTTP 方法、端点、状态码和耗时。诊断不含业务请求内容、账号标识或凭证。

`replaceSchema` 支持托管视图、`direct`、`local_only`、索引和 `local_mappings`。raw 表通过 `writeTransaction` 创建实体表后安装映射和可选 CRUD 触发器。`table_name` 加 `synced_columns` 可自动生成投影语句，也能提供自定义 `put`、`delete` 和 `clear`。SQL 读写使用问号参数，JSON 列用 `sqliteJson(value)` 生成 JSON TEXT。

## 授权配置

调用 `auth.methods()` 按服务端的 `enabled`、`ready` 和本地平台能力开放入口。短信当前由服务端限定为 +86。应用负责提供 Apple、Google 和微信的宿主授权能力。示例包含 Apple 系统授权和 Apple Android、Google 的浏览器回跳用法。

- 使用 `auth.signInWithProvider(provider, adapter)` 登录，`auth.bindProvider(provider, adapter)` 绑定。iOS Apple 适配器把挑战的 nonce 和 state 交给系统授权，然后返回 `OAuthGrant(state, code: authorizationCode)`。
- 浏览器场景调用 `prepareOAuth` 保存挑战，再打开 `authorizationUrl`。应用冷启动先恢复会话，从已注册回跳入口接收 URI，再调用 `resumeOAuth(uri, redirect: configuredRedirect)`。绑定挑战关联原会话。
- 微信使用可选的 [Pebble Flutter 微信适配器](../flutter_wechat/README.md)，也可用宿主自己的插件提供 `OAuthAdapter`。平台 App ID、应用签名、Universal Link 和真实授权账号由部署方提供。

## 验证与升级

```sh
make test-flutter
make test-flutter-e2e
python3 scripts/e2e.py --flutter-swift
ANDROID_SERIAL=emulator-5554 python3 scripts/e2e.py --flutter-kotlin
```

真实服务测试使用临时数据目录及测试账号，覆盖离线重启、幂等上传、检查点并发、重下载、NDJSON、BSON、gzip、zstd 和无压缩。跨端测试由 Flutter 创建记录，Swift 或 Kotlin 修改，再由 Flutter 确认修改。Kotlin 运行需已启动的测试模拟器、Android SDK、JDK 和原生 SDK 的构建依赖。Swift 运行需 Xcode 和现有 Swift SDK 的构建依赖。

上线时先在 Development 验证 Schema 和账号配置。保留数据库文件可在升级失败时退回前一应用版本，缓存版本高于旧 SDK 支持范围时应使用升级前备份。兼容添加列可保留未确认请求。涉及删除或改变现有列的迁移应先等待写检查点，或由宿主提供逐版本数据迁移。原生 Swift/Kotlin 安装迁移应先完成原生队列，再导入用户自管本地表并初次同步。现有开发版尚未提供离线导入原生待确认队列的工具。

详见[实施与验收计划](../../docs/Flutter%20SDK%20实施方案.md)。

### 同步枚举列

客户端声明沿用服务端来源表的 SQLite 类型。单选 Int 对应 `integer`，单选 Text 对应 `text`。多选对应 `text`，并在列定义中声明逻辑类型，便于把本地 JSON 文本作为数组上传。

```dart
{'name': 'tags', 'type': 'text', 'logical_type': 'enum_int_array'}
```

文本多选使用 `enum_text_array`。例如使用 `sqliteJson([0, 2])` 写入本地多选列。空单选为 `null`，空多选为 `sqliteJson([])`。

## 获取其他用户的展示资料

从任务或消息拿到用户 ID 后，用 `pebble.users.get` 查询单人，或用 `getMany` 查询最多 50 个不同的 ID。SDK 返回按 ID 索引的可见资料。

```dart
// 在 initState 保存这个 Stream，交给 StreamBuilder 展示本地快照。
final profiles = pebble.users.watchMany(senderIds);
await pebble.users.getMany(senderIds); // 优先使用新鲜缓存

// 下拉刷新时，从服务端取最新资料并保存，StreamBuilder 随后收到本地快照。
await pebble.users.getMany(senderIds, policy: UserFetchPolicy.remoteAndStore);

// 只查询本地，或直接取一次远端的当前资料。
final offline = await pebble.users.get(senderId, policy: UserFetchPolicy.localOnly);
final current = await pebble.users.get(senderId, policy: UserFetchPolicy.remoteOnly);
```

头像用 `await pebble.users.avatar(profile)` 读取，可将得到的字节交给 `Image.memory`。当 `profile.avatarVersion` 改变时重新加载。缓存按登录账号隔离，默认 5 分钟内视为新鲜，离线最多展示 24 小时。查询确认用户不可见时，SDK 会移除其本地资料和头像。页面打开、回到前台或下拉时由应用调用查询，`watch` 和 `watchMany` 响应本地提交。

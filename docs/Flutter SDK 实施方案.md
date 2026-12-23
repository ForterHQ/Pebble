# Pebble Flutter SDK 实施方案

## 1. 目标与发布范围

在 `sdk/flutter` 提供 `pebble_flutter`，在 `dome/flutter` 提供 iOS 和 Android 示例。Flutter 客户端用 Dart 实现 Pebble 认证、签名、同步协议和 SQLite 投影，直接连接现有服务端。Flutter 项目无需 Pebble 的 Go、CGO、AAR 或 XCFramework。SQLite 和 zstd 使用 Dart Native Assets，Android 构建使用 NDK 28.2.13676358。凭证保护和第三方授权使用系统能力及 Flutter 插件。

正式版以 **现有 Pebble 移动客户端能力与已开放的应用接口** 为交付范围，包括账号、云方法、头像、所有本地表形态、完整双向同步、运维诊断和升级。实施阶段可以发布预览包，正式版以末尾验收矩阵全部通过为准。首批平台是 iOS 和 Android。Web 与桌面需要单独的平台存储、授权回跳和构建验收。

| 能力 | 正式版交付 |
| --- | --- |
| 接入配置 | 服务地址、显式 Development / Production、连接参数、默认流开关、国际化首选项、日志与可注入依赖 |
| 注册与登录 | 认证能力发现，邮箱和手机号密码、验证码登录、验证码注册、找回密码、匿名登录，Apple、Google、微信授权与绑定 |
| 账号管理 | 本地恢复、自动续期、退出、当前用户与资料变更、身份查询与绑解绑、密码修改、重新验证、设备与会话查询及撤销 |
| 文件与云方法 | 当前账号头像上传和下载、云方法列表和调用、结构化错误、写入方法的幂等重试 |
| SQLite | 托管视图、`direct`、`local_only`、raw table 映射和捕获触发器、Schema 替换和迁移、结构化 CRUD 或参数化 SQL 写事务、查询与响应式观察 |
| 同步 | 默认和参数化流、连接参数、TTL 和取消订阅、优先级、NDJSON 与 BSON、gzip 与 zstd、桶账本、权限撤回、安全重连、持久化上传与写检查点、失败记录、清缓存和重同步 |
| 发布与运维 | 可运行 Flutter 示例、应用接入文档、跨端测试工具、兼容性表、故障诊断、升级与回退手册 |

邮箱、手机号和第三方能力由服务端开关、就绪状态及宿主配置决定。当前短信仅支持 `+86`。头像是现有应用存储接口。通用文件桶及应用内注销账号需先有对应的 Pebble 应用路由和权限契约。管理员的集合定义、账号停用、同步规则发布及压缩通过后台管理。

事实来源为[当前协议](当前实现与协议.md)、[认证路由](../server/auth/routes.go)、[云方法路由](../server/cloudmethods/routes.go)、[同步路由](../server/sync/server/http.go)和[Swift SDK 接口](../sdk/ios/Sources/PebbleSDK)。涉及 SDK 行为差异时，先确定期望语义并增加互通用例。历史认证设计文档用于理解背景，路由和响应以当前代码为准。

## 2. 包结构与公共接口

```text
sdk/flutter/
  lib/pebble_flutter.dart
  lib/src/
    core/          配置、JSON 类型、异常、日志、时钟及取消
    transport/     HTTP、签名、SSE、NDJSON 和 BSON 编帧
    auth/          会话、身份、设备、OAuth 挑战及回跳
    database/      Schema、迁移、SQLite 事务、投影及观察
    sync/          订阅、下载、上传、检查点、恢复与状态
    functions/     已发布云方法
    storage/       当前账号头像
  test/
  integration_test/
  README.md
  CHANGELOG.md
dome/flutter/
  lib/             认证、待办、标签、账号和同步诊断页面
  integration_test/
```

| 入口 | 设计接口与返回值 |
| --- | --- |
| `Pebble` | `Pebble(options)`、`subscribe(selection)`、`setSyncEnabled(enabled)`、`close()`。实例固定服务地址和环境 |
| `auth` | `methods`、`requestCode`、`verifyCode`、`loginWithPassword`、`loginAnonymously`、`restoreSession`、`refresh`、`logout`、`currentUser`、`events` |
| `auth` 账号操作 | `getProfile`、`updateProfile`、`updateExtra`、`resetPassword`、`changePassword`、`reverify`、`identities`、`bindIdentity`、`unbindIdentity`、`devices`、`sessions`、`revokeSession`、`revokeDevice` |
| `auth` 授权 | `prepareOAuth` 返回限时挑战，`completeOAuth` 校验并消费挑战，`signInWithProvider` 和 `bindProvider` 调用已注册的宿主授权适配器 |
| `database` 查询与写入 | `replaceSchema`、`replaceRawTables`、`createRawTableCRUDTriggers`、`query`、`read`、`rows`、`watch`、`execute`、`executeBatch`、`writeTransaction` |
| `database` 同步 | `events`、`syncStatuses`、`syncDownloadProgress`、`syncStreams`、`syncPriorities`、`syncFailures`、`syncInBackground`、`synchronize`、`requestCheckpoint`、`triggerResync`、`clearCache` |
| `realtime` | `start`、`stop`，用于绑定宿主前后台生命周期。重复调用幂等 |
| `SyncSubscription` | `state`、`events`、`rows(table)`、`unsubscribe()`、`unsubscribeAll()` |
| `functions` 与 `storage` | `functions.list`、`functions.invoke`、`storage.uploadAvatar`、`storage.downloadAvatar` |

调用采用 `Future<T>`，持续状态用 `Stream<T>`。认证和同步状态流为新订阅者先发当前状态，查询观察先读当前 SQLite 快照。行采用不可变映射，SDK 提供 SQL 绑定和 JSON 文本辅助类型，宿主自行映射模型。凭证与签名密钥留在传输和会话模块内部。错误统一带类型、服务端业务码、HTTP 状态及字段问题，调试日志输出脱敏后的分类。

默认每个 `Pebble` 实例在首次调用时启动一个长期 worker isolate，负责会话、HTTP、同步协议和 SQLite。Flutter 宿主 isolate 提供应用目录、安全存储和第三方授权回调，接收状态与查询结果。注入自定义 HTTP 客户端或流解码器时，宿主执行注入对象所在的 SDK 运行时，SQLite 仍由独立 isolate 执行。

```dart
final pebble = Pebble(PebbleOptions(
  baseUrl: Uri.parse('https://api.example.com'),
  environment: PebbleEnvironment.development,
));
await pebble.auth.restoreSession();
// 宿主确认已登录后打开当前账号的数据库。
await pebble.database.replaceSchema(todoSchema);
final todos = await pebble.subscribe(const StreamSelection(name: 'todos'));
await pebble.realtime.start();
await pebble.setSyncEnabled(true);

final rows = pebble.database.watch(
  const DatabaseSql('SELECT id, title, done FROM todos ORDER BY id'),
);
await pebble.database.execute(
  const DatabaseMutation.create('todos', values: {'title': '买牛奶'}),
);
// 页面取消 rows 的监听并释放 todos，应用销毁时调用 pebble.close()。
```

`http` 提供普通及流式 HTTP，`crypto` 提供现有签名算法，`sqlite3` 提供数据库，`path_provider` 提供应用目录，`flutter_secure_storage` 提供系统凭证保护。授权适配器根据平台验证后选择插件，微信集成作为可选适配器单独编译。开发第一阶段在锁定的 Flutter/Dart 工具链上验证 iOS、Android Release 构建、SQLite JSON/触发器能力、Keychain/Keystore 和回跳，再写入依赖版本及最低系统版本。

## 3. HTTP、认证与账号

### 3.1 传输和重试

- 一个传输层处理环境头 `X-Sync-Environment`、超时与取消、错误解包、诊断关联 ID、签名及刷新。环境跟随实例，测试切换环境时创建新实例。生产凭证走 HTTPS，开发使用 HTTP 时须由宿主显式启用。
- 请求正文编码一次，以实际发送的 URI、请求头和正文执行现有签名协议。通过已有密码学库实现并复用 [Go、Swift、Kotlin 的共同签名夹具](../testdata/request-signature-v1.json)。重签后发送独立的 HTTP 请求，重试沿用原业务 ID 和请求体。签名请求禁用自动重定向。
- 区分建立连接、有限响应体和流内空闲时间，普通 API 超时与长连接独立。断网、瞬态服务端故障与限流按端点策略退避，尊重有效的 `Retry-After`。登录、发码和授权完成等有一次性副作用的请求，仅在调用方明确重试时重发。
- 使用会话代次和连接代次关联请求与回调。旧身份、旧库或旧订阅连接的迟到响应在写库和广播之前丢弃。进程恢复后以持久数据重新建立会话和连接。

### 3.2 接口覆盖

认证路由前缀为 `/api/auth/v1`。

| 用途 | 路由与处理 |
| --- | --- |
| 登录方式 | `GET /methods`，传递语言和地区。Android Apple 能力查询附 `platform=android`。根据 `enabled`、`ready`、渠道开关和宿主适配器生成可用入口 |
| 注册与登录 | `POST /challenges`、`POST /verify`、`POST /password/login`、`POST /password/reset`、`POST /anonymous`。完整保留 `challenge_id`、过期时间、冷却时间、通知语言和用途 |
| 会话 | `POST /refresh`、`POST /logout`。恢复时取回用户快照和会话凭证，首次需要联网的请求触发到期检查 |
| 资料 | `GET /me`、`POST /me/profile`、`POST /me/extra`、`GET /me/avatar`、`GET /events`。更新后采纳服务端返回的完整用户资料 |
| 身份与密码 | `GET /me/identities`、`POST /me/challenges`、`POST /me/reverify`、`POST /me/bind`、`POST /me/unbind`、`POST /me/password`。绑定、改密返回新凭证时整组替换，解绑按当前客户端行为清理会话 |
| 设备管理 | `GET /me/devices`、`GET /me/sessions`、`POST /me/sessions/revoke` 和 `POST /me/devices/revoke`。撤销当前会话时更新认证状态 |
| 第三方登录与绑定 | `POST /oauth/prepare`、`POST /oauth/complete`、`POST /me/oauth/prepare`、`POST /me/oauth/complete`，分别按公开和签名会话流程调用 |

### 3.3 持久化、失效与授权回跳

1. **会话存储。** Android 8.0 起使用 `ANDROID_ID` 和包名派生设备 UUID，iOS 将随机 UUID 保存为独立的本机 Keychain 条目。宿主 isolate 读取设备 ID，worker 通过 `DeviceInfo` 上报。旧安装文件对应的服务端记录保留原有 ID。会话凭证按服务端地址与环境保存完整凭证及关联用户快照。SQLite 目录和凭证备份策略在两个平台分别验证。内存会话模式不落盘。冷启动允许凭已有会话快照读写当前账号的本地数据，访问令牌过期时延迟到下一次联网续期。
2. **刷新与退出。** 同一会话的普通请求、SSE 和同步流复用单次刷新。新旧 refresh token 轮换采用服务端已有恢复语义，成功后整组替换，短暂故障保留会话。只有明确的不可恢复会话错误才清理本地登录状态。主动退出立即关闭旧观察与网络任务、清理本地凭证，并用捕获的旧会话快照尽力发送远程退出请求。服务端地址、环境和账号隔离，本地待上传写入归原账号。
3. **SSE。** 前台使用独立签名连接订阅 `user.updated` 和 `session.ended`。增量解析 UTF-8、心跳、CRLF 和多行 `data`。首帧或重连快照更新资料。令牌期满后刷新再重连，会话终止时收口认证和同步状态。
4. **Apple。** iOS 走系统授权，把 Pebble 挑战的 nonce 与 Apple 返回的授权码交给服务端完成。Android 复用已有浏览器准备、服务端回调和 App 回跳协议，并保存在该流程生成的校验材料。回跳须匹配已保存的挑战、环境、用途、有效期和 state。浏览器启动前保存挑战，覆盖 App 已被回收的冷启动。
5. **Google、微信。** Google 使用 Pebble 返回的授权 URL 和部署时配置的回调地址传回授权码。微信通过宿主注册的授权适配器取得回调授权码。两者均复用 Pebble 准备及完成端点，适配器负责合法回调入口的接入。服务端负责交换及校验授权码，应用包只配置公开 App ID 等所需数据。取消、拒绝、过期和重复回跳均结束当前挑战，绑定挑战校验原账号与会话。
6. **发码与语言。** 用宿主 Flutter locale 列表产生 `Accept-Language`，支持显式 `locale` 和 `region` 覆盖，显示服务端命中的语言和冷却时间。验证码用途区分登录、注册、重置、绑定与重新验证。

授权依据见 [OAuth 路由](../server/auth/oauth_routes.go)、[Apple 浏览器回调](../server/auth/apple_browser.go)、[账号路由](../server/auth/account_routes.go)与 [SSE 实现](../server/auth/events.go)。

## 4. SQLite、Schema 和写入事务

### 4.1 存储布局

业务数据、离线写入队列和同步状态存放在本机 SQLite，通过 Dart 的 `sqlite3` 包访问。每个服务地址、环境及账号组合分配单独 SQLite 文件，库内身份记录再次校验账号归属。SQLite 事务、迁移和查询在数据库所有者所在的 isolate 中串行执行。默认路径的下行页、桶账本和上传队列由同一个 worker 本地处理。一个 SQLite 文件同一时刻只有一个 SDK 实例负责同步。初始化验证所有权，关闭时停止同步并释放连接。

| 数据组 | 持久化内容与事务边界 |
| --- | --- |
| 身份与版本 | 账号标识、持久 `client_id`、数据库格式版本、Schema 定义、同步开关，每次打开校验 |
| 下行暂存 | 分桶游标、校验和、操作及进度，一页下载事务一次提交 |
| 已发布投影 | 已发布桶归属、行来源、实体数据、表版本和已应用检查点，发布事务一次提交 |
| 本地修改 | 本地可见改动、CRUD 事务及条目、单调序号、已上传待确认修改与失败记录，写入和状态转移分别原子提交 |
| 订阅与检查点 | 持久订阅、当前流映射，已请求、已接受、下行已见和已应用的写检查点，按连接与账号校验 |

### 4.2 Schema 与读取

- 接受现有 Pebble JSON Schema，生成托管视图及索引。实现 `direct`、`local_only`、`view_name`、`local_mappings`、`insert_only`、`include_metadata`、`include_old`、`include_old_only_when_changed` 和 `ignore_empty_update`。区分托管数据、SQLite 实体表和宿主自管 raw table。
- raw table 支持 `put`、`delete`、`clear` 映射与绑定、同步列和生成的 CRUD 捕获触发器。下行投影和迁移走内部写入上下文，避免回流为本地上传。映射错误回滚整次发布或 Schema 更换。
- 应用可通过只读参数化 SQL 查询，跨表读取固定 SQLite 快照。查询观察的触发条件见下节。
- JSON、多值、地理和关系按现有协议保存为 SQLite TEXT。提供显式 JSON 文本绑定，区分 SQL NULL、JSON 文本 `null`、缺省字段和数值。整数游标与事务号按 64 位范围处理，并用十进制字符串序列化回协议。
- Schema 替换使用同一 SQLite 事务验证、迁移、重建对象、更新版本并提交。可兼容的变更保留本地数据和队列。兼容添加列时保留原请求正文。移除列、改类型或更换 raw 映射涉及未确认写入时，保留原库并返回 `PENDING_WRITES`，宿主可在确认队列后再迁移。

### 4.3 查询观察

`database.watch(DatabaseSql(...))` 提供与 Swift `ValueObservation` 相同的应用层使用方式。先发出一次 SQLite 查询结果，后续在相关表提交变更时重跑查询，通过 Dart `Stream` 发出新快照。业务页面订阅查询流即可随本地数据更新，断网时也适用。

1. **识别查询依赖。** 准备只读 SQL 时收集 SQLite 的读表信息，覆盖 JOIN、子查询和视图的底层表，并将托管表映射到对应物理存储。当前 Dart `sqlite3` 接口没有公开 authorizer。实现用 SQLite `EXPLAIN` 的读游标与 `sqlite_schema` 的根页和索引归属映射来推断依赖。提供显式 `readsFrom` 作为依赖声明，无法确定依赖时在该库有已提交业务变更后重查。Schema 更换后重新解析依赖。
2. **在 SQLite 记录变化。** 托管表、direct、local-only 与参加观察的 raw table 安装表版本触发器。实际修改可见行时，触发器和行写入同事务更新版本。本地 CRUD、SQL 批量事务和检查点投影都经过同一机制。下载暂存只更新桶账本，发布到可见表后才触发对应查询。
3. **提交后重查。** 数据库 isolate 在事务成功提交后比较表版本，调度依赖相交的查询。回滚也回滚表版本，观察无需刷新。初次读取和登记观察在同一串行任务内完成，每次提交按当次已提交版本重查受影响的查询。JOIN 等查询在同一读取快照执行。注销、换库或关闭实例时结束旧查询流。
4. **连接与进程边界。** 同一应用的 UI 和其他 Dart isolate 通过同一数据库所有者写入。Swift App Group 可用 [跨进程变更信号](../sdk/ios/Sources/PebbleSDK/Database/DatabaseChangeSignal.swift)通知另一个 SDK 实例重读已提交版本。Flutter 若接入 App Extension 或共享同一文件的独立进程，需要宿主接入提交后唤醒和版本核对，再把跨进程即时观察纳入该部署的验收。

验收基线见 [Swift 查询依赖和观察实现](../sdk/ios/Sources/PebbleSDK/Database/GRDBSyncDatabase.swift)。

### 4.4 本地写入

结构化写入和 SQL 批量写入统一经过事务入口。业务数据更新、触发器采集的 CRUD、事务编号和乐观投影同事务提交。删除、空更新、`previous`、`metadata` 和 ID 生成走与现有 SDK 等价的规则。服务端对集合的 Create、Update、Delete 权限和字段约束作最终判定。

确定事务 ID 后编码实际上传正文，验证 2 MiB 限制再提交。回滚时业务行和队列均恢复，观察者仅收到已提交的变化。成功返回本地写入结果。调用方通过同步状态、失败记录或检查点关注服务端确认。

实现与夹具见 [Schema 定义](../server/sync/client/sync/schema.go)、[raw table 映射](../server/sync/client/sync/raw.go)、[SQLite 写入](../server/sync/client/sync/db.go)。

## 5. 双向同步状态机

### 5.1 生命周期与订阅

以账户会话、前台活动和账户的同步开关决定任务是否运行。新账号缓存同步默认暂停。暂停期间业务读写继续进入队列，前台用户 SSE 独立运行。恢复后启动串行上传和可取消的下载长连接。暂停时手动同步与写检查点返回 `syncPaused`。离线时连接退避，下一次恢复尝试沿用已持久化状态。`syncInBackground` 唤醒当前 Dart 运行时的同步任务，由宿主决定何时申请系统后台运行窗口。

默认流根据 `includeDefaultStreams` 决定，显式流接受 JSON 参数、0–3 优先级与 TTL，默认 TTL 24 小时。以流名及规范化参数标识同一持久订阅，运行时句柄可共享。释放句柄按现有客户端规则保留持久订阅到期，显式 `unsubscribeAll` 撤销相同选择。活跃句柄续期，进程重启恢复未过期订阅。连接建立时固定本次订阅顺序和 ID 映射，增减或到期后重连。订阅状态区分连接中、待发布、已可读、失败与已撤销。

### 5.2 下行检查点与投影

`POST /sync/stream` 提交持久 `client_id`、连接参数、已知桶游标及订阅。NDJSON 为默认格式，同时提供 BSON 选项。两个解码器共享消息模型和状态机，逐帧处理。BSON 按四字节 little-endian 长度读取并校验协议边界，NDJSON 按字节限制累积未完成行。`Accept-Encoding` 仅声明可用的流式解码器。正式版验收 identity、gzip 和 zstd，zstd 使用可在移动端增量解码的现有包。

| 帧 | 处理 |
| --- | --- |
| `snapshot` | 替换本连接目标检查点，保存桶集合、订阅映射和进度，暂存已移除桶的发布处理 |
| `delta` | 更新当前目标的桶及版本，处理新增、更新、移除的桶，替换尚未发布的旧目标 |
| `changes` | 校验顺序、边界及桶归属，事务内应用 PUT、REMOVE、CLEAR、MOVE，更新校验和和游标 |
| `publish_priority` | 校验目标版本及该优先级覆盖的桶，按 Go 端规则发布可见投影，保留完整检查点负责的删除与撤权收敛 |
| `publish` | 校验完整桶集合，应用写检查点门槛，原子提交投影、已应用进度和行变更通知 |
| `session` | 续期活跃订阅。临近到期时请求新凭证并重连，过期连接退出 |

桶校验和按现有 Go 实现处理无符号 32 位求和及线上有符号比较，`CLEAR` 替换累计值，`MOVE` 只调整账本。校验失败时丢弃受影响的下载暂存以便重拉，保持上次提交的公开数据。重连使用已提交的游标。下载游标与已发布检查点独立，上传阻塞投影时仍可续传下行。多桶提供同一条记录的情况下依照 Go 的候选行排序选出投影，完整检查点依据剩余桶决定保留或删除。

### 5.3 上行队列与确认

1. 网络恢复或本地写入提交时唤醒上传任务。按事务顺序向 `POST /sync/upload` 发送完整事务。Dart 持久化或等价保留重试用的原始请求内容。同一账号、`client_id`、事务号与内容由服务端幂等收据识别。
2. 收到成功后将本地事务从待上传移到已上传待确认状态。收到 `413` 或带结构化业务拒绝的 `422` 时归档原 CRUD 与错误，完成队列状态变更并继续后续事务。连接中断和临时故障后重试原事务。认证失败先按会话状态处理。无法识别的协议错误保留队首并暴露诊断。
3. 队列排空后申请 `POST /sync/checkpoint-request`。保留请求编号、服务端接受编号和捕获时的 CRUD 序号。请求往返期间存在更新的写入序号时，让后续上传申请新检查点。使用服务端实际接受的编号作为门槛。连接重建时按服务端行为重新确认已有申请。
4. 下行完整检查点回传 `accepted_write` 并覆盖本地目标后，原子更新可见投影，释放已确认的乐观修改。部分发布按现有优先级零规则进行。服务端已经提交而响应丢失、客户端在上传收据落盘前退出、检查点应答或下行丢失等情况均可从持久记录恢复。
5. `requestCheckpoint` 返回可等待的请求句柄。手动 `synchronize` 等待开始时捕获的未确认写入及其完整检查点，返回调用期间已提交的行更新及删除统计。该范围内有写入被拒时返回 `SYNC_WRITE_REJECTED`，后续写入继续按各自的检查点确认。等待支持超时及关闭取消。

### 5.4 重同步与诊断

通过状态流报告连接、上传、重试、未确认事务数、失败数、桶及优先级进度、流状态和最后错误。诊断可导出绑定到指定账号和环境的脱敏摘要，凭证、验证码、签名头和业务请求体留在日志系统之外。

`triggerResync` 支持重放现有游标或丢弃下载进度重拉，保留当前可见记录与待确认写入直至新检查点发布。`clearCache` 对应现有软清理、硬清理和保留本地表的选项。检测到未确认写入时须由调用方显式传递 `discardPending` 才允许丢弃。清理及重同步与上传和发布串行执行。

协议定义见 [字段与限制](../server/sync/protocol/protocol.go)、[流解码](../server/sync/protocol/stream_decode.go)、[BSON](../server/sync/protocol/bson.go)、[接收](../server/sync/client/sync/stream.go)、[上传](../server/sync/client/sync/upload.go)、[订阅](../server/sync/client/sync/subscriptions.go)和[缓存维护](../server/sync/client/sync/reset.go)。

## 6. 云方法与头像

- `functions.list` 访问签名的 `GET /api/cloud/v1/methods`，`functions.invoke` 访问 `POST /api/cloud/v1/call`。保留结果 JSON、HTTP 状态、服务端业务码、字段问题和超时信息。写入方法由宿主为一次业务操作提供持久 `requestId`。遇到结果未知时使用原 ID 和原参数恢复。方法结果返回调用方，业务表变化由正常下行同步发布给观察者。
- `storage.uploadAvatar` 通过当前用户的资料接口上传 Base64 编码 JPEG，按服务端现有 JPEG 限制校验最大 1 MiB 和 768 × 768。`storage.downloadAvatar` 读取签名的 `GET /api/auth/v1/me/avatar`，返回字节与媒体类型，将未设置头像映射为可识别的业务结果。更换账号或退出后拒绝交付旧账号在途结果。

详见 [云方法开发手册](云方法开发手册.md)与[头像接口](../server/auth/profile.go)。

## 7. 升级、发布与回退

1. **新接入应用。** Flutter 创建独立本地库，安装 Schema 后从当前服务端全量同步。Swift、Kotlin 和 Flutter 可同时访问同一环境。CI 记录验证过的 Pebble 提交或版本、Flutter/Dart 版本、iOS 和 Android 最低系统版本及架构。
2. **Flutter 自身升级。** 以 SQLite 版本和逐版本迁移管理缓存，测试从每个支持的旧版本升级后数据、待上传队列、会话归属和检查点单调性。完整事务结束后再推进格式版本。迁移失败应可按原版本重新打开并继续恢复。
3. **已发布原生 App 原地换 Flutter。** 先盘点对应线上版本的库格式、账号身份、凭证和队列。推荐过渡版本完成队列上传并等待完整确认，另行导入用户自管的本地表，再开启 Flutter 初始同步。若产品要求离线切换，交付前增加逐源版本验证的独立迁移器，导入原 `client_id`、事务号、相同请求内容、乐观写入和检查点序号。迁移要用同账号验证重放与去重，分配旧库独占窗口，成功后才切换数据库所有者。两套引擎避免同时使用同一个 `client_id` 上传。
4. **灰度与回退。** 使用独立 Development 环境验收，再按宿主发布渠道灰度。切回原生 SDK 前，优先完成 Flutter 队列确认。无法联网时保留 Flutter 库和会话归属，按项目迁移契约确定继续运行或导出队列。清除缓存的操作保留显式的数据丢弃入口。

## 8. 实施里程碑

| 阶段 | 交付 | 通过条件 |
| --- | --- | --- |
| M0 协议基线与工具链 | 列出当前端点及错误语义，采集脱敏协议和 SQLite 夹具，锁定 Flutter 工具链 | 两个移动平台 Release 构建，SQLite JSON/触发器、流式 HTTP、凭证存储测通 |
| M1 平台接入 | 认证与资料、设备会话、所有授权适配器、头像、云方法、SSE | 各配置渠道在隔离 Pebble 环境完成登录与绑定，第三方真机授权及账号隔离通过 |
| M2 SQLite | Schema、托管/direct/local/raw、SQL 读写、响应式观察、数据库版本迁移 | 同一输入下与原生 SDK 的可见行和队列一致，观察只接收提交后的变化 |
| M3 下行 | 默认及参数流、NDJSON 和 BSON、校验和、投影与进度 | Go 夹具和真实服务覆盖多桶、撤权、优先级、压缩、断线与冷启动 |
| M4 上行与恢复 | 持久队列、写检查点、失败档案、暂停、清理和重同步 | 注入请求丢失和进程中断后，结果收敛且无重复服务端写入 |
| M5 发布 | Flutter 待办示例、版本化包、接入及升级说明、CI | 完成下面的验收矩阵，运行 Flutter ↔ Swift 和 Flutter ↔ Kotlin 双向互通 |

示例复用同一 Development 环境的 `todos`、`tags` 模型。页面包含登录注册、待办列表与编辑、标签、用户资料和头像、身份与设备管理、同步状态与失败详情。集成测试通过独立服务和测试账号执行，复用 [现有端到端脚本](../scripts/e2e.py) 的临时数据目录、SMTP 和服务启动方式。第三方平台回跳另用该平台授权账号和真机验收。

## 9. 验收矩阵

| 领域 | 必验场景 | 判定 |
| --- | --- | --- |
| 认证 | 邮箱和手机号密码/验证码、注册、找回、匿名及账号升级、语言覆盖、限流与过期 | 服务端能力驱动入口，挑战用途匹配，绑定后按服务端结果持有同一账号的有效会话 |
| OAuth | iOS Apple、Android Apple 浏览器、Google、微信，登录与绑定、用户取消、冷启动回跳、重复回跳、关联会话已变更 | 有效授权仅完成一次，临时挑战不会进入其他环境或账号 |
| 会话 | 并发刷新、刷新响应丢失、过期离线启动、退出、撤销、服务端停用、SSE 重连 | 临时故障可恢复，终态退出，旧响应无法写入当前账号 |
| 日志和存储 | 安装与重装、内存模式、换服务地址、环境和账号、系统备份策略 | 凭证和数据库按约定隔离，日志经过脱敏 |
| SQLite | 托管视图、direct、本地表、raw 映射、SQL 多语句事务、JSON NULL、索引、观察、失败回滚、换库 | 可见行及 CRUD 与基准一致，未提交写入对观察不可见 |
| 查询观察 | 首次读取，离线写入，SQL 提交和回滚，远端检查点落库，JOIN 的任一表变化，连续提交和切换账号 | 相关表提交后自动发出一致快照，已知无关表变更无需重查，断网、本地和同步写入更新同一查询流 |
| 下行 | 两种帧格式、分片与多字节、gzip 和 zstd、坏帧、坏校验和、分页续传、CLEAR/MOVE、多桶、优先级、退订和撤权 | 以已提交游标恢复，仅发布通过验证的检查点，授权范围收敛 |
| 上行 | 离线写重启、并发入队、上传回执丢失、413、422、会话刷新、队列与检查点竞态 | 服务端写入无重复，拒绝可查询，确认前保留相应的本地修改 |
| 维护 | 持久同步开关、软/硬清理、丢弃确认、重同步、迁移失败、兼容版本升级 | 支持的升级可续传，恢复默认保留待上传记录 |
| 云方法与文件 | 方法列表、查询、写入后响应丢失、幂等参数冲突、字段错误、头像下载缺失及上传边界 | 业务语义与服务端一致，观察通过同步看到云端变化 |
| 互通与性能 | Flutter ↔ Swift、Flutter ↔ Kotlin 双向写同一账号，另测多账号和两环境。覆盖大快照、长队列及低速网络 | 可见记录收敛且账号隔离。记录首批可读耗时、完整同步耗时、峰值内存与队列吞吐，M0 在目标设备确定对照基线及发布阈值 |
| 交付 | iOS、Android Release 安装，示例从空库接入，应用按公开文档集成 | 公共 API、兼容性、构建、授权配置与升级说明齐全 |

CI 分为纯 Dart 协议回放与单元测试、SQLite 实库事务测试、真服务端端到端，以及双平台设备集成四层。每层的失败结果定位到账号、订阅、事务或检查点关联 ID。使用现有 [Go 同步用例](../server/sync/client/sync/sync_test.go)、[Schema 用例](../server/sync/client/sync/schema_test.go)和 [Swift 跨端用例](../sdk/ios/Tests/PebbleSDKTests/AndroidInteropTests.swift) 验证行为一致性。

## 10. 开发版接入与验证

实际包入口、Native Assets 构建要求、授权回跳和测试命令见 [SDK 接入说明](../sdk/flutter/README.md)、[待办示例](../dome/flutter/README.md) 和 [可选微信适配器](../sdk/flutter_wechat/README.md)。

| 验证 | 当前结果 |
| --- | --- |
| SQLite 观察 | 首次快照、JOIN、无关表过滤、回滚、下行发布、raw 映射与兼容迁移通过 |
| 真实 Pebble 服务 | 默认 worker 的自动订阅 CRUD、离线队列恢复、账号隔离、上传回执丢失重试、写入拒绝、并发写检查点、重下载、双帧格式、三种压缩及 SSE 更新通过 |
| 跨端 | Flutter、Swift、Kotlin 通过真实服务双向写入并观察结果 |
| Android | Release 构建和模拟器冷启动通过。默认 worker 分两次启动验证系统安全存储、SQLite 离线数据和查询观察 |
| iOS | 无签名 Release 构建通过。默认 worker 的安全会话恢复、离线 SQLite 和提交后查询监听通过 iOS 模拟器测试。真机签名安装待部署签名 |
| 第三方授权 | Apple 浏览器和微信冷启动回跳通过模拟授权测试。Apple、Google、微信真实登录与绑定需在已注册应用和授权账号上验收 |

已发布原生安装的离线队列迁移、共享数据库的跨进程通知及目标设备性能基线按宿主部署继续验收。

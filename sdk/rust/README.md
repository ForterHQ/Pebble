# Pebble Rust SDK

应用依赖工作区中的 `pebble`，通过 `pebble::Client::open(options, platform).await` 建立客户端。iOS 的 `PebbleSDK` 使用 UniFFI 调用同一入口。Swift 接入示例见 [iOS SDK](../ios/README.md)。

## 模块职责

| Crate | 职责 |
| --- | --- |
| `pebble` | 客户端、账号切换、生命周期、会话写入队列、数据入口 |
| `pebble-core` | 设备 ID、安装代次、平台存储契约和凭证封装 |
| `pebble-transport` | HTTP、请求签名、会话刷新、事件流与错误解析 |
| `pebble-auth` | 登录注册、验证码、OAuth、资料与密码操作 |
| `pebble-model` | 模型契约、字段谓词、变更集和冲突基线 |
| `pebble-database` | SQLite、查询编译、事务、本地 Schema 和观察 |
| `pebble-sync` | 投影和关联校验、同步流、离线队列、上传及检查点 |
| `pebble-users` | 用户资料与持续观察 |
| `pebble-functions` | 云方法列表与调用 |
| `pebble-bindings` | 平台绑定、类型转换和原生存储回调 |

## 初始化

`Options` 包含 `config`、`directory`、`schema`、`enabled_by_default` 和 `streams`。应用为每个服务地址和环境分配独立的绝对路径及存储命名空间。`Platform` 提供设备描述、实现 `core::installation::Storage` 的存储对象及可选的会话监听器。

存储实现需要区分读不到某个键与暂时无法访问存储。将 `device`、`installation` 和 `session` 保存至系统安全存储，将 `preferences` 保存至应用偏好，将 `marker` 保存至排除备份的本地文件。客户端在打开时恢复有效登录，安装标记不一致时清除旧会话并使用新的本地目录。

## 认证与资料

```rust
use pebble::auth::{Destination, OtpPurpose, UserUpdate};

let auth = client.auth();
let challenge = auth.send_otp(Destination::Email(email), OtpPurpose::SignIn).await?;
auth.verify_otp(&challenge, &code).await?;
client.flush_session().await?;

auth.update_user(UserUpdate::Profile {
    name: Some("小林".into()),
    extra: [("department".into(), "设计".into())].into(),
}).await?;
client.flush_session().await?;
```

`send_otp` 返回绑定客户端、会话和用途的凭据。注册调用 `sign_up`，绑定调用 `link_identity`，找回密码调用 `reset_password`。资料只接受 `UserUpdate::Profile`、`Avatar` 和 `RemoveAvatar`。修改密码需先调用 `reauthenticate` 或 `reauthenticate_with_password`，再调用 `change_password`。凭证由后台串行写入，`flush_session().await` 等待持久化并报告存储错误。

调用 `client.set_foreground(active).await` 更新前后台状态。退出使用 `client.auth().sign_out().await`，等待凭证清理后再关闭。释放客户端使用 `client.close()`。iOS 封装自动处理生命周期和持久化等待。

## 数据与同步

在后台下载 `models.rs`，或用 `pebble models generate --language rust --schema pebble.schema.json -o models.rs` 生成。应用需要依赖 `pebble`、开启 derive 的 `serde` 以及 `serde_json`。在 `Options.schema` 中传入从同一个清单反序列化的 `sync::Schema`。

```rust
use pebble::Direction;
use models::Note;

let db = client.database();
let note = db.insert(&Note {
    field_title: Some("整理资料".into()),
    field_done: Some(false),
    ..Default::default()
}).await?;
let open = db.from::<Note>()
    .filter(Note::FIELD_DONE.eq(false))
    .order(Note::FIELD_TITLE, Direction::Asc)
    .limit(20)
    .fetch().await?;
let updated = db.update(&note, |next| next.field_done = Some(true)).await?;
let receipt = db.delete(&updated).await?;
```

`get::<Note>(id)` 返回可选值，`insert_many` 原子新增一批记录，`transaction` 支持跨表组合 `insert`、`update` 和 `delete`。更新只检查发生变化的字段。`from::<Note>().watch().await?` 创建订阅，`next().await?` 返回初始列表和已提交的快照，`cancel()` 结束观察。数据、离线队列和事务依赖一同提交。账号切换后旧查询失效。

`local_store().device(schema)` 打开设备共享库，`local_store().account(generation, schema)` 打开指定登录代次的账号库。两个库独立迁移，通过 `ModelDatabase::local(&db)` 获取模型操作入口。`set_sync_enabled` 设置同步开关，`set_streams` 修改订阅，`synchronize_with_report` 等待检查点并返回确认和拒绝的事务编号。

`users().get` 读取公开资料，`users().watch` 订阅当前账号可见的用户信息。`functions().list` 和 `functions().invoke` 列出并调用云方法。

## 构建与验证

Rust 最低版本是 1.87。以下命令从仓库根目录运行。

```sh
make test-rust
make test-swift
python3 scripts/e2e.py --android-serial DEVICE_SERIAL

rustup target add aarch64-linux-android x86_64-linux-android
(cd dome/android && ./gradlew :sdk:assembleRelease assembleDebug)
```

Apple 构建生成 iOS ARM64 真机、ARM64 和 x86_64 模拟器，以及 ARM64 和 x86_64 macOS 切片。Android AAR 在 `sdk/android/library/build/outputs/aar`，Swift Package 位于 `sdk/ios`。

鸿蒙需要 DevEco Studio 的 OHOS NDK 和 CMake。构建原生库后在 DevEco 打开 `dome/harmony`。命令行也可在该目录执行 `ohpm install --all` 和 `hvigorw -p product=default assembleHar assembleHap`。

```sh
rustup target add aarch64-unknown-linux-ohos
export OHOS_NDK_HOME=/path/to/sdk/default/openharmony/native
sdk/rust/build-native.sh harmony sdk/harmony/har/libs/arm64-v8a
```

鸿蒙 Demo 在倒数日页面提供系统通知授权入口。Rust 生成提醒时间和内容，系统代理按时间接收最近的 30 条提醒。Demo 的服务端表与同步流配置见 [开发环境](../../dome/development/README.md)。

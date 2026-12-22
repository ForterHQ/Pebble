# Pebble

[English](README.en.md) · 简体中文

**一个可执行文件，跑起离线优先应用的后端。**

Pebble 是一个可自托管的开源 Go 后端。一个 `pebble` 可执行文件内置 Turso 数据库、双向同步、用户认证、JavaScript 云方法和中文管理后台。一条命令即可启动，无需单独部署数据库服务或后台前端。

用 Swift、Kotlin 或 Flutter SDK 接入应用。用户断网时仍可读写本地 SQLite，重新联网后，SDK 会上传待同步的写入，并下载用户有权访问的变更。

## 功能

- **双向数据同步**。移动端使用 SQLite 保存应用数据和待上传事务。服务端用 Turso 记录变更，通过 NDJSON 同步流发送数据和检查点。iOS 和 Android 共用 Go 同步引擎。
- **集合与权限**。在管理后台定义数据结构和 CRUD 权限，并用 Pebble Sync Streams 控制同步行的范围与字段投影。设备可按业务参数订阅数据流。
- **认证与会话**。支持邮箱密码、邮箱验证码和 Apple 登录。SDK 负责会话恢复与刷新，前台连接可通过 SSE 接收账号事件。
- **开发与生产环境**。同一个实例提供独立的 Development 和 Production 环境，共享管理员域。可在开发环境验证集合结构，再部署到生产环境。
- **业务扩展**。在后台编写、试跑和发布 JavaScript 云方法，授权它们访问指定集合。单次调用中的集合写入共享事务，写入方法可用 `requestId` 支持重试。Go 服务也提供生命周期钩子。

## 启动服务端

已有 `pebble` 可执行文件时，直接运行 `./pebble serve`，然后打开 [管理后台](http://127.0.0.1:8090/_/)。运行数据默认保存在 `./_db`。

从源码构建需要 Go 1.26、Make 和支持 CGO 的 C 编译器。

```sh
git clone https://github.com/ForterHQ/Pebble.git
cd Pebble
make build
./bin/pebble serve
```

1. 打开 [管理后台](http://127.0.0.1:8090/_/)，按提示创建首位超级管理员。
2. 在 Development 环境创建业务集合并配置 API 规则。
3. 在「数据集合 → 编辑集合 → API 规则 → 同步规则」启用并发布客户端需要的流。新集合默认关闭同步。
4. 启动移动端示例，登录测试账号并开启同步。用模拟器或真机体验离线编辑及重新联网后的同步。

| 配置 | 用途 |
| --- | --- |
| `--http` / `PEBBLE_HTTP_ADDR` | 指定监听地址。命令行参数优先，默认 `127.0.0.1:8090`。局域网真机调试可监听 `0.0.0.0:8090`，应用连接开发电脑的局域网 IP。 |
| `PEBBLE_DATA_DIR` | 指定数据目录，默认 `./_db`。首次部署使用空目录。 |
| `PEBBLE_SYNC_STREAMS` | 从 YAML 加载同步规则。启用后，文件管理的规则在后台为只读。 |

## 运行移动端示例

**iOS** 需要 macOS、Xcode 和 Swift 6.1+，示例面向 iOS 17+。在仓库根目录运行 `make build-sync-apple` 生成 XCFramework，再用 Xcode 打开 `dome/ios/SyncDemo.xcodeproj`。使用真机时，在 Xcode 中选择自己的签名团队。Swift SDK 通过 GRDB 查询、观察和写入本地 SQLite。详见 [Swift SDK 文档](sdk/ios/README.md)。

**Android** 用 Android Studio 打开 `dome/android/`。构建需要 JDK 17、Go 1.26、Android SDK 36 和 NDK `28.2.13676358`，应用最低支持 API 26。Debug 示例在模拟器中默认连接 `http://10.0.2.2:8090`。详见 [Android SDK 文档](sdk/android/README.md)。

**Flutter** 从 `dome/flutter/` 启动待办示例。SDK 直接访问 Pebble HTTP API，通过 Dart Stream 观察 SQLite 提交后的查询结果。详见 [Flutter SDK 接入文档](sdk/flutter/README.md)和 [示例配置](dome/flutter/README.md)。

待办示例依赖 `todos` 和 `tags` 集合及相应的同步流。按 SDK 文档配置字段和流后，三个示例可连接同一个 Development 环境。

## 仓库结构

| 目录 | 内容 |
| --- | --- |
| [`server/cmd/pebble`](server/cmd/pebble) | Go 服务入口，路由到独立环境与公共管理员域。 |
| [`server/sync`](server/sync) | 同步服务、协议、规则和移动端共用的同步引擎。 |
| [`server/pebble`](server/pebble) | 服务端应用核心与内置管理后台。 |
| [`sdk/`](sdk) · [`dome/`](dome) | Swift、Kotlin、Flutter SDK 和对应的示例应用。Flutter 微信授权提供独立适配器。 |
| [`business/`](business) | JavaScript 云方法示例、类型定义和 Go 扩展接入说明。 |

## 文档与验证

- [项目总体方案](docs/Pebble项目总体方案.md) · [管理后台使用手册](docs/管理后台使用手册.md)
- [当前实现与同步协议](docs/当前实现与协议.md) · [云方法开发手册](docs/云方法开发手册.md)

```sh
make test        # Go 测试
make test-swift  # 构建 XCFramework 并运行 Swift 测试，需要 Xcode
make test-e2e    # 用临时数据目录验证 Swift、HTTP、Turso 和本地 SQLite，需要 Xcode 与 Python 3
make test-flutter
make test-flutter-e2e
```

## 许可证

Pebble 的原创代码以 [MIT 许可证](LICENSE) 发布。随附的第三方代码和资源保留各自的许可证与署名，详见 [第三方声明](THIRD_PARTY_NOTICES.md)。

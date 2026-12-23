# Pebble Flutter 待办示例

使用仓库中的 [Pebble Flutter SDK](../../sdk/flutter/README.md)。按 [WithDay Development 配置](../development/README.md) 配置集合，启用并发布对应的自动订阅规则。Flutter 不手动订阅服务端同步流；登录后在「我的」中打开本机同步开关即可开始同步。

```sh
flutter pub get
flutter run --dart-define=PEBBLE_URL=https://pebble.example.com
```

Debug 开发构建在登录页和待办页右上角提供「服务器地址」。输入完整的 HTTP 或 HTTPS 地址后点「保存并切换」。应用会记住地址，重启后继续使用。点「恢复默认」会清除覆盖值，回到 `PEBBLE_URL`。省略 `PEBBLE_URL` 时，Android 模拟器默认 `http://10.0.2.2:8090`，iOS 模拟器默认 `http://127.0.0.1:8090`。真机连接本地服务器时，填写手机可访问的地址。

切换时应用重新读取目标服务器的登录方式和本地会话。各服务器的 SQLite 数据和待同步队列按地址分别保存。Profile、Release 和 Production 构建由 `PEBBLE_URL` 指定 HTTPS 地址。Production 构建加 `--dart-define=PEBBLE_PRODUCTION=true`。

示例根据服务器配置提供密码登录、验证码登录、注册、找回密码及第三方入口，也支持待办和标签、资料头像、身份、设备与会话，以及同步开关和失败记录。

## 授权

- iOS Apple 使用示例中的系统授权适配器。为实际 Bundle ID 在 Apple Developer 配置 Sign in with Apple，并用包含该 capability 的配置签名。启动时加 `--dart-define=PEBBLE_APPLE=true`。
- Android Apple 使用 Pebble 的服务器回调。配置 `PEBBLE_APPLE_ANDROID_CLIENT_ID`、`PEBBLE_APPLE_ANDROID_CLIENT_SECRET`、`PEBBLE_APPLE_ANDROID_REDIRECT_URI` 和 `PEBBLE_APPLE_ANDROID_APP_REDIRECT=com.example.pebble://oauth/apple`。HTTPS 回调路径在 Development 为 `/api/auth/v1/oauth/apple/callback`，在 Production 追加 `/production`。启动时加 `--dart-define=PEBBLE_APPLE=true`。
- Google 将 `--dart-define=PEBBLE_GOOGLE_CALLBACK=https://<你的域名>/<回跳路径>` 指向宿主 App Link 或 Universal Link。配置好关联域名、应用签名及路由，使注册的 Google 重定向 URI 将授权码和 state 交给该入口。按部署域名配置 Android intent filter 与 iOS Associated Domains。
- 需要微信登录的宿主可加入 [可选微信适配器](../../sdk/flutter_wechat/README.md)，完成应用注册后接到登录和绑定按钮。

## 构建

Android Release 的构建进程使用 JDK 21。Flutter 示例仍以 Java 17 为编译目标。

```sh
flutter build apk --release --dart-define=PEBBLE_URL=https://pebble.example.com
flutter build ios --release --no-codesign --dart-define=PEBBLE_URL=https://pebble.example.com
```

示例 Android Release 使用开发签名配置。提交应用商店前替换为发行签名。iOS 无签名产物用于构建验收，设备安装需要签名。

## 设备测试

`flutter test -d <device> integration_test/local_account_test.dart` 使用设备上的安全存储和 SQLite，在默认 worker 路径验证会话恢复、离线记录和提交后的查询流。也可用相同的 `--dart-define=PEBBLE_DEVICE_TEST_ID=<id>` 分两次运行。第一次加 `--no-uninstall --dart-define=PEBBLE_DEVICE_TEST_PHASE=prepare` 保留测试应用及其数据，停止应用进程后第二次设置 `--dart-define=PEBBLE_DEVICE_TEST_PHASE=verify`。注入的 HTTP 客户端仅用于创建和清理测试会话。

`flutter test -d <device> integration_test/device_identity_test.dart` 检查不同服务器的登录请求使用同一个平台设备 ID。在专用模拟器上可用 `--no-uninstall --dart-define=PEBBLE_PRINT_DEVICE_TEST_ID=true` 取得基线，再在清应用数据或重装后运行同一用例，传入 `--dart-define=PEBBLE_EXPECTED_DEVICE_ID=<基线>` 验证。

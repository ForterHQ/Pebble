# Pebble Flutter 微信授权

这是 Flutter SDK 的可选适配器，用于调用宿主安装的微信客户端。`pebble_flutter` 的 SQLite、同步和其他认证功能无需此包。

在宿主项目加入 `pebble_flutter_wechat` 路径依赖。使用微信开放平台为 iOS Bundle ID、Android 包名和签名注册移动应用。按 Fluwx 配置应用的 `app_id`、Android 冷启动入口和 iOS Universal Link。在 Pebble 对应环境配置并启用微信提供者。微信 AppSecret 存在服务端配置中。

```dart
import 'package:pebble_flutter_wechat/pebble_flutter_wechat.dart';

await pebble.auth.restoreSession();
final wechat = PebbleWechatAuth(pebble.auth);
await wechat.register(appId: appId, universalLink: universalLink);
await wechat.resume();

// 由宿主登录按钮调用。
final user = await wechat.authorize();
// 由已登录用户的绑定按钮调用。
// await wechat.authorize(binding: true);
```

宿主用 `auth.methods()` 和 `wechat.isInstalled` 决定是否展示入口。SDK 保存一次性授权挑战，适配器用微信回传的 state 匹配挑战，随后交由 Pebble 服务端交换授权码。`resume()` 用于冷启动恢复，已登录绑定应先恢复原会话。取消和拒绝返回空值。真正的登录和绑定需用完成开放平台注册的应用及真机验收。

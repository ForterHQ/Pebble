import 'dart:async';
import 'dart:typed_data';

import 'package:image_picker/image_picker.dart';
import 'package:material_ui/material_ui.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

import 'mobile_oauth.dart';

Map<String, Json> readyMethods(Json? capabilities) => {
  for (final method
      in (capabilities?['methods'] as List? ?? const []).whereType<Json>())
    if (method['enabled'] == true && method['ready'] == true)
      method['key'] as String: method,
};

class AccountPage extends StatefulWidget {
  const AccountPage({required this.pebble, required this.oauth, super.key});

  final Pebble pebble;
  final MobileOAuth oauth;

  @override
  State<AccountPage> createState() => _AccountPageState();
}

class _AccountPageState extends State<AccountPage> {
  AuthClient get auth => widget.pebble.auth;
  late final StreamSubscription<PebbleUser?> _authEvents;
  late Future<List<List<Json>>> _account;
  late Future<Uint8List> _avatar;
  late final Future<Json> _methods;
  bool _busy = false;

  @override
  void initState() {
    super.initState();
    _methods = auth.methods();
    _reload();
    _authEvents = auth.events.listen((user) {
      if (!mounted) return;
      if (user == null) {
        Navigator.of(context).popUntil((route) => route.isFirst);
      } else {
        setState(() {});
      }
    });
  }

  @override
  void dispose() {
    unawaited(_authEvents.cancel());
    super.dispose();
  }

  void _reload() {
    _account = Future.wait([
      auth.identities(),
      auth.devices(),
      auth.sessions(),
    ]);
    _avatar = widget.pebble.storage.downloadAvatar();
  }

  Future<void> _run(Future<void> Function() operation) async {
    setState(() => _busy = true);
    try {
      await operation();
      if (mounted && auth.currentUser != null) setState(_reload);
    } catch (error) {
      if (mounted) {
        ScaffoldMessenger.of(context)
            .showSnackBar(SnackBar(content: Text('$error')));
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<String?> _prompt(
    String title, {
    String? initial,
    bool secret = false,
  }) {
    var value = initial ?? '';
    return showDialog<String>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(title),
        content: TextFormField(
          autofocus: true,
          initialValue: initial,
          obscureText: secret,
          onChanged: (text) => value = text,
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () {
              if (value.trim().isNotEmpty) {
                Navigator.pop(context, secret ? value : value.trim());
              }
            },
            child: const Text('继续'),
          ),
        ],
      ),
    );
  }

  Future<void> _reverify() async {
    try {
      final password = await _prompt('输入当前密码', secret: true);
      if (password == null) throw const PebbleException('CANCELLED', '已取消验证');
      await auth.reverify(password: password);
    } on PebbleException catch (error) {
      if (error.code == 'CANCELLED') rethrow;
      if (!mounted) return;
      final identity = await _prompt('使用已绑定的邮箱或手机号重新验证');
      if (identity == null) rethrow;
      final challenge = await auth.requestCode(
        channel: identity.startsWith('+') ? 'phone' : 'email',
        target: identity,
        purpose: VerificationPurpose.reverify,
      );
      if (!mounted) return;
      final code = await _prompt('输入验证码');
      if (code == null) rethrow;
      await auth.reverify(challenge: challenge, code: code);
    }
  }

  Future<void> _bind(String channel) async {
    final target = await _prompt(channel == 'email' ? '绑定邮箱' : '绑定手机号（+86）');
    if (target == null || !mounted) return;
    final challenge = await auth.requestCode(
      channel: channel,
      target: target,
      purpose: VerificationPurpose.bind,
    );
    if (!mounted) return;
    final code = await _prompt('输入验证码');
    if (code != null) await auth.bindIdentity(challenge, code);
  }

  Future<void> _confirm(
    String description,
    Future<void> Function() action,
  ) async {
    final approved = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(description),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, true),
            child: const Text('确认'),
          ),
        ],
      ),
    );
    if (approved == true) await action();
  }

  Widget _row(
    String title,
    String detail, {
    String? action,
    Future<void> Function()? run,
  }) => ListTile(
    title: Text(title),
    subtitle: Text(detail),
    trailing: action == null
        ? null
        : TextButton(
            onPressed: _busy || run == null ? null : () => _run(run),
            child: Text(action),
          ),
  );

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('账号与设备')),
    body: ListView(
      padding: const EdgeInsets.all(16),
      children: [
        ListTile(
          leading: FutureBuilder(
            future: _avatar,
            builder: (context, data) => CircleAvatar(
              backgroundImage: data.hasData ? MemoryImage(data.data!) : null,
              child: data.hasData ? null : const Icon(Icons.person),
            ),
          ),
          title: Text(auth.currentUser?.name ?? ''),
          subtitle: const Text('头像支持 768 × 768 以内的 JPEG'),
          trailing: TextButton(
            onPressed: _busy
                ? null
                : () => _run(() async {
                    final file = await ImagePicker().pickImage(
                      source: ImageSource.gallery,
                      maxWidth: 768,
                      maxHeight: 768,
                      imageQuality: 85,
                    );
                    if (file != null) {
                      await widget.pebble.storage.uploadAvatar(
                        await file.readAsBytes(),
                      );
                    }
                  }),
            child: const Text('更换头像'),
          ),
        ),
        Wrap(
          children: [
            TextButton(
              onPressed: _busy
                  ? null
                  : () => _run(() async {
                      final name = await _prompt(
                        '修改昵称',
                        initial: auth.currentUser?.name,
                      );
                      if (name != null) await auth.updateProfile(name: name);
                    }),
              child: const Text('修改昵称'),
            ),
            TextButton(
              onPressed: _busy
                  ? null
                  : () => _run(() async {
                      final password = await _prompt('输入新密码', secret: true);
                      if (password == null || !mounted) return;
                      await _reverify();
                      await auth.changePassword(password);
                    }),
              child: const Text('修改密码'),
            ),
            FutureBuilder(
              future: _methods,
              builder: (context, snapshot) {
                final methods = readyMethods(snapshot.data);
                return Wrap(
                  children: [
                    for (final (provider, name) in [
                      ('email', '邮箱'),
                      ('phone', '手机号'),
                    ])
                      if (methods[provider]?['config'] case {'code': true})
                        TextButton(
                          onPressed: _busy
                              ? null
                              : () => _run(() => _bind(provider)),
                          child: Text('绑定$name'),
                        ),
                    for (final provider in ['apple', 'google'])
                      if (methods.containsKey(provider) &&
                          widget.oauth.supports(provider))
                        TextButton(
                          onPressed: _busy
                              ? null
                              : () => _run(
                                  () => widget.oauth.authorize(
                                    provider,
                                    binding: true,
                                  ),
                                ),
                          child: Text(
                            provider == 'apple' ? '绑定 Apple' : '绑定 Google',
                          ),
                        ),
                  ],
                );
              },
            ),
          ],
        ),
        if (_busy) const LinearProgressIndicator(),
        FutureBuilder(
          future: _account,
          builder: (context, account) {
            if (account.hasError) {
              return ListTile(
                title: Text('${account.error}'),
                trailing: TextButton(
                  onPressed: _busy ? null : () => setState(_reload),
                  child: const Text('重试'),
                ),
              );
            }
            if (!account.hasData) return const LinearProgressIndicator();
            final identities = account.data![0];
            final devices = account.data![1];
            final sessions = account.data![2];
            return Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                const ListTile(title: Text('已绑定身份')),
                for (final row in identities.where(
                  (row) => row['disabled_at'] == null,
                ))
                  _row(
                    '${row['provider']}',
                    '${row['subject']}',
                    action: '解绑',
                    run: () => _confirm('解绑后需要重新登录', () async {
                      await _reverify();
                      await auth.unbindIdentity(row['id'] as String);
                    }),
                  ),
                const ListTile(title: Text('设备')),
                for (final row in devices)
                  _row(
                    '${row['device_model'] ?? row['device_platform'] ?? '设备'}',
                    '${row['device_id'] ?? row['id']}',
                    action: '撤销',
                    run: () => _confirm(
                      '撤销该设备的会话？',
                      () => auth.revokeDevice(
                        (row['device_id'] ?? row['id']) as String,
                      ),
                    ),
                  ),
                const ListTile(title: Text('会话')),
                for (final row in sessions.where(
                  (row) => row['revoked_at'] == null,
                ))
                  _row(
                    '会话',
                    '${row['device_id'] ?? row['id']}',
                    action: '撤销',
                    run: () => _confirm(
                      '撤销该会话？',
                      () => auth.revokeSession(row['id'] as String),
                    ),
                  ),
              ],
            );
          },
        ),
      ],
    ),
  );
}

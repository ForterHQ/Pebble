import 'dart:async';
import 'dart:io';

import 'package:material_ui/material_ui.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

import 'mobile_oauth.dart';
import 'server_address.dart';

enum _Flow {
  password('密码登录', null),
  code('验证码登录', VerificationPurpose.login),
  register('注册', VerificationPurpose.register),
  reset('找回密码', VerificationPurpose.reset);

  const _Flow(this.label, this.purpose);
  final String label;
  final VerificationPurpose? purpose;
}

class _Channel {
  const _Channel(this.key, this.label, this.flows, this.password);

  final String key;
  final String label;
  final List<_Flow> flows;
  final bool password;

  bool get phone => key == 'phone';

  String target(String value, {required bool receivesCode}) {
    final input = value.trim();
    if (phone) {
      var number = input.replaceAll(RegExp(r'[\s()-]'), '');
      if (RegExp(r'^1[0-9]{10}$').hasMatch(number)) number = '+86$number';
      if (!RegExp(r'^\+[1-9][0-9]{7,14}$').hasMatch(number)) {
        throw const FormatException('请输入带国家区号的手机号，例如 +8613800138000。');
      }
      if (receivesCode && !number.startsWith('+86')) {
        throw const FormatException('当前短信验证码仅支持 +86 手机号。');
      }
      return number;
    }
    if (input.length > 254 ||
        !RegExp(r'^[^\s@<>]+@[^\s@<>]+$').hasMatch(input)) {
      throw const FormatException('请输入有效的邮箱地址。');
    }
    return input.toLowerCase();
  }
}

class _LoginMethods {
  _LoginMethods(Json response)
    : passwordMin = switch (response['password_min_length']) {
        final int length when length > 0 => length,
        _ => null,
      } {
    final raw = response['methods'];
    if (raw is! List || response['registration_enabled'] is! bool) {
      throw const FormatException('Invalid authentication capabilities');
    }
    final registration = response['registration_enabled'] == true;
    final enabled = {
      for (final method in raw.whereType<Json>())
        if (method['enabled'] == true && method['key'] is String)
          method['key'] as String: method,
    };
    for (final (key, label) in [('email', '邮箱'), ('phone', '手机号')]) {
      final method = enabled[key];
      final config = method?['config'];
      if (config is! Map) continue;
      final password = config['password'] == true;
      final ready = method?['ready'] == true;
      final flows = [
        if (password) _Flow.password,
        if (ready && config['code'] == true) _Flow.code,
        if (ready && registration) _Flow.register,
        if (ready && password) _Flow.reset,
      ];
      if (flows.isNotEmpty) channels.add(_Channel(key, label, flows, password));
    }
    providers.addAll([
      for (final key in ['apple', 'google'])
        if (enabled[key]?['ready'] == true) key,
      if (registration && enabled['anonymous']?['ready'] == true) 'anonymous',
    ]);
  }

  final channels = <_Channel>[];
  final providers = <String>[];
  final int? passwordMin;
}

class SignInPage extends StatefulWidget {
  const SignInPage({
    required this.auth,
    required this.oauth,
    this.editAddress,
    this.notice,
    super.key,
  });

  final AuthClient auth;
  final MobileOAuth oauth;
  final VoidCallback? editAddress;
  final String? notice;

  @override
  State<SignInPage> createState() => _SignInPageState();
}

class _SignInPageState extends State<SignInPage> {
  final _target = TextEditingController();
  final _password = TextEditingController();
  final _confirmation = TextEditingController();
  final _code = TextEditingController();
  final _resendTimes = <(String, String), DateTime>{};

  _LoginMethods? _methods;
  _Channel? _channel;
  _Flow? _flow;
  VerificationChallenge? _challenge;
  Timer? _timer;
  bool _loading = true;
  bool _busy = false;
  String? _error;
  String? _notice;

  @override
  void initState() {
    super.initState();
    _notice = widget.notice;
    unawaited(_loadMethods());
  }

  Future<void> _loadMethods() async {
    setState(() {
      _loading = true;
      _error = null;
    });
    try {
      final methods = _LoginMethods(await widget.auth.methods());
      if (!mounted) return;
      setState(() {
        _methods = methods;
        _channel = methods.channels.firstOrNull;
        _flow = _channel?.flows.first;
      });
    } catch (_) {
      if (mounted) {
        setState(() => _error = '无法获取登录方式，请检查网络和服务器地址。');
      }
    } finally {
      if (mounted) setState(() => _loading = false);
    }
  }

  @override
  void dispose() {
    _timer?.cancel();
    _target.dispose();
    _code.dispose();
    _password.dispose();
    _confirmation.dispose();
    super.dispose();
  }

  void _clearVerification() {
    _challenge = null;
    _code.clear();
    _password.clear();
    _confirmation.clear();
    _error = null;
    _notice = null;
  }

  void _selectFlow(_Flow flow) {
    FocusScope.of(context).unfocus();
    setState(() {
      _clearVerification();
      _flow = flow;
    });
  }

  void _selectChannel(_Channel channel) {
    FocusScope.of(context).unfocus();
    setState(() {
      _clearVerification();
      _target.clear();
      _channel = channel;
      final flow = _flow;
      _flow = channel.flows.contains(flow) ? flow : channel.flows.first;
    });
  }

  Future<void> _run(Future<void> Function() operation) async {
    if (_busy) return;
    FocusScope.of(context).unfocus();
    setState(() {
      _busy = true;
      _error = null;
      _notice = null;
    });
    try {
      await operation();
    } catch (error) {
      if (mounted) setState(() => _error = _errorMessage(error));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  String _errorMessage(Object error) {
    if (error is FormatException) return error.message;
    if (error is SocketException || error is TimeoutException) {
      return '无法连接服务器，请检查网络和服务器地址。';
    }
    if (error is PebbleException) {
      return switch (error.code) {
        'LOGIN_FAILED' => '账号或密码错误。',
        'VERIFICATION_FAILED' => '验证失败，请检查验证码和账号，或重新获取验证码。',
        'RATE_LIMITED' => '操作过于频繁，请稍后重试。',
        'ACCOUNT_LOCKED' => '尝试次数过多，请稍后再试。',
        'DELIVERY_FAILED' => '验证码发送失败，请稍后重试或联系管理员。',
        'METHOD_DISABLED' || 'METHOD_UNAVAILABLE' => '该登录方式暂不可用。',
        'WEAK_PASSWORD' => error.message,
        'UNSUPPORTED_REGION' => '当前短信验证码仅支持 +86 手机号。',
        'OAUTH_FAILED' || 'OAUTH_UNAVAILABLE' => '第三方授权未完成，请重试。',
        _ => '服务器暂时无法完成操作，请重试。',
      };
    }
    return '操作未完成，请检查网络后重试。';
  }

  DateTime _expiry(VerificationChallenge challenge) =>
      DateTime.fromMillisecondsSinceEpoch(challenge.expiresAt * 1000);

  int _cooldown(String channel, String target) {
    final retryAt = _resendTimes[(channel, target)];
    if (retryAt == null) return 0;
    final remaining = retryAt.difference(DateTime.now()).inMilliseconds;
    return remaining > 0 ? (remaining / 1000).ceil() : 0;
  }

  void _trackTime() {
    _timer ??= Timer.periodic(const Duration(seconds: 1), (_) {
      final now = DateTime.now();
      _resendTimes.removeWhere((_, retryAt) => !retryAt.isAfter(now));
      final challenge = _challenge;
      if (_resendTimes.isEmpty &&
          (challenge == null || !_expiry(challenge).isAfter(now))) {
        _timer?.cancel();
        _timer = null;
      }
      setState(() {});
    });
  }

  Future<void> _sendCode(_Channel channel, _Flow flow) => _run(() async {
    final target =
        _challenge?.target ?? channel.target(_target.text, receivesCode: true);
    if (_cooldown(channel.key, target) > 0) {
      throw const FormatException('请等待验证码发送冷却结束。');
    }
    final VerificationChallenge challenge;
    try {
      challenge = await widget.auth.requestCode(
        target: target,
        channel: channel.key,
        purpose: flow.purpose!,
      );
    } on PebbleException catch (error) {
      if (error.retryAfter case final Duration delay when mounted) {
        _resendTimes[(channel.key, target)] = DateTime.now().add(delay);
        _trackTime();
      }
      rethrow;
    }
    final retry = challenge.retryAfter;
    _expiry(challenge);
    if (!mounted) return;
    setState(() {
      _target.text = target;
      _code.clear();
      _challenge = challenge;
      _resendTimes[(channel.key, target)] = DateTime.now().add(
        Duration(seconds: retry),
      );
      _notice = '验证码已发送至 $target。';
    });
    _trackTime();
  });

  Future<void> _submit(_Channel channel, _Flow flow) => _run(() async {
    final password = _password.text;
    if (flow == _Flow.password) {
      final target = channel.target(_target.text, receivesCode: false);
      if (password.isEmpty) throw const FormatException('请输入密码。');
      await widget.auth.loginWithPassword(
        target,
        password,
        channel: channel.key,
      );
      return;
    }
    final challenge = _challenge!;
    if (!_expiry(challenge).isAfter(DateTime.now())) {
      throw const FormatException('验证码已过期，请重新发送。');
    }
    final code = _code.text.trim();
    if (!RegExp(r'^[0-9]{6}$').hasMatch(code)) {
      throw const FormatException('请输入 6 位数字验证码。');
    }
    final setsPassword =
        flow == _Flow.reset ||
        (flow == _Flow.register && channel.password && password.isNotEmpty);
    if (flow == _Flow.reset && password.isEmpty) {
      throw const FormatException('请输入新密码。');
    }
    if (setsPassword && password != _confirmation.text) {
      throw const FormatException('两次输入的密码不一致。');
    }
    if (flow == _Flow.reset) {
      await widget.auth.resetPassword(challenge, code, password);
      if (!mounted) return;
      setState(() {
        _clearVerification();
        _flow = _Flow.password;
        _notice = '密码已重置，请使用新密码登录。';
      });
      return;
    }
    await widget.auth.verifyCode(
      challenge,
      code,
      password: setsPassword ? password : null,
    );
  });

  void _clearError(String _) {
    if (_error != null) setState(() => _error = null);
  }

  List<Widget> _form(_Channel channel, _Flow flow) {
    final challenge = _challenge;
    final expired =
        challenge != null && !_expiry(challenge).isAfter(DateTime.now());
    var retryIn = 0;
    try {
      retryIn = _cooldown(
        channel.key,
        challenge?.target ?? channel.target(_target.text, receivesCode: true),
      );
    } on FormatException {
      // An incomplete target has no cooldown to display.
    }
    final hasPassword =
        flow == _Flow.password ||
        (challenge != null &&
            (flow == _Flow.reset ||
                flow == _Flow.register && channel.password));
    final confirmPassword = hasPassword && flow != _Flow.password;
    final passwordMin = _methods?.passwordMin;
    final canSubmit = !_busy && !expired;
    return [
      TextField(
        key: const ValueKey('auth-target'),
        controller: _target,
        enabled: !_busy && challenge == null,
        keyboardType: channel.phone
            ? TextInputType.phone
            : TextInputType.emailAddress,
        textInputAction: hasPassword
            ? TextInputAction.next
            : TextInputAction.done,
        autofillHints: [
          channel.phone ? AutofillHints.telephoneNumber : AutofillHints.email,
        ],
        autocorrect: false,
        onChanged: (_) {
          setState(() => _error = null);
        },
        onSubmitted: hasPassword || _busy || retryIn > 0
            ? null
            : (_) => _sendCode(channel, flow),
        decoration: InputDecoration(labelText: channel.label),
      ),
      if (challenge != null) ...[
        const SizedBox(height: 12),
        TextField(
          key: const ValueKey('auth-code'),
          controller: _code,
          enabled: canSubmit,
          keyboardType: TextInputType.number,
          textInputAction: hasPassword
              ? TextInputAction.next
              : TextInputAction.done,
          autofillHints: const [AutofillHints.oneTimeCode],
          onChanged: _clearError,
          onSubmitted: hasPassword || !canSubmit
              ? null
              : (_) => _submit(channel, flow),
          decoration: InputDecoration(
            labelText: '验证码',
            helperText: expired ? '验证码已过期，请重新发送。' : '输入收到的 6 位验证码',
          ),
        ),
      ],
      if (hasPassword) ...[
        const SizedBox(height: 12),
        TextField(
          key: const ValueKey('auth-password'),
          controller: _password,
          enabled: canSubmit,
          obscureText: true,
          autofillHints: [
            confirmPassword
                ? AutofillHints.newPassword
                : AutofillHints.password,
          ],
          autocorrect: false,
          enableSuggestions: false,
          textInputAction: confirmPassword
              ? TextInputAction.next
              : TextInputAction.go,
          onChanged: _clearError,
          onSubmitted: confirmPassword || !canSubmit
              ? null
              : (_) => _submit(channel, flow),
          decoration: InputDecoration(
            labelText: switch (flow) {
              _Flow.register => '设置密码（选填）',
              _Flow.reset => '新密码',
              _ => '密码',
            },
            helperText: confirmPassword && passwordMin != null
                ? '当前服务器要求至少 $passwordMin 个字符'
                : null,
          ),
        ),
      ],
      if (confirmPassword) ...[
        const SizedBox(height: 12),
        TextField(
          key: const ValueKey('auth-confirmation'),
          controller: _confirmation,
          enabled: canSubmit,
          obscureText: true,
          autocorrect: false,
          enableSuggestions: false,
          textInputAction: TextInputAction.go,
          onChanged: _clearError,
          onSubmitted: canSubmit ? (_) => _submit(channel, flow) : null,
          decoration: const InputDecoration(labelText: '确认密码'),
        ),
      ],
      _feedback(),
      const SizedBox(height: 16),
      if (flow == _Flow.password || challenge != null)
        FilledButton(
          onPressed: canSubmit ? () => _submit(channel, flow) : null,
          child: Text(switch (flow) {
            _Flow.password => '登录',
            _Flow.code => '验证并登录',
            _Flow.register => '完成注册',
            _Flow.reset => '重置密码',
          }),
        )
      else
        FilledButton(
          onPressed: _busy || retryIn > 0
              ? null
              : () => _sendCode(channel, flow),
          child: Text(retryIn > 0 ? '$retryIn 秒后可发送' : '发送验证码'),
        ),
      if (challenge != null)
        Wrap(
          children: [
            TextButton(
              onPressed: _busy || retryIn > 0
                  ? null
                  : () => _sendCode(channel, flow),
              child: Text(retryIn > 0 ? '$retryIn 秒后可重发' : '重新发送'),
            ),
            TextButton(
              onPressed: _busy ? null : () => _selectFlow(flow),
              child: Text('修改${channel.label}'),
            ),
          ],
        ),
      Wrap(
        children: [
          for (final choice in channel.flows)
            if (choice != flow)
              TextButton(
                onPressed: _busy ? null : () => _selectFlow(choice),
                child: Text(choice.label),
              ),
        ],
      ),
    ];
  }

  Widget _feedback() {
    final message = _error ?? _notice;
    if (message == null) return const SizedBox.shrink();
    return Padding(
      padding: const EdgeInsets.only(top: 12),
      child: Semantics(
        liveRegion: true,
        child: Text(
          message,
          style: TextStyle(
            color: _error == null ? null : Theme.of(context).colorScheme.error,
          ),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final methods = _methods;
    final channel = _channel;
    final flow = _flow;
    final providers = [
      for (final provider in methods?.providers ?? const <String>[])
        if (provider == 'anonymous' || widget.oauth.supports(provider))
          provider,
    ];
    return Scaffold(
      appBar: AppBar(
        title: const Text('Pebble 待办'),
        actions: [
          if (widget.editAddress case final VoidCallback edit)
            ServerAddressButton(onPressed: edit),
        ],
      ),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 440),
          child: ListView(
            shrinkWrap: true,
            padding: const EdgeInsets.all(24),
            keyboardDismissBehavior: ScrollViewKeyboardDismissBehavior.onDrag,
            children: [
              if (_loading || _busy) const LinearProgressIndicator(),
              if (channel == null) _feedback(),
              if (methods == null && !_loading)
                OutlinedButton(
                  onPressed: _loadMethods,
                  child: const Text('重试获取登录方式'),
                ),
              if (methods != null && channel == null && providers.isEmpty)
                const Text('此服务器暂无可用的登录方式。'),
              if (channel != null && flow != null) ...[
                Text(
                  flow.label,
                  style: Theme.of(context).textTheme.headlineSmall,
                ),
                const SizedBox(height: 16),
                if (methods!.channels.length > 1 && _challenge == null)
                  Padding(
                    padding: const EdgeInsets.only(bottom: 12),
                    child: Wrap(
                      spacing: 8,
                      children: [
                        for (final option in methods.channels)
                          ChoiceChip(
                            label: Text(option.label),
                            selected: option == channel,
                            onSelected: _busy || option == channel
                                ? null
                                : (_) => _selectChannel(option),
                          ),
                      ],
                    ),
                  ),
                ..._form(channel, flow),
              ],
              if (_challenge == null)
                for (final provider in providers)
                  OutlinedButton(
                    onPressed: _busy
                        ? null
                        : () => _run(() async {
                            if (provider == 'anonymous') {
                              await widget.auth.loginAnonymously();
                            } else {
                              await widget.oauth.authorize(provider);
                            }
                          }),
                    child: Text(switch (provider) {
                      'apple' => '通过 Apple 登录',
                      'google' => '通过 Google 登录',
                      _ => '访客登录',
                    }),
                  ),
            ],
          ),
        ),
      ),
    );
  }
}

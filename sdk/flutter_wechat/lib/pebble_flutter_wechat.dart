library;

import 'dart:async';

import 'package:fluwx_no_pay/fluwx_no_pay.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

/// Native WeChat authorization for a configured iOS or Android host app.
class PebbleWechatAuth {
  PebbleWechatAuth(this.auth, {Fluwx? plugin}) : _plugin = plugin ?? Fluwx();

  final AuthClient auth;
  final Fluwx _plugin;
  bool _authenticating = false;

  Future<bool> get isInstalled => _plugin.isWeChatInstalled;

  Future<void> register({required String appId, String? universalLink}) async {
    if (!await _plugin.registerApi(
      appId: appId,
      universalLink: universalLink,
    )) {
      throw const PebbleException(
        'OAUTH_UNAVAILABLE',
        'Could not register WeChat',
      );
    }
  }

  Future<PebbleUser?> authorize({bool binding = false}) => _exclusive(() async {
    if (!await isInstalled) {
      throw const PebbleException(
        'OAUTH_UNAVAILABLE',
        'WeChat is not installed',
      );
    }
    return auth.signInWithProvider('wechat', (challenge) async {
      final result = await _waitForResponse(challenge, () async {
        final launched = await _plugin.authBy(
          which: NormalAuth(scope: 'snsapi_userinfo', state: challenge.state),
        );
        if (!launched) {
          throw const PebbleException(
            'OAUTH_UNAVAILABLE',
            'Could not start WeChat authorization',
          );
        }
      }, allowStatelessCancellation: true);
      if (result == null) {
        throw const PebbleException(
          'OAUTH_EXPIRED',
          'WeChat authorization expired',
        );
      }
      return _grant(challenge, result);
    }, binding: binding);
  });

  /// Call after restoring the Pebble session and registering the app with WeChat.
  Future<PebbleUser?> resume({
    Duration callbackWait = const Duration(seconds: 3),
  }) => _exclusive(() async {
    final challenge = await auth.pendingOAuth();
    if (challenge == null || challenge.provider != 'wechat') return null;
    final response = await _waitForResponse(
      challenge,
      _plugin.attemptToResumeMsgFromWx,
      maxWait: callbackWait,
    );
    if (response == null) return null;
    try {
      final grant = _grant(challenge, response);
      return grant == null ? null : await auth.completeOAuth(challenge, grant);
    } finally {
      await auth.cancelOAuth(challenge);
    }
  });

  Future<T> _exclusive<T>(Future<T> Function() operation) async {
    if (_authenticating) {
      throw const PebbleException(
        'OAUTH_IN_PROGRESS',
        'A WeChat authorization is in progress',
      );
    }
    _authenticating = true;
    try {
      return await operation();
    } finally {
      _authenticating = false;
    }
  }

  Future<WeChatAuthResponse?> _waitForResponse(
    OAuthChallenge challenge,
    Future<void> Function() launch, {
    Duration? maxWait,
    bool allowStatelessCancellation = false,
  }) async {
    final deadline = DateTime.fromMillisecondsSinceEpoch(
      challenge.expiresAt * 1000,
    );
    final received = Completer<WeChatAuthResponse>();
    final subscription = _plugin.addSubscriber((response) {
      if (response is! WeChatAuthResponse || received.isCompleted) return;
      if (response.state == challenge.state ||
          allowStatelessCancellation &&
              response.state == null &&
              response.errCode == -2) {
        received.complete(response);
      }
    });
    try {
      await launch();
      final remaining = deadline.difference(DateTime.now());
      final wait = maxWait != null && maxWait < remaining ? maxWait : remaining;
      return await received.future
          .then<WeChatAuthResponse?>((response) => response)
          .timeout(wait, onTimeout: () => null);
    } finally {
      subscription.cancel();
    }
  }

  OAuthGrant? _grant(OAuthChallenge challenge, WeChatAuthResponse response) {
    if (response.errCode == -2 || response.errCode == -4) return null;
    final code = response.code;
    if (response.errCode != 0 || code == null || code.isEmpty) {
      throw const PebbleException(
        'OAUTH_FAILED',
        'WeChat authorization did not return a code',
      );
    }
    return OAuthGrant(challenge.state, code: code);
  }
}

import 'dart:io';

import 'package:pebble_flutter/pebble_flutter.dart';
import 'package:sign_in_with_apple/sign_in_with_apple.dart';
import 'package:url_launcher/url_launcher.dart';

class MobileOAuth {
  const MobileOAuth(this.auth);

  final AuthClient auth;

  static const enableApple = bool.fromEnvironment('PEBBLE_APPLE');
  static const appleCallback = 'com.example.pebble://oauth/apple';
  static const googleCallback = String.fromEnvironment(
    'PEBBLE_GOOGLE_CALLBACK',
  );

  bool supports(String provider) => switch (provider) {
    'apple' => enableApple && (Platform.isIOS || Platform.isAndroid),
    'google' => googleCallback.isNotEmpty,
    _ => false,
  };

  Future<void> authorize(String provider, {bool binding = false}) async {
    if (provider == 'apple' && Platform.isIOS) {
      await auth.signInWithProvider(provider, _apple, binding: binding);
      return;
    }
    final challenge = await auth.prepareOAuth(provider, binding: binding);
    try {
      final url = challenge.authorizationUrl;
      if (url == null ||
          url.scheme != 'https' ||
          !await launchUrl(url, mode: LaunchMode.externalApplication)) {
        throw const PebbleException('OAUTH_UNAVAILABLE', '无法打开授权页面');
      }
    } catch (_) {
      await auth.cancelOAuth(challenge);
      rethrow;
    }
  }

  Future<void> resume(Uri link) async {
    final redirects = [
      if (enableApple && Platform.isAndroid)
        ('apple', Uri.parse(appleCallback)),
      if (googleCallback.isNotEmpty) ('google', Uri.parse(googleCallback)),
    ];
    for (final (provider, redirect) in redirects) {
      if (link.scheme == redirect.scheme &&
          link.authority == redirect.authority &&
          link.path == redirect.path) {
        final pending = await auth.pendingOAuth();
        final states = link.queryParametersAll['state'];
        if (pending != null &&
            pending.provider == provider &&
            states != null &&
            states.length == 1 &&
            states.single == pending.state) {
          await auth.resumeOAuth(link, redirect: redirect);
        }
        return;
      }
    }
  }

  Future<OAuthGrant?> _apple(OAuthChallenge challenge) async {
    try {
      final credential = await SignInWithApple.getAppleIDCredential(
        scopes: const [
          AppleIDAuthorizationScopes.email,
          AppleIDAuthorizationScopes.fullName,
        ],
        nonce: challenge.nonce,
        state: challenge.state,
      );
      if (credential.state != challenge.state) {
        throw const PebbleException('OAUTH_FAILED', 'Apple 已返回不匹配的授权');
      }
      return OAuthGrant(challenge.state, code: credential.authorizationCode);
    } on SignInWithAppleAuthorizationException catch (error) {
      if (error.code == AuthorizationErrorCode.canceled) return null;
      rethrow;
    }
  }
}

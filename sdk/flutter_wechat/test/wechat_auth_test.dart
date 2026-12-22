import 'dart:convert';
import 'dart:io';

import 'package:fluwx_no_pay/fluwx_no_pay.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:pebble_flutter/pebble_flutter.dart';
import 'package:pebble_flutter_wechat/pebble_flutter_wechat.dart';

class _Subscription with FluwxCancelable {
  _Subscription(this.onCancel);
  final void Function() onCancel;

  @override
  void cancel() => onCancel();
}

class _Wechat implements Fluwx {
  WeChatResponseSubscriber? _listener;
  String? resumeState;

  @override
  Future<bool> get isWeChatInstalled async => true;

  @override
  FluwxCancelable addSubscriber(WeChatResponseSubscriber listener) {
    _listener = listener;
    return _Subscription(() => _listener = null);
  }

  void _emit(String? state, String code) {
    _listener?.call(
      WeChatAuthResponse.fromMap({
        'type': 1,
        'state': state,
        'code': code,
        'errCode': 0,
      }),
    );
  }

  @override
  Future<bool> authBy({required AuthType which}) async {
    final request = which as NormalAuth;
    _emit('stale-state', 'wrong-code');
    _emit(request.state, 'sdk-code');
    return true;
  }

  @override
  Future<void> attemptToResumeMsgFromWx() async =>
      _emit(resumeState, 'replayed-code');

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

void main() {
  test('matches WeChat authorization and cold-launch callbacks to Pebble challenges', () async {
    final directory = await Directory.systemTemp.createTemp('pebble-wechat-');
    final store = MemorySessionStore();
    final plugin = _Wechat();
    final codes = <String>[];
    var challengeNumber = 0;
    final expires = DateTime.now().millisecondsSinceEpoch ~/ 1000 + 300;
    final httpClient = MockClient((request) async {
      final body = jsonDecode(request.body) as Json;
      if (request.url.path.endsWith('/prepare')) {
        final number = ++challengeNumber;
        expect(body['provider'], 'wechat');
        return http.Response(
          jsonEncode({
            'challenge_id': 'id-$number',
            'provider': 'wechat',
            'state': 'state-$number',
            'nonce': 'nonce',
            'expires_at': expires,
          }),
          200,
        );
      }
      expect(body['challenge_id'], 'id-$challengeNumber');
      expect(body['state'], 'state-$challengeNumber');
      codes.add(body['code'] as String);
      return http.Response(
        jsonEncode({
          'access_token': 'fixture',
          'refresh_token': 'fixture',
          'session_id': 'fixture',
          'key_id': 'fixture',
          'signing_key': 'fixture',
          'expires_at': expires,
          'record': {'id': 'wechat-user', 'collectionId': 'users'},
        }),
        200,
      );
    });
    Pebble client() => Pebble(
      PebbleOptions(
        baseUrl: Uri.parse('https://example.test'),
        environment: PebbleEnvironment.development,
      ),
      sessionStore: store,
      httpClient: httpClient,
      databaseDirectory: () async => directory,
    );
    var pebble = client();
    try {
      final user = await PebbleWechatAuth(
        pebble.auth,
        plugin: plugin,
      ).authorize();
      expect(user?.id, 'wechat-user');
      plugin.resumeState = (await pebble.auth.prepareOAuth('wechat')).state;
      await pebble.close();
      pebble = client();
      await pebble.auth.restoreSession();
      final adapter = PebbleWechatAuth(pebble.auth, plugin: plugin);
      expect((await adapter.resume())?.id, 'wechat-user');
      expect(await adapter.resume(), isNull);
      expect(codes, ['sdk-code', 'replayed-code']);
    } finally {
      await pebble.close();
      httpClient.close();
      await directory.delete(recursive: true);
    }
  });
}

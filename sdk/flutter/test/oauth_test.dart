import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

void main() {
  test('Apple browser challenge survives restart and completes once', () async {
    final directory = await Directory.systemTemp.createTemp('pebble-oauth-');
    final store = MemorySessionStore();
    var issued = 0;
    var completed = 0;
    final expires = DateTime.now().millisecondsSinceEpoch ~/ 1000 + 300;
    final transport = MockClient((request) async {
      final fields = jsonDecode(request.body) as Json;
      if (request.url.path.endsWith('/prepare')) {
        expect(fields['platform'], 'android');
        expect(fields['code_challenge'], isA<String>());
        final id = ++issued;
        return http.Response(
          jsonEncode({
            'challenge_id': 'challenge-$id',
            'provider': 'apple',
            'state': 'state-$id',
            'nonce': 'nonce-$id',
            'authorization_url': 'https://appleid.apple.com/auth/authorize',
            'expires_at': expires,
          }),
          200,
        );
      }
      expect(request.url.path, '/api/auth/v1/oauth/complete');
      expect(fields['challenge_id'], 'challenge-2');
      expect(fields['code_verifier'], isA<String>());
      expect(fields.containsKey('code'), false);
      completed++;
      return http.Response(
        jsonEncode({
          'access_token': 'fixture',
          'refresh_token': 'fixture',
          'session_id': 'fixture',
          'key_id': 'fixture',
          'signing_key': 'fixture',
          'expires_at': expires,
          'record': {'id': 'apple-user', 'collectionId': 'users'},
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
      deviceIdProvider: () async => 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
      httpClient: transport,
      databaseDirectory: () async => directory,
    );
    var pebble = client();
    final expected = Uri.parse('com.example.pebble://oauth/apple');
    try {
      final stale = await pebble.auth.prepareOAuth('apple', browser: true);
      await pebble.auth.prepareOAuth('apple', browser: true);
      await pebble.auth.cancelOAuth(stale);
      await pebble.close();
      pebble = client();
      await pebble.auth.restoreSession();
      await expectLater(
        pebble.auth.resumeOAuth(
          Uri.parse('com.example.pebble://oauth/other?state=state-2'),
          redirect: expected,
        ),
        throwsA(isA<PebbleException>()),
      );
      await expectLater(
        pebble.auth.resumeOAuth(
          expected.replace(queryParameters: {'state': 'wrong'}),
          redirect: expected,
        ),
        throwsA(isA<PebbleException>()),
      );
      expect(completed, 0);
      final callback = expected.replace(queryParameters: {'state': 'state-2'});
      final user = await pebble.auth.resumeOAuth(callback, redirect: expected);
      expect(user?.id, 'apple-user');
      await expectLater(
        pebble.auth.resumeOAuth(callback, redirect: expected),
        throwsA(isA<PebbleException>()),
      );
      expect(completed, 1);

      await pebble.auth.prepareOAuth('apple', browser: true);
      await pebble.close(discardPendingOAuth: true);
      pebble = client();
      expect((await pebble.auth.restoreSession())?.id, 'apple-user');
      expect(await pebble.auth.pendingOAuth(), isNull);
    } finally {
      await pebble.close();
      transport.close();
      await directory.delete(recursive: true);
    }
  });

  test(
    'closing a client prevents a late sign-in from saving a session',
    () async {
      final directory = await Directory.systemTemp.createTemp('pebble-close-');
      final store = MemorySessionStore();
      final started = Completer<void>();
      final response = Completer<http.Response>();
      final transport = MockClient((request) {
        expect(request.url.path, '/api/auth/v1/password/login');
        started.complete();
        return response.future;
      });
      Pebble client() => Pebble(
        PebbleOptions(
          baseUrl: Uri.https('example.test'),
          environment: PebbleEnvironment.development,
        ),
        sessionStore: store,
        deviceIdProvider: () async => 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
        httpClient: transport,
        databaseDirectory: () async => directory,
      );
      var pebble = client();
      try {
        final login = pebble.auth.loginWithPassword(
          'demo@example.test',
          'fixture',
        );
        final discarded = expectLater(
          login,
          throwsA(
            isA<PebbleException>().having(
              (error) => error.code,
              'code',
              'SESSION_CHANGED',
            ),
          ),
        );
        await started.future;
        await pebble.close(discardPendingOAuth: true);
        response.complete(
          http.Response(
            jsonEncode({
              'access_token': 'fixture',
              'refresh_token': 'fixture',
              'session_id': 'fixture',
              'key_id': 'fixture',
              'signing_key': 'fixture',
              'expires_at': DateTime.now().millisecondsSinceEpoch ~/ 1000 + 300,
              'record': {'id': 'late-user', 'collectionId': 'users'},
            }),
            200,
          ),
        );
        await discarded;
        pebble = client();
        expect(await pebble.auth.restoreSession(), isNull);
      } finally {
        await pebble.close();
        transport.close();
        await directory.delete(recursive: true);
      }
    },
  );
}

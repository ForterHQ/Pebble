import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

void main() {
  test(
    'user lookups respect policy and publish committed local snapshots',
    () async {
      final directory = await Directory.systemTemp.createTemp('pebble-users-');
      final store = MemorySessionStore();
      var loginId = 'alice';
      var name = 'Original';
      var version = 'one';
      var count = 0;
      var available = true;
      final avatarVersion = List.filled(64, 'a').join();
      final transport = MockClient((request) async {
        if (request.url.path ==
            '/api/auth/v1/users/bob/avatar/$avatarVersion') {
          return http.Response.bytes([1, 2, 3], 200);
        }
        switch (request.url.path) {
          case '/api/auth/v1/password/login':
            return http.Response(
              jsonEncode({
                'access_token': 'token',
                'refresh_token': 'refresh',
                'session_id': 'session',
                'key_id': 'session',
                'signing_key': base64Url.encode(List.filled(32, 1)),
                'expires_at':
                    DateTime.now().millisecondsSinceEpoch ~/ 1000 + 600,
                'record': {'id': loginId, 'collectionId': 'users'},
              }),
              200,
            );
          case '/api/auth/v1/logout':
            return http.Response('{}', 200);
          case '/api/auth/v1/users/lookup':
            expect(request.headers['signature'], isNotNull);
            count++;
            final entries = (jsonDecode(request.body) as Json)['users'] as List;
            return http.Response(
              jsonEncode({
                'users': [
                  for (final entry in entries.cast<Json>())
                    {
                      'id': entry['id'],
                      'status': !available
                          ? 'unavailable'
                          : entry['version'] == version
                          ? 'unchanged'
                          : 'updated',
                      if (available && entry['version'] != version)
                        'profile': {
                          'id': entry['id'],
                          'name': name,
                          'version': version,
                          'avatarVersion': avatarVersion,
                        },
                    },
                ],
              }),
              200,
            );
          default:
            throw StateError('Unexpected route ${request.url.path}');
        }
      });
      final pebble = Pebble(
        PebbleOptions(
          baseUrl: Uri.https('example.test'),
          environment: PebbleEnvironment.development,
        ),
        sessionStore: store,
        httpClient: transport,
        databaseDirectory: () async => directory,
        deviceIdProvider: () async => 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
      );
      StreamIterator<UserProfile?>? view;
      try {
        await pebble.auth.loginWithPassword('alice@example.test', 'password');
        view = StreamIterator(pebble.users.watch('bob'));
        Future<UserProfile?> next() async {
          expect(
            await view!.moveNext().timeout(const Duration(seconds: 3)),
            isTrue,
          );
          return view!.current;
        }

        expect(await next(), isNull);
        final remote = await pebble.users.get(
          'bob',
          policy: UserFetchPolicy.remoteOnly,
        );
        expect(remote?.name, 'Original');
        expect(
          await pebble.users.get('bob', policy: UserFetchPolicy.localOnly),
          isNull,
        );
        final batch = await pebble.users.getMany([
          'bob',
          'bob',
        ], policy: UserFetchPolicy.remoteAndStore);
        expect(batch.keys, ['bob']);
        expect((await next())?.name, 'Original');
        expect((await pebble.users.get('bob'))?.name, 'Original');
        expect(count, 2);

        name = 'Renamed';
        version = 'two';
        await pebble.users.get('bob', policy: UserFetchPolicy.remoteAndStore);
        final revised = (await next())!;
        expect(revised.name, 'Renamed');
        expect(await pebble.users.avatar(revised), [1, 2, 3]);
        expect(
          await pebble.users.avatar(revised, policy: UserFetchPolicy.localOnly),
          [1, 2, 3],
        );
        await pebble.users.get('bob', policy: UserFetchPolicy.remoteAndStore);
        available = false;
        expect(
          await pebble.users.get('bob', policy: UserFetchPolicy.remoteAndStore),
          isNull,
        );
        expect(await next(), isNull);
        expect(
          await pebble.users.avatar(revised, policy: UserFetchPolicy.localOnly),
          isNull,
        );

        available = true;
        await pebble.users.get('bob', policy: UserFetchPolicy.remoteAndStore);
        expect((await next())?.name, 'Renamed');
        loginId = 'another';
        await pebble.auth.logout();
        expect(await next(), isNull);
        await pebble.auth.loginWithPassword('another@example.test', 'password');
        expect(
          await pebble.users.get('bob', policy: UserFetchPolicy.localOnly),
          isNull,
        );
      } finally {
        await view?.cancel();
        await pebble.close();
        transport.close();
        await directory.delete(recursive: true);
      }
    },
  );
}

import 'dart:convert';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:integration_test/integration_test.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

void main() {
  IntegrationTestWidgetsFlutterBinding.ensureInitialized();
  const phase = String.fromEnvironment(
    'PEBBLE_DEVICE_TEST_PHASE',
    defaultValue: 'roundtrip',
  );
  const runId = String.fromEnvironment(
    'PEBBLE_DEVICE_TEST_ID',
    defaultValue: 'local-test',
  );
  const query = DatabaseSql(
    'SELECT id,title FROM todos WHERE id=?',
    args: ['offline'],
  );
  const schema = {
    'tables': [
      {
        'name': 'todos',
        'columns': [
          {'name': 'title', 'type': 'text'},
        ],
      },
    ],
  };
  final transport = MockClient((request) async {
    if (request.url.path.endsWith('/logout')) return http.Response('', 204);
    expect(request.url.path, endsWith('/password/login'));
    return http.Response(
      jsonEncode({
        'access_token': 'test-access',
        'refresh_token': 'test-refresh',
        'session_id': 'test-session',
        'key_id': 'test-key',
        'signing_key': base64UrlEncode(List<int>.filled(32, 0)),
        'expires_at': DateTime.now().millisecondsSinceEpoch ~/ 1000 + 300,
        'record': {'id': runId, 'collectionId': 'test-users'},
      }),
      200,
    );
  });
  Pebble open({bool fixtureAuth = false}) => Pebble(
    PebbleOptions(
      baseUrl: Uri.https('device-test.example', '/$runId'),
      environment: PebbleEnvironment.development,
    ),
    httpClient: fixtureAuth ? transport : null,
  );

  testWidgets(
    'restores a secure session and observes persisted SQLite on device',
    (tester) async {
      var pebble = open();
      try {
        if (phase != 'verify') {
          final seed = open(fixtureAuth: true);
          try {
            await seed.auth.loginWithPassword(
              'device@example.test',
              'test-password',
            );
          } finally {
            await seed.close();
          }
          expect((await pebble.auth.restoreSession())?.id, runId);
          await pebble.database.replaceSchema(schema);
          await pebble.database.clearCache(discardPending: true);
          await pebble.database.execute(
            const DatabaseMutation.create(
              'todos',
              id: 'offline',
              values: {'title': 'Written offline'},
            ),
          );
          if (phase == 'prepare') return;
          await pebble.close();
          pebble = open();
        }
        expect((await pebble.auth.restoreSession())?.id, runId);
        expect(await pebble.database.watch(query).first, [
          {'id': 'offline', 'title': 'Written offline'},
        ]);
        final changed = pebble.database
            .watch(query)
            .firstWhere((rows) => rows.singleOrNull?['title'] == 'Observed');
        await pebble.database.writeTransaction(const [
          DatabaseSql(
            'UPDATE todos SET title=? WHERE id=?',
            args: ['Observed', 'offline'],
          ),
        ]);
        expect(await changed, [
          {'id': 'offline', 'title': 'Observed'},
        ]);
        expect(await pebble.syncEnabled(), false);
        await pebble.database.clearCache(discardPending: true);
        await pebble.close();
        pebble = open(fixtureAuth: true);
        await pebble.auth.restoreSession();
        await pebble.auth.logout();
      } finally {
        await pebble.close();
        transport.close();
      }
    },
  );
}

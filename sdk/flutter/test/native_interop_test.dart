import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

void main() {
  final env = Platform.environment;
  final marker = env['PEBBLE_FLUTTER_INTEROP'];
  test(
    'exchanges changes through Pebble with a native SDK',
    () async {
      final directory = await Directory.systemTemp.createTemp(
        'pebble-native-interop-',
      );
      final pebble = Pebble(
        PebbleOptions(
          baseUrl: Uri.parse(env['SYNC_E2E_URL']!),
          environment: PebbleEnvironment.development,
          allowInsecureDevelopment: true,
          persistSession: false,
        ),
        databaseDirectory: () async => directory,
        deviceIdProvider: () async => 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
      );
      try {
        await pebble.auth.loginWithPassword(
          'swift@example.test',
          env['SYNC_E2E_PASSWORD']!,
        );
        await pebble.database.replaceSchema({
          'tables': [
            {
              'name': 'notes',
              'columns': [
                {'name': 'title', 'type': 'text'},
              ],
            },
          ],
        });
        await pebble.subscribe(const StreamSelection(name: 'notes'));
        await pebble.realtime.start();
        await pebble.setSyncEnabled(true);
        final id = await pebble.database.execute(
          DatabaseMutation.create(
            'notes',
            values: {'title': '$marker from Flutter'},
          ),
        );
        final peerTitle = env['PEBBLE_NATIVE_PEER'] ?? 'Swift';
        await pebble.database
            .watch(
              DatabaseSql('SELECT title FROM notes WHERE id=?', args: [id]),
            )
            .timeout(const Duration(seconds: 60))
            .firstWhere(
              (rows) =>
                  rows.isNotEmpty &&
                  rows.single['title'] == '$marker from $peerTitle',
            );
        await pebble.database.execute(
          DatabaseMutation.update('notes', id, {'title': '$marker complete'}),
        );
        await pebble.database.synchronize();
      } finally {
        await pebble.close();
        await directory.delete(recursive: true);
      }
    },
    skip: marker == null,
    timeout: const Timeout(Duration(minutes: 2)),
  );
}

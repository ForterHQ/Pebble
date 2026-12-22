import 'dart:async';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/io_client.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

class _SyncTestClient extends http.BaseClient {
  _SyncTestClient(this.encoding);

  final String encoding;
  final _client = IOClient(HttpClient()..autoUncompress = false);
  final uploadBodies = <String>[];
  final encodings = <String>{};
  bool dropUploadResponse = false;
  Completer<void>? checkpointArrived;
  Completer<void>? releaseCheckpoint;

  @override
  Future<http.StreamedResponse> send(http.BaseRequest request) async {
    final path = request.url.path;
    if (path.endsWith('/sync/stream')) {
      request.headers['Accept-Encoding'] = encoding;
    }
    if (path.endsWith('/sync/upload') && request is http.Request) {
      uploadBodies.add(request.body);
    }
    final response = await _client.send(request);
    if (path.endsWith('/sync/stream') && response.statusCode == 200) {
      encodings.add(response.headers['content-encoding'] ?? 'identity');
    }
    if (path.endsWith('/sync/upload') &&
        response.statusCode >= 200 &&
        response.statusCode < 300 &&
        dropUploadResponse) {
      dropUploadResponse = false;
      await response.stream.drain<void>();
      throw const SocketException('test dropped successful upload response');
    }
    if (checkpointArrived case final Completer<void> arrived
        when path.endsWith('/sync/checkpoint-request')) {
      checkpointArrived = null;
      arrived.complete();
      await releaseCheckpoint!.future;
    }
    return response;
  }

  @override
  void close() => _client.close();
}

void main() {
  final endpoint = Platform.environment['SYNC_E2E_URL'];
  final password = Platform.environment['SYNC_E2E_PASSWORD'];
  test(
    'real Pebble offline CRUD, lost upload response and checkpoint race',
    () async {
      final directory = await Directory.systemTemp.createTemp(
        'pebble-flutter-e2e-',
      );
      final firstStore = MemorySessionStore();
      final firstHttp = _SyncTestClient('zstd');
      final secondHttp = _SyncTestClient('gzip');
      final thirdHttp = _SyncTestClient('identity');
      Pebble client(
        String name,
        SyncFormat encoding,
        SessionStore store,
        _SyncTestClient http,
      ) => Pebble(
        PebbleOptions(
          baseUrl: Uri.parse(endpoint!),
          environment: PebbleEnvironment.development,
          allowInsecureDevelopment: true,
        ),
        syncFormat: encoding,
        sessionStore: store,
        httpClient: http,
        databaseDirectory: () async => Directory('${directory.path}/$name'),
      );
      var first = client('first', SyncFormat.ndjson, firstStore, firstHttp);
      final second = client(
        'second',
        SyncFormat.bson,
        MemorySessionStore(),
        secondHttp,
      );
      final third = client(
        'third',
        SyncFormat.ndjson,
        MemorySessionStore(),
        thirdHttp,
      );
      const check = DatabaseSql(
        "SELECT id,title FROM notes WHERE title LIKE 'Flutter e2e %'",
      );
      const schema = {
        'tables': [
          {
            'name': 'notes',
            'ignore_empty_update': true,
            'columns': [
              {'name': 'title', 'type': 'text'},
            ],
          },
        ],
      };
      Future<void> until(
        Pebble pebble,
        bool Function(List<DatabaseRow>) found,
      ) => pebble.database
          .watch(check)
          .firstWhere(found)
          .timeout(const Duration(seconds: 20))
          .then((_) {});
      try {
        final firstUser = await first.auth.loginWithPassword(
          'swift@example.test',
          password!,
        );
        final secondUser = await second.auth.loginWithPassword(
          'swift@example.test',
          password,
        );
        expect(secondUser.principal, firstUser.principal);
        await third.auth.loginWithPassword('swift@example.test', password);
        for (final pebble in [first, second, third]) {
          await pebble.database.replaceSchema(schema);
          await pebble.subscribe(const StreamSelection(name: 'notes'));
        }
        final id = await first.database.execute(
          const DatabaseMutation.create(
            'notes',
            values: {'title': 'Flutter e2e create'},
          ),
        );
        expect((await first.database.query(check)).single['id'], id);
        expect((await second.database.query(check)), isEmpty);
        await first.close();
        first = client('first', SyncFormat.ndjson, firstStore, firstHttp);
        expect(
          (await first.auth.restoreSession())?.principal,
          firstUser.principal,
        );
        expect(
          (await first.database.query(check)).single['title'],
          'Flutter e2e create',
        );
        firstHttp.dropUploadResponse = true;
        for (final pebble in [first, second, third]) {
          await pebble.realtime.start();
          await pebble.setSyncEnabled(true);
        }
        await until(second, (rows) => rows.any((row) => row['id'] == id));
        await until(third, (rows) => rows.any((row) => row['id'] == id));
        await first.database
            .syncStatuses()
            .firstWhere((status) => status.queuedTransactions == 0)
            .timeout(const Duration(seconds: 20));
        await first.database.synchronize(timeout: const Duration(seconds: 20));
        expect(firstHttp.uploadBodies, hasLength(2));
        expect(firstHttp.uploadBodies[0], firstHttp.uploadBodies[1]);
        expect(firstHttp.encodings, {'zstd'});
        expect(secondHttp.encodings, {'gzip'});
        expect(thirdHttp.encodings, {'identity'});
        await second.database.execute(
          DatabaseMutation.update('notes', id, {
            'title': 'Flutter e2e updated',
          }),
        );
        await until(
          first,
          (rows) => rows.any(
            (row) => row['id'] == id && row['title'] == 'Flutter e2e updated',
          ),
        );
        await second.database.execute(DatabaseMutation.delete('notes', id));
        await until(first, (rows) => rows.every((row) => row['id'] != id));

        final checkpointArrived = firstHttp.checkpointArrived =
            Completer<void>();
        final releaseCheckpoint = firstHttp.releaseCheckpoint =
            Completer<void>();
        final left = await first.database.execute(
          const DatabaseMutation.create(
            'notes',
            values: {'title': 'Flutter e2e checkpoint one'},
          ),
        );
        try {
          await checkpointArrived.future.timeout(const Duration(seconds: 20));
          final right = await first.database.execute(
            const DatabaseMutation.create(
              'notes',
              values: {'title': 'Flutter e2e checkpoint two'},
            ),
          );
          releaseCheckpoint.complete();
          await first.database.synchronize(
            timeout: const Duration(seconds: 20),
          );
          await until(
            second,
            (rows) =>
                rows.map((row) => row['id']).toSet().containsAll([left, right]),
          );
          await second.database.triggerResync(redownload: true);
          await second.database.synchronize(
            timeout: const Duration(seconds: 20),
          );
          expect(
            (await second.database.query(check)).map((row) => row['id']),
            unorderedEquals([left, right]),
          );
        } finally {
          if (!releaseCheckpoint.isCompleted) releaseCheckpoint.complete();
        }
        expect(await first.database.syncFailures(), isEmpty);
        expect(await second.database.syncFailures(), isEmpty);
        final methods = await first.auth.methods();
        expect(
          (methods['methods'] as List).cast<Json>(),
          contains(
            allOf(containsPair('key', 'email'), containsPair('ready', true)),
          ),
        );
        expect((await first.auth.refresh()).principal, firstUser.principal);
        expect(await first.auth.identities(), isNotEmpty);
        expect(await first.auth.devices(), isNotEmpty);
        expect(await first.auth.sessions(), isNotEmpty);
        expect(await first.functions.list(), isEmpty);
        await expectLater(
          first.storage.downloadAvatar(),
          throwsA(
            isA<PebbleException>().having(
              (error) => error.code,
              'code',
              'AVATAR_NOT_FOUND',
            ),
          ),
        );
        const name = 'Flutter E2E profile';
        final updated = second.auth.events
            .firstWhere((user) => user?.name == name)
            .timeout(const Duration(seconds: 20));
        await first.auth.updateProfile(name: name);
        expect((await updated)?.principal, firstUser.principal);
      } finally {
        await first.close();
        await second.close();
        await third.close();
        firstHttp.close();
        secondHttp.close();
        thirdHttp.close();
        await directory.delete(recursive: true);
      }
    },
    skip: endpoint == null || password == null,
    timeout: const Timeout(Duration(minutes: 2)),
  );
}

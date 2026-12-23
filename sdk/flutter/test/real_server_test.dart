import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/io_client.dart';
import 'package:pebble_flutter/pebble_flutter.dart';
import 'package:pebble_flutter/src/core.dart' show newInstallationId;

class _SyncTestClient extends http.BaseClient {
  _SyncTestClient(this.encoding);

  final String encoding;
  final _client = IOClient(HttpClient()..autoUncompress = false);
  final uploadBodies = <String>[];
  final encodings = <String>{};
  bool dropUploadResponse = false;
  Completer<void>? checkpointArrived;
  Completer<void>? releaseCheckpoint;
  Completer<void>? uploadArrived;
  Completer<void>? releaseUpload;
  int _latestCheckpoint = 0;

  @override
  Future<http.StreamedResponse> send(http.BaseRequest request) async {
    final path = request.url.path;
    if (path.endsWith('/sync/stream')) {
      request.headers['Accept-Encoding'] = encoding;
    }
    if (path.endsWith('/sync/upload') && request is http.Request) {
      uploadBodies.add(request.body);
      if (uploadArrived case final arrived?) {
        uploadArrived = null;
        arrived.complete();
        await releaseUpload!.future;
      }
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
    if (path.endsWith('/sync/checkpoint-request') && request is http.Request) {
      final number = int.parse(
        jsonDecode(request.body)['request_number'] as String,
      );
      if (number > _latestCheckpoint) {
        _latestCheckpoint = number;
        if (checkpointArrived case final arrived?) {
          checkpointArrived = null;
          arrived.complete();
          await releaseCheckpoint!.future;
        }
      }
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
      final deviceIds = {
        for (final name in ['first', 'second', 'third', 'worker'])
          name: newInstallationId(),
      };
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
        deviceIdProvider: () async => deviceIds[name]!,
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
      final workerStore = MemorySessionStore();
      Pebble workerClient() => Pebble(
        PebbleOptions(
          baseUrl: Uri.parse(endpoint!),
          environment: PebbleEnvironment.development,
          allowInsecureDevelopment: true,
        ),
        sessionStore: workerStore,
        databaseDirectory: () async => Directory('${directory.path}/worker'),
        deviceIdProvider: () async => deviceIds['worker']!,
      );
      var worker = workerClient();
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
        final otherDevices = (await third.auth.devices())
            .map((row) => row['id'])
            .toSet();
        expect(
          (await worker.auth.loginWithPassword(
            'swift@example.test',
            password,
          )).principal,
          firstUser.principal,
        );
        final workerDevice = (await worker.auth.devices()).singleWhere(
          (row) => !otherDevices.contains(row['id']),
        )['id'];
        await worker.auth.loginWithPassword('swift@example.test', password);
        expect(
          (await worker.auth.devices()).map((row) => row['id']),
          unorderedEquals([...otherDevices, workerDevice]),
        );
        final workerSessions = (await worker.auth.sessions()).where(
          (row) => row['device_id'] == workerDevice,
        );
        expect(workerSessions, hasLength(2));
        expect(
          workerSessions.where((row) => row['revoked_at'] == null),
          hasLength(1),
        );
        expect(worker.auth.currentUser?.principal, firstUser.principal);
        final profile = await worker.auth.open('GET', 'api/auth/v1/me');
        expect(profile.statusCode, 200);
        expect(await profile.stream.bytesToString(), contains(firstUser.id));
        for (final pebble in [first, second, third, worker]) {
          await pebble.database.replaceSchema(schema);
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
        for (final pebble in [first, second, third, worker]) {
          await pebble.realtime.start();
          await pebble.setSyncEnabled(true);
        }
        await until(second, (rows) => rows.any((row) => row['id'] == id));
        await until(third, (rows) => rows.any((row) => row['id'] == id));
        await until(worker, (rows) => rows.any((row) => row['id'] == id));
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
        await first.database
            .syncStatuses()
            .firstWhere(
              (status) =>
                  status.queuedTransactions == 0 &&
                  status.data['needs_write'] == 0 &&
                  (status.data['applied'] as int) >=
                      (status.data['target'] as int),
            )
            .timeout(const Duration(seconds: 20));
        final manualArrived = firstHttp.checkpointArrived = Completer<void>();
        final releaseManual = firstHttp.releaseCheckpoint = Completer<void>();
        final laterArrived = firstHttp.uploadArrived = Completer<void>();
        final releaseLater = firstHttp.releaseUpload = Completer<void>();
        final pendingSync = first.database.synchronize(
          timeout: const Duration(seconds: 20),
        );
        pendingSync.ignore();
        try {
          await manualArrived.future.timeout(const Duration(seconds: 20));
          final later = await first.database.execute(
            const DatabaseMutation.create(
              'notes',
              values: {'title': 'Flutter e2e queued after checkpoint'},
            ),
          );
          await laterArrived.future.timeout(const Duration(seconds: 20));
          releaseManual.complete();
          await pendingSync;
          expect((await first.database.diagnostics())['queued'], 1);
          expect(
            (await first.database.query(check)).map((row) => row['id']),
            contains(later),
          );
          releaseLater.complete();
          await until(third, (rows) => rows.any((row) => row['id'] == later));
        } finally {
          if (!releaseManual.isCompleted) releaseManual.complete();
          if (!releaseLater.isCompleted) releaseLater.complete();
          await pendingSync;
        }
        final uploadArrived = firstHttp.uploadArrived = Completer<void>();
        final releaseUpload = firstHttp.releaseUpload = Completer<void>();
        try {
          final rejected = await first.database.execute(
            const DatabaseMutation.create('notes', values: {'title': ''}),
          );
          await uploadArrived.future.timeout(const Duration(seconds: 20));
          final failure = expectLater(
            first.database.synchronize(timeout: const Duration(seconds: 20)),
            throwsA(
              isA<PebbleException>().having(
                (error) => error.code,
                'code',
                'SYNC_WRITE_REJECTED',
              ),
            ),
          );
          await first.database.diagnostics();
          releaseUpload.complete();
          await failure;
          expect(
            await first.database.rows('notes'),
            isNot(contains(containsPair('id', rejected))),
          );
          expect(
            (await first.database.syncFailures()).single['error'],
            isA<Map>(),
          );
        } finally {
          if (!releaseUpload.isCompleted) releaseUpload.complete();
        }
        await first.database.synchronize(timeout: const Duration(seconds: 20));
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

        final explicit = await worker.subscribe(
          const StreamSelection(name: 'notes'),
        );
        await explicit.events
            .firstWhere((state) => state == SubscriptionState.ready)
            .timeout(const Duration(seconds: 20));
        expect(await explicit.rows('notes'), isNotEmpty);
        await explicit.unsubscribe();
        await worker.realtime.stop();
        final pending = await worker.database.execute(
          const DatabaseMutation.create(
            'notes',
            values: {'title': 'Flutter e2e worker restart'},
          ),
        );
        await worker.close();
        worker = workerClient();
        expect(
          (await worker.auth.restoreSession())?.principal,
          firstUser.principal,
        );
        expect(
          await worker.database.query(
            DatabaseSql('SELECT id FROM notes WHERE id = ?', args: [pending]),
          ),
          [
            {'id': pending},
          ],
        );
        expect((await worker.database.diagnostics())['queued'], 1);
        await worker.realtime.start();
        await worker.database.synchronize(timeout: const Duration(seconds: 20));
        await until(third, (rows) => rows.any((row) => row['id'] == pending));
        final watch = StreamIterator(worker.database.watch(check));
        try {
          expect(await watch.moveNext(), isTrue);
          await worker.auth.logout();
          expect(
            await watch.moveNext().timeout(const Duration(seconds: 20)),
            isFalse,
          );
        } finally {
          await watch.cancel();
        }
        expect(worker.auth.currentUser, isNull);
        await expectLater(
          worker.database.rows('notes'),
          throwsA(
            isA<PebbleException>().having(
              (error) => error.code,
              'code',
              'AUTH_REQUIRED',
            ),
          ),
        );
        final other = await worker.auth.loginWithPassword(
          'flutter-alt@example.test',
          password,
        );
        expect(other.principal, isNot(firstUser.principal));
        await worker.database.replaceSchema(schema);
        expect(await worker.database.query(check), isEmpty);
        await worker.auth.loginWithPassword('swift@example.test', password);
        expect(
          (await worker.database.query(check)).map((row) => row['id']),
          contains(pending),
        );
      } finally {
        await first.close();
        await second.close();
        await third.close();
        await worker.close();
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

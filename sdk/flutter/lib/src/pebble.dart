import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:isolate';
import 'dart:typed_data';

import 'package:crypto/crypto.dart';
import 'package:http/http.dart' as http;
import 'package:http/io_client.dart';
import 'package:path/path.dart' as path;
import 'package:path_provider/path_provider.dart';

import 'auth.dart';
import 'core.dart';
import 'database.dart';
import 'installation_device.dart';
import 'sync.dart' hide DatabaseCheckpointRequest, SyncSubscription;
import 'sync.dart'
    as sync_core
    show DatabaseCheckpointRequest, SyncSubscription;
import 'stream_frames.dart';
import 'transport.dart';

part 'pebble_runtime.dart';
part 'pebble_worker.dart';
part 'pebble_auth.dart';
part 'pebble_users.dart';

class Pebble {
  Pebble(
    this.options, {
    http.Client? httpClient,
    SessionStore? sessionStore,
    Future<Directory> Function()? databaseDirectory,
    Future<String> Function()? deviceIdProvider,
    this.syncFormat = SyncFormat.ndjson,
    Map<String, Stream<List<int>> Function(Stream<List<int>>)> streamDecoders =
        const {},
  }) : _host = _WorkerHost(
         options,
         syncFormat,
         sessionStore ??
             (options.persistSession
                 ? const SecureSessionStore()
                 : MemorySessionStore()),
         databaseDirectory ?? getApplicationSupportDirectory,
         deviceIdProvider ?? platformDeviceId,
         httpClient,
         Map.unmodifiable(streamDecoders),
       ) {
    auth = AuthClient._remote(_host);
    database = DatabaseClient._(_host);
    realtime = RealtimeClient._(_host);
    functions = FunctionsClient._(_host);
    storage = StorageClient._(_host);
    users = UsersClient._(_host);
  }

  final PebbleOptions options;
  final SyncFormat syncFormat;
  final _WorkerHost _host;
  late final AuthClient auth;
  late final DatabaseClient database;
  late final RealtimeClient realtime;
  late final FunctionsClient functions;
  late final StorageClient storage;
  late final UsersClient users;

  static final _enabled = (_PebbleRuntime runtime, Null _) =>
      runtime.syncEnabled();
  static final _setEnabled = (_PebbleRuntime runtime, bool enabled) =>
      runtime.setSyncEnabled(enabled);
  static final _subscribe = (
    _PebbleRuntime runtime,
    StreamSelection selection,
  ) => runtime.createSubscription(selection);

  Future<bool> syncEnabled() =>
      _host.call(_Operation(_enabled, null, accountBound: true));
  Future<void> setSyncEnabled(bool enabled) =>
      _host.call(_Operation(_setEnabled, enabled, accountBound: true));

  Future<SyncSubscription> subscribe(StreamSelection selection) async {
    final (token, id) = await _host.call<(int, int)>(
      _Operation(_subscribe, selection, accountBound: true),
    );
    return SyncSubscription._(_host, token, id, selection);
  }

  /// Releases this client while retaining its session and local database.
  Future<void> close({bool discardPendingOAuth = false}) =>
      _host.close(discardPendingOAuth);
}

class RealtimeClient {
  RealtimeClient._(this._host);
  final _WorkerHost _host;

  static final _start = (_PebbleRuntime runtime, Null _) =>
      runtime.realtime.start();
  static final _stop = (_PebbleRuntime runtime, Null _) =>
      runtime.realtime.stop();

  Future<void> start() => _host.call(_Operation(_start, null));
  Future<void> stop() => _host.call(_Operation(_stop, null));
}

class SyncSubscription {
  SyncSubscription._(this._host, this._token, this.id, this.selection) {
    _host
        .watch<(SubscriptionState, String?)>(_Operation(_events, _token))
        .listen(
          (value) {
            error = value.$2;
            _state.set(value.$1);
          },
          onError: (Object cause) {
            error = cause.toString();
            _state.set(SubscriptionState.failed);
          },
          onDone: () {
            _state.set(SubscriptionState.unsubscribed);
            unawaited(_state.close());
          },
        );
  }

  final _WorkerHost _host;
  final int _token;
  final int id;
  final StreamSelection selection;
  final _state = StateStream(SubscriptionState.connecting);
  String? error;

  static final _events = (_PebbleRuntime runtime, int token) =>
      runtime.subscriptionEvents(token);
  static final _rows = (_PebbleRuntime runtime, (int, String) input) =>
      runtime.subscriptionRows(input.$1, input.$2);
  static final _release = (_PebbleRuntime runtime, (int, bool) input) =>
      runtime.releaseSubscription(input.$1, input.$2);

  SubscriptionState get state => _state.value;
  Stream<SubscriptionState> get events => _state.stream;
  Future<List<DatabaseRow>> rows(String name) =>
      _host.call(_Operation(_rows, (_token, name)));
  Future<void> unsubscribe() =>
      _host.call(_Operation(_release, (_token, false)));
  Future<void> unsubscribeAll() =>
      _host.call(_Operation(_release, (_token, true)));
}

class DatabaseCheckpointRequest {
  DatabaseCheckpointRequest._(this._host, this._epoch, this.id);
  final _WorkerHost _host;
  final int _epoch;
  final int id;

  static final _wait = (_PebbleRuntime runtime, (int, int, Duration) input) =>
      runtime.database.waitForCheckpoint(input.$1, input.$2, input.$3);

  Future<void> waitForSync({Duration timeout = const Duration(seconds: 60)}) =>
      _host.call(_Operation(_wait, (_epoch, id, timeout), accountBound: true));
}

class DatabaseClient {
  DatabaseClient._(this._host);
  final _WorkerHost _host;

  static final _replaceSchema = (_PebbleRuntime runtime, Json schema) =>
      runtime.database.replaceSchema(schema);
  static final _replaceRaw = (_PebbleRuntime runtime, List<Json> tables) =>
      runtime.database.replaceRawTables(tables);
  static final _triggers = (_PebbleRuntime runtime, String table) =>
      runtime.database.createRawTableCRUDTriggers(table);
  static final _write = (
    _PebbleRuntime runtime,
    List<DatabaseSql> statements,
  ) => runtime.database.writeTransaction(statements);
  static final _execute = (
    _PebbleRuntime runtime,
    List<DatabaseMutation> changes,
  ) => runtime.database.executeBatch(changes);
  static final _query = (_PebbleRuntime runtime, DatabaseSql statement) =>
      runtime.database.query(statement);
  static final _read = (_PebbleRuntime runtime, List<DatabaseSql> statements) =>
      runtime.database.read(statements);
  static final _observe = (
    _PebbleRuntime runtime,
    List<DatabaseSql> statements,
  ) => runtime.database.observe(statements);
  static final _status = (_PebbleRuntime runtime, Null _) =>
      runtime.database.syncStatuses();
  static final _failures = (_PebbleRuntime runtime, Null _) =>
      runtime.database.syncFailures();
  static final _diagnostics = (_PebbleRuntime runtime, Null _) =>
      runtime.database.diagnostics();
  static final _progress = (_PebbleRuntime runtime, Null _) =>
      runtime.database.syncDownloadProgress();
  static final _streams = (_PebbleRuntime runtime, Null _) =>
      runtime.database.syncStreams();
  static final _priorities = (_PebbleRuntime runtime, Null _) =>
      runtime.database.syncPriorities();
  static final _wake = (_PebbleRuntime runtime, Null _) =>
      runtime.database.syncInBackground();
  static final _checkpoint = (_PebbleRuntime runtime, Null _) =>
      runtime.database.requestCheckpoint();
  static final _sync = (_PebbleRuntime runtime, Duration timeout) =>
      runtime.database.synchronize(timeout: timeout);
  static final _resync = (_PebbleRuntime runtime, (bool, bool) input) => runtime
      .database
      .triggerResync(clearProgress: input.$1, redownload: input.$2);
  static final _clear = (_PebbleRuntime runtime, (bool, bool, bool) input) =>
      runtime.database.clearCache(
        clearLocal: input.$1,
        soft: input.$2,
        discardPending: input.$3,
      );

  Future<void> replaceSchema(Json schema) =>
      _host.call(_Operation(_replaceSchema, schema, accountBound: true));
  Future<void> replaceRawTables(List<Json> tables) =>
      _host.call(_Operation(_replaceRaw, tables, accountBound: true));
  Future<void> createRawTableCRUDTriggers(String table) =>
      _host.call(_Operation(_triggers, table, accountBound: true));
  Future<int> writeTransaction(List<DatabaseSql> queries) =>
      _host.call(_Operation(_write, queries, accountBound: true));
  Future<String> execute(DatabaseMutation mutation) async =>
      (await executeBatch([mutation])).single;
  Future<List<String>> executeBatch(List<DatabaseMutation> mutations) =>
      _host.call(_Operation(_execute, mutations, accountBound: true));
  Future<List<DatabaseRow>> query(DatabaseSql input) =>
      _host.call(_Operation(_query, input, accountBound: true));
  Future<List<List<DatabaseRow>>> read(List<DatabaseSql> input) =>
      _host.call(_Operation(_read, input, accountBound: true));
  Future<List<DatabaseRow>> rows(String table) =>
      query(DatabaseSql('SELECT * FROM "${table.replaceAll('"', '""')}"'));
  Stream<List<DatabaseRow>> watch(DatabaseSql input) =>
      observe([input]).map((rows) => rows.single);
  Stream<List<List<DatabaseRow>>> observe(List<DatabaseSql> input) =>
      _host.watch(_Operation(_observe, input, accountBound: true));
  Stream<DatabaseSyncStatus> syncStatuses() =>
      _host.watch(_Operation(_status, null));
  Future<List<Json>> syncFailures() =>
      _host.call(_Operation(_failures, null, accountBound: true));
  Future<Json> diagnostics() =>
      _host.call(_Operation(_diagnostics, null, accountBound: true));
  Future<List<Json>> syncDownloadProgress() =>
      _host.call(_Operation(_progress, null, accountBound: true));
  Future<List<Json>> syncStreams() =>
      _host.call(_Operation(_streams, null, accountBound: true));
  Future<List<Json>> syncPriorities() =>
      _host.call(_Operation(_priorities, null, accountBound: true));
  Future<void> syncInBackground() =>
      _host.call(_Operation(_wake, null, accountBound: true));
  Future<DatabaseCheckpointRequest> requestCheckpoint() async {
    final (epoch, id) = await _host.call<(int, int)>(
      _Operation(_checkpoint, null, accountBound: true),
    );
    return DatabaseCheckpointRequest._(_host, epoch, id);
  }

  Future<DatabaseSyncSummary> synchronize({
    Duration timeout = const Duration(seconds: 60),
  }) => _host.call(_Operation(_sync, timeout, accountBound: true));
  Future<void> triggerResync({
    bool clearProgress = false,
    bool redownload = false,
  }) => _host.call(
    _Operation(_resync, (clearProgress, redownload), accountBound: true),
  );
  Future<void> clearCache({
    bool clearLocal = true,
    bool soft = false,
    bool discardPending = false,
  }) => _host.call(
    _Operation(_clear, (clearLocal, soft, discardPending), accountBound: true),
  );
}

class FunctionsClient {
  FunctionsClient._(this._host);
  final _WorkerHost _host;

  static final _list = (_PebbleRuntime runtime, Null _) =>
      runtime.functions.list();
  static final _invoke = (_PebbleRuntime runtime, (String, Object?) input) =>
      runtime.functions.invoke(input.$1, input: input.$2);

  Future<List<Json>> list() =>
      _host.call(_Operation(_list, null, accountBound: true));
  Future<Object?> invoke(
    String name, {
    Object? input = const <String, Object?>{},
  }) => _host.call(_Operation(_invoke, (name, input), accountBound: true));
}

class StorageClient {
  StorageClient._(this._host);
  final _WorkerHost _host;

  static final _upload = (_PebbleRuntime runtime, Uint8List jpeg) =>
      runtime.storage.uploadAvatar(jpeg);
  static final _download = (_PebbleRuntime runtime, Null _) =>
      runtime.storage.downloadAvatar();

  Future<PebbleUser> uploadAvatar(Uint8List jpeg) =>
      _host.call(_Operation(_upload, jpeg, accountBound: true));
  Future<Uint8List> downloadAvatar() =>
      _host.call(_Operation(_download, null, accountBound: true));
}

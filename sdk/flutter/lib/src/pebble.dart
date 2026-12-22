import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:crypto/crypto.dart';
import 'package:http/http.dart' as http;
import 'package:http/io_client.dart';
import 'package:path/path.dart' as path;
import 'package:path_provider/path_provider.dart';

import 'auth.dart';
import 'core.dart';
import 'database.dart';
import 'sync.dart';
import 'stream_frames.dart';
import 'transport.dart';

class Pebble {
  static final _ownedDatabasePaths = <String>{};

  Pebble(
    this.options, {
    http.Client? httpClient,
    SessionStore? sessionStore,
    Future<Directory> Function()? databaseDirectory,
    this.syncFormat = SyncFormat.ndjson,
    Map<String, Stream<List<int>> Function(Stream<List<int>>)> streamDecoders =
        const {},
  }) : _http = httpClient ?? IOClient(HttpClient()..autoUncompress = false),
       _ownsHttp = httpClient == null,
       _directory = databaseDirectory ?? getApplicationSupportDirectory,
       _decoders = Map.unmodifiable({'zstd': zstdStream, ...streamDecoders}) {
    final store =
        sessionStore ??
        (options.persistSession
            ? const SecureSessionStore()
            : MemorySessionStore());
    auth = AuthClient(Transport(options, _http), store, _installationId);
    database = DatabaseClient._(this);
    realtime = RealtimeClient._(this);
    functions = FunctionsClient._(auth);
    storage = StorageClient._(auth);
    _authEvents = auth.events.listen((user) {
      if (user?.principal != _principal) {
        _principal = user?.principal;
        _eventsStop?.cancel();
        unawaited(_serialize(_replaceDatabase).catchError((Object _) {}));
      }
      _startEvents();
    });
  }

  final PebbleOptions options;
  final SyncFormat syncFormat;
  final http.Client _http;
  final bool _ownsHttp;
  final Future<Directory> Function() _directory;
  final Map<String, Stream<List<int>> Function(Stream<List<int>>)> _decoders;
  late final AuthClient auth;
  late final DatabaseClient database;
  late final RealtimeClient realtime;
  late final FunctionsClient functions;
  late final StorageClient storage;
  late final StreamSubscription<PebbleUser?> _authEvents;
  final _syncState = StateStream<SyncCoordinator?>(null);

  Future<void> _operations = Future.value();
  Future<String>? _deviceId;
  String? _principal;
  String? _openedPrincipal;
  SyncCoordinator? _sync;
  RandomAccessFile? _databaseLock;
  String? _databasePath;
  Cancellation? _eventsStop;
  bool _foreground = false;
  bool _closed = false;
  Future<void>? _closing;

  Future<T> _serialize<T>(Future<T> Function() call) {
    final next = _operations.then((_) => call());
    _operations = next.then<void>((_) {}, onError: (Object _, StackTrace _) {});
    return next;
  }

  Future<Directory> _root() async =>
      Directory(path.join((await _directory()).path, 'PebbleFlutter'))
          .create(recursive: true);

  Future<String> _installationId() => _deviceId ??= () async {
    final file = File(path.join((await _root()).path, 'installation'));
    if (await file.exists()) {
      final value = await file.readAsString();
      if (installationIdPattern.hasMatch(value)) return value;
    }
    final id = newInstallationId();
    final temporary = File('${file.path}.$id.tmp');
    await temporary.writeAsString(id, flush: true);
    await temporary.rename(file.path);
    return id;
  }();

  Future<void> _replaceDatabase() async {
    final principal = _closed ? null : auth.currentUser?.principal;
    if (_openedPrincipal == principal) return;
    final previous = _sync;
    _sync = null;
    _syncState.set(null);
    _openedPrincipal = null;
    if (previous != null) {
      try {
        try {
          await previous.close();
        } finally {
          await previous.db.close();
        }
      } finally {
        try {
          await _databaseLock?.close();
        } finally {
          _ownedDatabasePaths.remove(_databasePath);
          _databasePath = null;
        }
        _databaseLock = null;
      }
    }
    if (principal == null || _closed) return;
    final key = sha256.convert(utf8.encode('${options.namespace}|$principal'));
    final root = await _root();
    final directory = await Directory(path.join(root.path, key.toString()))
        .create(recursive: true);
    final owner = await directory.resolveSymbolicLinks();
    if (!_ownedDatabasePaths.add(owner)) {
      throw const PebbleException(
        'DATABASE_BUSY',
        'Another Pebble client owns this database',
      );
    }
    RandomAccessFile? lock;
    AccountDatabase? opened;
    try {
      lock = await File(path.join(owner, 'owner.lock'))
          .open(mode: FileMode.append);
      await lock.lock(FileLock.exclusive);
      final db = opened = await AccountDatabase.open(
        path.join(owner, 'v1.sqlite'),
        principal,
      );
      if (_closed || principal != auth.currentUser?.principal) {
        return;
      }
      final coordinator = SyncCoordinator(
        db,
        auth,
        options,
        principal,
        syncFormat,
        _decoders,
      );
      await coordinator.refreshStatus();
      final enabled = await db.command<bool>('syncEnabled');
      if (_closed || principal != auth.currentUser?.principal) {
        await coordinator.close();
        return;
      }
      _databaseLock = lock;
      _databasePath = owner;
      _openedPrincipal = principal;
      _sync = coordinator;
      _syncState.set(coordinator);
      if (_foreground && enabled) coordinator.start();
    } finally {
      if (_databasePath != owner) {
        try {
          await opened?.close();
        } finally {
          try {
            await lock?.close();
          } finally {
            _ownedDatabasePaths.remove(owner);
          }
        }
      }
    }
  }

  Future<SyncCoordinator> _account() => _serialize(() async {
    if (_closed) throw StateError('Pebble is closed');
    await _replaceDatabase();
    return _sync ??
        (throw const PebbleException(
          'AUTH_REQUIRED',
          'Sign in before opening the local database',
        ));
  });

  void _startEvents() {
    if (!_foreground || _closed || auth.currentUser == null) return;
    if (_eventsStop case final Cancellation running when !running.cancelled)
      return;
    final stop = Cancellation();
    _eventsStop = stop;
    final principal = auth.currentUser?.principal;
    unawaited(() async {
      while (!stop.cancelled && principal == auth.currentUser?.principal) {
        try {
          await auth.receiveEvents(stop);
        } on Exception {
          if (stop.cancelled || principal != auth.currentUser?.principal) break;
        }
        await delayUntilCancelled(const Duration(seconds: 2), stop);
      }
    }());
  }

  Future<bool> syncEnabled() async =>
      (await _account()).db.command<bool>('syncEnabled');

  Future<void> setSyncEnabled(bool enabled) => _serialize(() async {
    await _replaceDatabase();
    final sync =
        _sync ??
        (throw const PebbleException(
          'AUTH_REQUIRED',
          'Sign in before enabling sync',
        ));
    await sync.db.command<void>('setSyncEnabled', enabled);
    if (!enabled) {
      await sync.stop();
    } else if (_foreground) {
      sync.start();
    }
    await sync.refreshStatus();
  });

  Future<SyncSubscription> subscribe(StreamSelection selection) async =>
      (await _account()).subscribe(selection);

  /// Releases this client while retaining its session and local database.
  /// Use [discardPendingOAuth] when switching away from a server.
  Future<void> close({bool discardPendingOAuth = false}) =>
      _closing ??= _close(discardPendingOAuth);

  Future<void> _close(bool discardPendingOAuth) async {
    _closed = true;
    _eventsStop?.cancel();
    try {
      await Future.wait([
        auth.close(discardPendingOAuth: discardPendingOAuth),
        _authEvents.cancel(),
        _serialize(_replaceDatabase),
      ]);
    } finally {
      if (_ownsHttp) _http.close();
      await _syncState.close();
    }
  }
}

class RealtimeClient {
  RealtimeClient._(this._pebble);
  final Pebble _pebble;

  Future<void> start() => _pebble._serialize(() async {
    if (_pebble._closed) throw StateError('Pebble is closed');
    _pebble._foreground = true;
    await _pebble._replaceDatabase();
    _pebble._startEvents();
    if (_pebble._sync case final SyncCoordinator sync) {
      if (await sync.db.command<bool>('syncEnabled')) sync.start();
    }
  });

  Future<void> stop() => _pebble._serialize(() async {
    _pebble._foreground = false;
    _pebble._eventsStop?.cancel();
    await _pebble._sync?.stop();
  });
}

class DatabaseClient {
  DatabaseClient._(this._pebble);
  final Pebble _pebble;

  Future<AccountDatabase> get _db async => (await _pebble._account()).db;

  Future<void> replaceSchema(Json schema) async =>
      (await _db).command<void>('schema', schema);
  Future<void> replaceRawTables(List<Json> tables) async =>
      (await _db).command<void>('raw', tables);
  Future<void> createRawTableCRUDTriggers(String table) async =>
      (await _db).command<void>('rawTriggers', table);
  Future<int> writeTransaction(List<DatabaseSql> queries) async =>
      (await _db).command<int>('write', queries);
  Future<String> execute(DatabaseMutation mutation) async =>
      (await executeBatch([mutation])).single;
  Future<List<String>> executeBatch(List<DatabaseMutation> mutations) async =>
      (await _db).command<List<String>>('mutate', mutations);
  Future<List<DatabaseRow>> query(DatabaseSql input) async =>
      (await _db).query(input);
  Future<List<List<DatabaseRow>>> read(List<DatabaseSql> input) async =>
      (await _db).read(input);
  Future<List<DatabaseRow>> rows(String table) =>
      query(DatabaseSql('SELECT * FROM "${table.replaceAll('"', '""')}"'));
  Stream<List<DatabaseRow>> watch(DatabaseSql input) async* {
    yield* (await _db).watch(input);
  }

  Stream<List<List<DatabaseRow>>> observe(List<DatabaseSql> input) async* {
    yield* (await _db).observe(input);
  }

  Stream<DatabaseSyncStatus> syncStatuses() => Stream.multi((listener) {
    StreamSubscription<DatabaseSyncStatus>? account;
    int generation = 0;
    final coordinator = _pebble._syncState.stream.listen((current) {
      final active = ++generation;
      unawaited(account?.cancel());
      if (current == null) {
        listener.addSync(
          const DatabaseSyncStatus(
            {},
            connected: false,
            connecting: false,
            uploading: false,
          ),
        );
      } else {
        account = current.statuses.listen((event) {
          if (active == generation) listener.add(event);
        }, onError: listener.addError);
      }
    }, onDone: listener.close);
    listener.onCancel = () async {
      await coordinator.cancel();
      await account?.cancel();
    };
  });
  Future<List<Json>> syncFailures() async =>
      (await _db).command<List<Json>>('failures');

  /// Summary suitable for diagnostics without account IDs or business values.
  Future<Json> diagnostics() async {
    final sync = await _pebble._account();
    final data = await sync.db.command<Json>('status');
    final state = sync.currentStatus;
    return Map.unmodifiable({
      'environment': _pebble.options.environment.name,
      'enabled': data['enabled'],
      'connected': state.connected,
      'queued': data['queued'],
      'failed': data['failed'],
      'applied_checkpoint': data['applied'],
      'download_error': state.downloadError,
      'upload_error': state.uploadError,
    });
  }

  Future<List<Json>> syncDownloadProgress() async =>
      ((await (await _db).command<Json>('status'))['progress'] as List)
          .cast<Json>();
  Future<List<Json>> syncStreams() async =>
      ((await (await _db).command<Json>('status'))['subscriptions'] as List)
          .cast<Json>();
  Future<List<Json>> syncPriorities() async {
    final byPriority = <int, Json>{};
    for (final bucket in await syncDownloadProgress()) {
      final priority = bucket['priority'] as int;
      final previous = byPriority.putIfAbsent(
        priority,
        () => {'priority': priority, 'downloaded': 0, 'total': 0},
      );
      previous['downloaded'] =
          (previous['downloaded'] as int) + (bucket['downloaded'] as int);
      previous['total'] = (previous['total'] as int) + (bucket['total'] as int);
    }
    return byPriority.values.toList();
  }

  Future<void> syncInBackground() async => (await _pebble._account()).wake();
  Future<DatabaseCheckpointRequest> requestCheckpoint() async =>
      (await _pebble._account()).requestCheckpoint();
  Future<DatabaseSyncSummary> synchronize({
    Duration timeout = const Duration(seconds: 60),
  }) async => (await _pebble._account()).synchronize(timeout: timeout);
  Future<void> triggerResync({
    bool clearProgress = false,
    bool redownload = false,
  }) =>
      _maintenance('resync', (clearProgress, redownload), requireEnabled: true);
  Future<void> clearCache({
    bool clearLocal = true,
    bool soft = false,
    bool discardPending = false,
  }) => _maintenance('clear', (clearLocal, soft, discardPending));

  Future<void> _maintenance(
    String command,
    Object params, {
    bool requireEnabled = false,
  }) => _pebble._serialize(() async {
    await _pebble._replaceDatabase();
    final coordinator =
        _pebble._sync ??
        (throw const PebbleException(
          'AUTH_REQUIRED',
          'Sign in before changing the cache',
        ));
    final enabled = await coordinator.db.command<bool>('syncEnabled');
    if (requireEnabled && !enabled) {
      throw const PebbleException('SYNC_PAUSED', 'Pebble sync is paused');
    }
    await coordinator.stop();
    try {
      await coordinator.db.command<void>(command, params);
      if (command == 'clear') await coordinator.closeSubscriptions();
    } finally {
      if (enabled && _pebble._foreground) coordinator.start();
    }
  });
}

class FunctionsClient {
  FunctionsClient._(this._auth);
  final AuthClient _auth;

  Future<List<Json>> list() async =>
      (decodeObject(await _auth.send('GET', 'api/cloud/v1/methods'))['methods']
              as List)
          .map(object)
          .toList(growable: false);

  Future<Object?> invoke(
    String name, {
    Object? input = const <String, Object?>{},
  }) async => decodeObject(
    await _auth.send(
      'POST',
      'api/cloud/v1/call',
      body: {'name': name, 'input': input},
    ),
  )['result'];
}

class StorageClient {
  StorageClient._(this._auth);
  final AuthClient _auth;

  Future<PebbleUser> uploadAvatar(Uint8List jpeg) {
    if (jpeg.length > 1 << 20 ||
        jpeg.length < 4 ||
        jpeg[0] != 0xff ||
        jpeg[1] != 0xd8) {
      throw const PebbleException(
        'INVALID_AVATAR',
        'Use a JPEG of at most 1 MiB',
      );
    }
    return _auth.updateProfile(avatarJpeg: jpeg);
  }

  Future<Uint8List> downloadAvatar() =>
      _auth.send('GET', 'api/auth/v1/me/avatar');
}

part of 'pebble.dart';

class _PebbleRuntime {
  _PebbleRuntime(
    this.options, {
    required this.acquirePath,
    required this.releasePath,
    required this.inlineDatabase,
    http.Client? httpClient,
    required SessionStore sessionStore,
    required Future<Directory> Function() databaseDirectory,
    required Future<String> Function() deviceId,
    this.syncFormat = SyncFormat.ndjson,
    Map<String, Stream<List<int>> Function(Stream<List<int>>)> streamDecoders =
        const {},
  }) : _http = httpClient ?? IOClient(HttpClient()..autoUncompress = false),
       _ownsHttp = httpClient == null,
       _directory = databaseDirectory,
       _decoders = Map.unmodifiable({'zstd': zstdStream, ...streamDecoders}) {
    auth = AuthEngine(Transport(options, _http), sessionStore, deviceId);
    database = _RuntimeDatabase._(this);
    realtime = _RuntimeRealtime._(this);
    functions = _RuntimeFunctions._(auth);
    storage = _RuntimeStorage._(auth);
    users = _RuntimeUsers(this);
    _authEvents = auth.events.listen((user) {
      if (user?.principal != _principal) {
        _principal = user?.principal;
        _eventsStop?.cancel();
        unawaited(_serialize(_replaceDatabase).catchError((Object _) {}));
      }
      _startEvents();
    });
  }

  final Future<void> Function(String) acquirePath;
  final Future<void> Function(String) releasePath;
  final bool inlineDatabase;
  final PebbleOptions options;
  final SyncFormat syncFormat;
  final http.Client _http;
  final bool _ownsHttp;
  final Future<Directory> Function() _directory;
  final Map<String, Stream<List<int>> Function(Stream<List<int>>)> _decoders;
  late final AuthEngine auth;
  late final _RuntimeDatabase database;
  late final _RuntimeRealtime realtime;
  late final _RuntimeFunctions functions;
  late final _RuntimeStorage storage;
  late final _RuntimeUsers users;
  late final StreamSubscription<PebbleUser?> _authEvents;
  final _syncState = StateStream<SyncCoordinator?>(null);

  Future<void> _operations = Future.value();
  String? _principal;
  String? _openedPrincipal;
  SyncCoordinator? _sync;
  RandomAccessFile? _databaseLock;
  String? _databasePath;
  Cancellation? _eventsStop;
  bool _foreground = false;
  bool _closed = false;
  Future<void>? _closing;
  int _cacheEpoch = 0;
  int _subscriptionSequence = 0;
  final _subscriptions = <int, sync_core.SyncSubscription>{};

  Future<T> _serialize<T>(Future<T> Function() call) {
    final next = _operations.then((_) => call());
    _operations = next.then<void>((_) {}, onError: (Object _, StackTrace _) {});
    return next;
  }

  Future<Directory> _root() async =>
      Directory(path.join((await _directory()).path, 'PebbleFlutter'))
          .create(recursive: true);

  Future<void> _replaceDatabase() async {
    final principal = _closed ? null : auth.currentUser?.principal;
    if (_openedPrincipal == principal) return;
    _cacheEpoch++;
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
          await releasePath(_databasePath!);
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
    await acquirePath(owner);
    RandomAccessFile? lock;
    AccountDatabase? opened;
    try {
      lock = await File(path.join(owner, 'owner.lock'))
          .open(mode: FileMode.append);
      await lock.lock(FileLock.exclusive);
      final db = opened = inlineDatabase
          ? AccountDatabase.inProcess(path.join(owner, 'v1.sqlite'), principal)
          : await AccountDatabase.open(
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
            await releasePath(owner);
          }
        }
      }
    }
  }

  void _requireGeneration(int generation) {
    if (auth.generation != generation) {
      throw const PebbleException(
        'SESSION_CHANGED',
        'The active Pebble session changed',
      );
    }
  }

  Future<SyncCoordinator> _account() {
    final generation = auth.generation;
    return _serialize(() async {
      if (_closed) throw StateError('Pebble is closed');
      _requireGeneration(generation);
      await _replaceDatabase();
      _requireGeneration(generation);
      return _sync ??
          (throw const PebbleException(
            'AUTH_REQUIRED',
            'Sign in before opening the local database',
          ));
    });
  }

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

  Future<void> setSyncEnabled(bool enabled) {
    final generation = auth.generation;
    return _serialize(() async {
      _requireGeneration(generation);
      await _replaceDatabase();
      _requireGeneration(generation);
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
  }

  Future<sync_core.SyncSubscription> subscribe(
    StreamSelection selection,
  ) async => (await _account()).subscribe(selection);

  Future<(int, int)> createSubscription(StreamSelection selection) async {
    final handle = await subscribe(selection);
    final token = ++_subscriptionSequence;
    _subscriptions[token] = handle;
    handle.events.listen((_) {}, onDone: () => _subscriptions.remove(token));
    return (token, handle.id);
  }

  Stream<(SubscriptionState, String?)> subscriptionEvents(int token) {
    final handle = _subscriptions[token];
    return handle == null
        ? Stream.value((SubscriptionState.unsubscribed, null))
        : handle.events.map((state) => (state, handle.error));
  }

  Future<List<DatabaseRow>> subscriptionRows(int token, String table) async {
    final handle = _subscriptions[token];
    if (handle == null) {
      throw const PebbleException(
        'SUBSCRIPTION_CLOSED',
        'Subscription is closed',
      );
    }
    return handle.rows(table);
  }

  Future<void> releaseSubscription(int token, bool all) async {
    final handle = _subscriptions[token];
    if (all) {
      await handle?.unsubscribeAll();
    } else {
      await handle?.unsubscribe();
    }
  }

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
      await users.changes.close();
      await _syncState.close();
    }
  }
}

class _RuntimeRealtime {
  _RuntimeRealtime._(this._pebble);
  final _PebbleRuntime _pebble;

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

class _RuntimeDatabase {
  _RuntimeDatabase._(this._pebble);
  final _PebbleRuntime _pebble;

  Future<AccountDatabase> get _db async => (await _pebble._account()).db;

  Future<void> replaceSchema(Json schema) async =>
      (await _db).command<void>('schema', schema);
  Future<void> replaceRawTables(List<Json> tables) async =>
      (await _db).command<void>('raw', tables);
  Future<void> createRawTableCRUDTriggers(String table) async =>
      (await _db).command<void>('rawTriggers', table);
  Future<int> writeTransaction(List<DatabaseSql> queries) async =>
      (await _db).command<int>('write', queries);
  Future<List<String>> executeBatch(List<DatabaseMutation> mutations) async =>
      (await _db).command<List<String>>('mutate', mutations);
  Future<List<DatabaseRow>> query(DatabaseSql input) async =>
      (await _db).query(input);
  Future<List<List<DatabaseRow>>> read(List<DatabaseSql> input) async =>
      (await _db).read(input);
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
  Future<(int, int)> requestCheckpoint() async {
    final coordinator = await _pebble._account();
    final epoch = _pebble._cacheEpoch;
    final request = await coordinator.requestCheckpoint();
    return (epoch, request.id);
  }

  Future<void> waitForCheckpoint(int epoch, int id, Duration timeout) async {
    final coordinator = await _pebble._account();
    if (epoch != _pebble._cacheEpoch) {
      throw const PebbleException(
        'SESSION_CHANGED',
        'Checkpoint belongs to a closed cache',
      );
    }
    await sync_core.DatabaseCheckpointRequest(
      coordinator,
      id,
    ).waitForSync(timeout: timeout);
  }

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
  }) {
    final generation = _pebble.auth.generation;
    return _pebble._serialize(() async {
      _pebble._requireGeneration(generation);
      await _pebble._replaceDatabase();
      _pebble._requireGeneration(generation);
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
        _pebble._requireGeneration(generation);
        await coordinator.db.command<void>(command, params);
        if (command == 'clear') {
          _pebble._cacheEpoch++;
          await coordinator.closeSubscriptions();
        }
      } finally {
        if (enabled &&
            _pebble._foreground &&
            generation == _pebble.auth.generation) {
          coordinator.start();
        }
      }
    });
  }
}

class _RuntimeFunctions {
  _RuntimeFunctions._(this._auth);
  final AuthEngine _auth;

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

class _RuntimeStorage {
  _RuntimeStorage._(this._auth);
  final AuthEngine _auth;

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

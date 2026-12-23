part of 'pebble.dart';

enum _Verb {
  ready,
  call,
  result,
  error,
  listen,
  data,
  done,
  cancel,
  pause,
  resume,
  host,
  hostResult,
  hostError,
  auth,
  diagnostic,
  close,
}

typedef _Message = (_Verb, int, Object?);
typedef _Send = void Function(_Message);
typedef _HostCall = Future<Object?> Function(String, Object?);

abstract class _Command {
  bool get accountBound => false;

  FutureOr<Object?> run(_PebbleRuntime runtime);
}

// Use static tear-offs so an invocation never captures the host's SDK instance.
class _Operation<A, R> extends _Command {
  _Operation(this.operation, this.argument, {this.accountBound = false});
  final FutureOr<R> Function(_PebbleRuntime, A) operation;
  final A argument;
  @override
  final bool accountBound;

  @override
  FutureOr<R> run(_PebbleRuntime runtime) => operation(runtime, argument);
}

class _AuthOperation<A, R> extends _Command {
  _AuthOperation(this.operation, this.argument, {this.accountBound = false});
  final FutureOr<R> Function(AuthEngine, A) operation;
  final A argument;
  @override
  final bool accountBound;

  @override
  FutureOr<R> run(_PebbleRuntime runtime) => operation(runtime.auth, argument);
}

Object _sendableError(Object error) => switch (error) {
  PebbleException() ||
  TimeoutException() ||
  StateError() ||
  FormatException() ||
  SocketException() => error,
  ArgumentError() => ArgumentError(error.message),
  _ => StateError(error.toString()),
};

class _WorkerHost {
  _WorkerHost(
    this.options,
    this.format,
    this.store,
    this.directory,
    this.deviceId,
    this.httpClient,
    this.decoders,
  ) {
    _ready.future.ignore();
  }

  static final _ownedPaths = <String>{};
  final _paths = <String>{};
  final PebbleOptions options;
  final SyncFormat format;
  final SessionStore store;
  final Future<Directory> Function() directory;
  final Future<String> Function() deviceId;
  final http.Client? httpClient;
  final Map<String, Stream<List<int>> Function(Stream<List<int>>)> decoders;
  final auth = StateStream<(PebbleUser?, int)>((null, 0));
  final _pending = <int, Completer<Object?>>{};
  final _streams = <int, StreamController<Object?>>{};
  final _ready = Completer<_Send>();
  _Send? _send;
  ReceivePort? _port;
  Isolate? _isolate;
  int _sequence = 0;
  bool _started = false;
  bool _quitting = false;
  Object? _exit;
  Future<void>? _closing;

  Future<_Send> _connection() async {
    if (_exit case final error?) throw error;
    if (!_started) {
      _started = true;
      try {
        if (httpClient != null || decoders.isNotEmpty) {
          final server = _WorkerServer(_receive);
          final runtime = _PebbleRuntime(
            options,
            syncFormat: format,
            sessionStore: store,
            databaseDirectory: directory,
            deviceId: deviceId,
            httpClient: httpClient,
            streamDecoders: decoders,
            inlineDatabase: false,
            acquirePath: (path) async {
              await _hostCall('acquire', path);
            },
            releasePath: (path) async {
              await _hostCall('release', path);
            },
          );
          _connected(server.receive);
          server.attach(runtime);
        } else {
          final port = _port = ReceivePort();
          port.listen((message) {
            if (message is _Message) {
              _receive(message);
            } else {
              _finish(
                const PebbleException(
                  'SDK_WORKER_EXITED',
                  'The Pebble worker exited',
                ),
              );
            }
          });
          final worker = await Isolate.spawn(
            _startWorker,
            (port.sendPort, _workerOptions(options), format),
            debugName: 'Pebble SDK',
            onExit: port.sendPort,
            onError: port.sendPort,
          );
          _isolate = worker;
          if (_exit != null) worker.kill();
        }
      } catch (error) {
        _finish(error);
      }
    }
    return _ready.future;
  }

  void _connected(_Send send) {
    _send = send;
    _ready.complete(send);
  }

  Future<R> call<R>(_Command command) async {
    if (_quitting) throw StateError('Pebble is closed');
    return _request<R>(_Verb.call, _scope(command));
  }

  (_Command, int?) _scope(_Command command) =>
      (command, command.accountBound ? auth.value.$2 : null);

  Future<R> _request<R>(_Verb verb, Object? value) async {
    final send = await _connection();
    if (_exit case final error?) throw error;
    final id = ++_sequence;
    final pending = Completer<Object?>();
    _pending[id] = pending;
    try {
      send((verb, id, value));
      return await pending.future as R;
    } finally {
      _pending.remove(id);
    }
  }

  Stream<T> watch<T>(_Command command) => Stream<T>.multi((listener) {
    final subscription = watchOnce<T>(
      command,
    ).listen(listener.add, onError: listener.addError, onDone: listener.close);
    listener.onCancel = subscription.cancel;
  });

  Stream<T> watchOnce<T>(_Command command) {
    final id = ++_sequence;
    final scoped = _scope(command);
    _Send? send;
    final controller = StreamController<T>();
    controller.onListen = () async {
      _streams[id] = controller;
      try {
        if (_quitting) throw StateError('Pebble is closed');
        final connection = await _connection();
        if (!_streams.containsKey(id)) return;
        send = connection;
        connection((_Verb.listen, id, scoped));
        if (controller.isPaused) connection((_Verb.pause, id, null));
      } catch (error, stack) {
        if (_streams.remove(id) != null) {
          controller.addError(error, stack);
          unawaited(controller.close());
        }
      }
    };
    controller.onPause = () => send?.call((_Verb.pause, id, null));
    controller.onResume = () => send?.call((_Verb.resume, id, null));
    controller.onCancel = () {
      if (_streams.remove(id) != null) {
        send?.call((_Verb.cancel, id, null));
        unawaited(controller.close());
      }
    };
    return controller.stream;
  }

  void _receive(_Message message) {
    if (_exit != null) return;
    final (verb, id, value) = message;
    switch (verb) {
      case _Verb.ready:
        _connected((value as SendPort).send);
      case _Verb.result:
        _pending.remove(id)?.complete(value);
      case _Verb.error:
        final (Object error, String stack) = value as (Object, String);
        final trace = StackTrace.fromString(stack);
        final pending = _pending.remove(id);
        if (pending != null) {
          pending.completeError(error, trace);
        } else {
          _streams[id]?.addError(error, trace);
        }
      case _Verb.data:
        _streams[id]?.add(value);
      case _Verb.done:
        unawaited(_streams.remove(id)?.close());
      case _Verb.auth:
        auth.set(value as (PebbleUser?, int));
      case _Verb.diagnostic:
        options.report(value as Json);
      case _Verb.host:
        final (operation, argument) = value as (String, Object?);
        unawaited(() async {
          try {
            final result = await _hostCall(operation, argument);
            _send?.call((_Verb.hostResult, id, result));
          } catch (error, stack) {
            _send?.call((
              _Verb.hostError,
              id,
              (_sendableError(error), '$stack'),
            ));
          }
        }());
      default:
        throw StateError('Invalid message from the Pebble worker');
    }
  }

  Future<Object?> _hostCall(String operation, Object? argument) async {
    if (_exit case final error?) throw error;
    switch (operation) {
      case 'directory':
        return (await directory()).path;
      case 'deviceId':
        return deviceId();
      case 'read':
        return store.read(argument as String);
      case 'write':
        final (key, value) = argument as (String, String?);
        await store.write(key, value);
      case 'acquire':
        final path = argument as String;
        if (!_ownedPaths.add(path)) {
          throw const PebbleException(
            'DATABASE_BUSY',
            'Another Pebble client owns this database',
          );
        }
        _paths.add(path);
      case 'release':
        final path = argument as String;
        if (_paths.remove(path)) _ownedPaths.remove(path);
      default:
        throw StateError('Unknown Pebble host operation');
    }
    return null;
  }

  Future<void> close(bool discardOAuth) {
    _quitting = true;
    return _closing ??= _close(discardOAuth);
  }

  Future<void> _close(bool discardOAuth) async {
    try {
      if (_started && _exit == null) {
        final closing = _request<void>(_Verb.close, discardOAuth);
        await (httpClient != null || decoders.isNotEmpty
            ? closing
            : closing.timeout(const Duration(seconds: 45)));
      }
    } finally {
      _finish(StateError('Pebble is closed'), graceful: true);
    }
  }

  void _finish(Object error, {bool graceful = false}) {
    if (_exit != null) return;
    _exit = error;
    if (_started && !_ready.isCompleted) _ready.completeError(error);
    _port?.close();
    _isolate?.kill();
    _send = null;
    final pendingError = graceful
        ? const PebbleException(
            'SESSION_CHANGED',
            'The active Pebble session changed',
          )
        : error;
    for (final pending in _pending.values) {
      pending.completeError(pendingError);
    }
    _pending.clear();
    for (final stream in _streams.values) {
      if (!graceful) stream.addError(error);
      unawaited(stream.close());
    }
    _streams.clear();
    auth.set((null, auth.value.$2 + 1));
    unawaited(auth.close());
    _ownedPaths.removeAll(_paths);
    _paths.clear();
  }
}

PebbleOptions _workerOptions(
  PebbleOptions options, {
  void Function(Json)? report,
}) => PebbleOptions(
  baseUrl: options.baseUrl,
  environment: options.environment,
  allowInsecureDevelopment: options.allowInsecureDevelopment,
  persistSession: options.persistSession,
  includeDefaultStreams: options.includeDefaultStreams,
  connectionParameters: options.connectionParameters,
  appMetadata: options.appMetadata,
  languages: options.languages,
  deviceFields: options.deviceFields,
  onDiagnostic: report,
);

void _startWorker((SendPort, PebbleOptions, SyncFormat) input) {
  final (host, options, format) = input;
  final port = ReceivePort();
  final server = _WorkerServer(host.send);
  final runtime = _PebbleRuntime(
    _workerOptions(
      options,
      report: (event) => host.send((_Verb.diagnostic, 0, event)),
    ),
    syncFormat: format,
    sessionStore: _HostSessionStore(server.hostCall),
    databaseDirectory: () async =>
        Directory(await server.hostCall('directory', null) as String),
    deviceId: () async => await server.hostCall('deviceId', null) as String,
    inlineDatabase: true,
    acquirePath: (path) async {
      await server.hostCall('acquire', path);
    },
    releasePath: (path) async {
      await server.hostCall('release', path);
    },
  );
  port.listen((message) => server.receive(message as _Message));
  host.send((_Verb.ready, 0, port.sendPort));
  server.attach(runtime);
}

class _HostSessionStore implements SessionStore {
  const _HostSessionStore(this.call);
  final _HostCall call;

  @override
  Future<String?> read(String key) async => await call('read', key) as String?;

  @override
  Future<void> write(String key, String? value) async {
    await call('write', (key, value));
  }
}

class _WorkerServer {
  _WorkerServer(this.send);

  static const _sessionChanged = PebbleException(
    'SESSION_CHANGED',
    'The active Pebble session changed',
  );

  final _Send send;
  final _pendingHost = <int, Completer<Object?>>{};
  final _subscriptions = <int, StreamSubscription<Object?>>{};
  final _scopeBySubscription = <int, (String?, int?)>{};
  late final _PebbleRuntime _runtime;
  late final StreamSubscription<PebbleUser?> _auth;
  bool _closing = false;
  int _sequence = 0;

  void attach(_PebbleRuntime runtime) {
    _runtime = runtime;
    _auth = runtime.auth.events.listen((user) {
      final generation = runtime.auth.generation;
      send((_Verb.auth, 0, (user, generation)));
      final stale = _scopeBySubscription.entries
          .where((entry) => !_matches(entry.value))
          .map((entry) => entry.key)
          .toList();
      for (final id in stale) {
        _cancel(id);
        send((_Verb.done, id, null));
      }
    });
  }

  Future<Object?> hostCall(String operation, Object? argument) async {
    final id = ++_sequence;
    final result = Completer<Object?>();
    _pendingHost[id] = result;
    send((_Verb.host, id, (operation, argument)));
    return result.future;
  }

  void receive(_Message message) {
    final (verb, id, value) = message;
    switch (verb) {
      case _Verb.call:
        unawaited(_invoke(id, value as (_Command, int?)));
      case _Verb.listen:
        _listen(id, value as (_Command, int?));
      case _Verb.cancel:
        _cancel(id);
      case _Verb.pause:
        _subscriptions[id]?.pause();
      case _Verb.resume:
        _subscriptions[id]?.resume();
      case _Verb.hostResult:
        _pendingHost.remove(id)?.complete(value);
      case _Verb.hostError:
        final (Object error, String stack) = value as (Object, String);
        _pendingHost
            .remove(id)
            ?.completeError(error, StackTrace.fromString(stack));
      case _Verb.close:
        unawaited(_close(id, value == true));
      default:
        throw StateError('Invalid message to the Pebble worker');
    }
  }

  void _checkScope(int? scope) {
    if (_isStale(scope)) throw _sessionChanged;
  }

  bool _isStale(int? scope) =>
      scope != null && scope != _runtime.auth.generation;

  bool _matches((String?, int?) scope) {
    final (principal, generation) = scope;
    return principal == _runtime.auth.currentUser?.principal &&
        (generation == null || generation == _runtime.auth.generation);
  }

  void _cancel(int id) {
    _scopeBySubscription.remove(id);
    unawaited(_subscriptions.remove(id)?.cancel());
  }

  Future<void> _invoke(int id, (_Command, int?) input) async {
    final (command, scope) = input;
    try {
      if (_closing) throw StateError('Pebble is closed');
      _checkScope(scope);
      final result = await command.run(_runtime);
      _checkScope(scope);
      send((_Verb.result, id, result));
    } catch (error, stack) {
      _error(id, _isStale(scope) ? _sessionChanged : error, stack);
    }
  }

  void _listen(int id, (_Command, int?) input) {
    final (command, scope) = input;
    try {
      if (_closing) throw StateError('Pebble is closed');
      _checkScope(scope);
      final subscriptionScope = scope == null
          ? null
          : (
              _runtime.auth.currentUser?.principal,
              command is _AuthOperation ? scope : null,
            );
      final stream = command.run(_runtime) as Stream<Object?>;
      _subscriptions[id] = stream.listen(
        (value) {
          if (subscriptionScope == null || _matches(subscriptionScope)) {
            send((_Verb.data, id, value));
          }
        },
        onError: (Object error, StackTrace stack) {
          if (subscriptionScope == null || _matches(subscriptionScope)) {
            _error(id, error, stack);
          }
        },
        onDone: () {
          _subscriptions.remove(id);
          _scopeBySubscription.remove(id);
          send((_Verb.done, id, null));
        },
      );
      if (subscriptionScope != null) {
        _scopeBySubscription[id] = subscriptionScope;
      }
    } catch (error, stack) {
      _error(id, error, stack);
      send((_Verb.done, id, null));
    }
  }

  void _error(int id, Object error, StackTrace stack) =>
      send((_Verb.error, id, (_sendableError(error), '$stack')));

  Future<void> _close(int id, bool discardOAuth) async {
    _closing = true;
    try {
      await _auth.cancel();
      final subscriptions = _subscriptions.values.toList();
      _subscriptions.clear();
      _scopeBySubscription.clear();
      await Future.wait(subscriptions.map((item) => item.cancel()));
      await _runtime.close(discardPendingOAuth: discardOAuth);
      send((_Verb.result, id, null));
    } catch (error, stack) {
      _error(id, error, stack);
    }
  }
}

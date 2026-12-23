import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';

import 'auth.dart';
import 'core.dart';
import 'database.dart';
import 'stream_frames.dart';
import 'transport.dart';

enum SyncFormat { ndjson, bson }

class StreamSelection {
  const StreamSelection({
    required this.name,
    this.parameters,
    this.priority,
    this.ttl = const Duration(hours: 24),
  });

  final String name;
  final Json? parameters;
  final int? priority;
  final Duration ttl;

  Json toJson() => {
    'stream': name,
    'parameters': jsonEncode(_ordered(parameters)),
    'override_priority': priority,
    'ttl': ttl.inSeconds,
  };
}

Object? _ordered(Object? value) => switch (value) {
  Map<String, Object?> map => {
    for (final key in map.keys.toList()..sort()) key: _ordered(map[key]),
  },
  List list => list.map(_ordered).toList(),
  _ => value,
};

enum SubscriptionState { connecting, ready, failed, unsubscribed }

class SyncSubscription {
  SyncSubscription(this._sync, this.id, this.selection);

  final SyncCoordinator _sync;
  final int id;
  final StreamSelection selection;
  final _state = StateStream(SubscriptionState.connecting);
  String? error;

  SubscriptionState get state => _state.value;
  Stream<SubscriptionState> get events => _state.stream;
  Future<List<DatabaseRow>> rows(String name) =>
      _sync.db.command('subscriptionRows', (id, name));
  Future<void> unsubscribe() => _sync.release(this);
  Future<void> unsubscribeAll() => _sync.release(this, all: true);

  void _ready(String? issue) {
    error = issue;
    _state.set(
      issue == null ? SubscriptionState.ready : SubscriptionState.failed,
    );
  }

  Future<void> _close() async {
    _state.set(SubscriptionState.unsubscribed);
    await _state.close();
  }
}

class DatabaseSyncStatus {
  const DatabaseSyncStatus(
    this.data, {
    required this.connected,
    required this.connecting,
    required this.uploading,
    this.downloadError,
    this.uploadError,
  });
  final Json data;
  final bool connected;
  final bool connecting;
  final bool uploading;
  final String? downloadError;
  final String? uploadError;
  bool get enabled => data['enabled'] == true;
  int get queuedTransactions => data['queued'] as int? ?? 0;
  int get failedTransactions => data['failed'] as int? ?? 0;
  List<Json> get downloadProgress =>
      (data['progress'] as List? ?? const []).cast<Json>();
  List<Json> get streams =>
      (data['subscriptions'] as List? ?? const []).cast<Json>();
}

class DatabaseSyncSummary {
  const DatabaseSyncSummary(this.upserts, this.deletes);
  final int upserts;
  final int deletes;
}

class DatabaseCheckpointRequest {
  DatabaseCheckpointRequest(this._sync, this.id);
  final SyncCoordinator _sync;
  final int id;

  Future<void> waitForSync({
    Duration timeout = const Duration(seconds: 60),
  }) async {
    final status = await _sync.statuses
        .where(
          (state) =>
              !state.enabled || (state.data['applied'] as int? ?? 0) >= id,
        )
        .timeout(timeout)
        .first;
    if (!status.enabled)
      throw const PebbleException('SYNC_PAUSED', 'Pebble sync is paused');
  }
}

class SyncCoordinator {
  SyncCoordinator(
    this.db,
    this._auth,
    this._options,
    this.principal,
    this.format,
    this.streamDecoders,
  ) {
    _commits = db.commits.listen((_) => _wake());
  }

  final AccountDatabase db;
  final AuthEngine _auth;
  final PebbleOptions _options;
  final String principal;

  int _scope() {
    if (_auth.currentUser?.principal != principal) {
      throw const PebbleException(
        'SESSION_CHANGED',
        'Sync belongs to a different account',
      );
    }
    return _auth.generation;
  }

  final SyncFormat format;
  final Map<String, Stream<List<int>> Function(Stream<List<int>>)>
  streamDecoders;
  final _status = StateStream(
    const DatabaseSyncStatus(
      {},
      connected: false,
      connecting: false,
      uploading: false,
    ),
  );
  final _handles = <SyncSubscription>{};
  final _waits = <Cancellation>{};
  final _fences = <Cancellation, (int, int)>{};
  late final StreamSubscription<void> _commits;
  Cancellation? _running;
  Cancellation? _connection;
  Future<void>? _jobs;
  Completer<void>? _work;
  Future<void> _requests = Future.value();
  bool _connected = false;
  bool _connecting = false;
  bool _uploading = false;
  String? _downError;
  String? _upError;
  bool _refreshingStatus = false;
  bool _statusDirty = false;
  bool _closed = false;

  Stream<DatabaseSyncStatus> get statuses => _status.stream;
  DatabaseSyncStatus get currentStatus => _status.value;

  Future<void> refreshStatus() async {
    if (_closed) return;
    if (_refreshingStatus) {
      _statusDirty = true;
      return;
    }
    _refreshingStatus = true;
    try {
      do {
        _statusDirty = false;
        final data = await db.command<Json>('status');
        _status.set(
          DatabaseSyncStatus(
            Map.unmodifiable(data),
            connected: _connected,
            connecting: _connecting,
            uploading: _uploading,
            downloadError: _downError,
            uploadError: _upError,
          ),
        );
      } while (_statusDirty && !_closed);
    } finally {
      _refreshingStatus = false;
    }
  }

  void _wake() {
    final work = _work;
    if (work != null && !work.isCompleted) work.complete();
    unawaited(refreshStatus().catchError((Object _) {}));
  }

  void start() {
    if (_running != null || _closed) return;
    final stop = Cancellation();
    _running = stop;
    _jobs = Future.wait<void>([_downloads(stop), _uploads(stop)]);
    _wake();
  }

  Future<void> stop() async {
    _running?.cancel();
    _connection?.cancel();
    for (final wait in _waits) {
      wait.cancel();
    }
    await _jobs;
    _jobs = null;
    _running = null;
    _connected = false;
    _connecting = false;
    _uploading = false;
    await refreshStatus();
  }

  Future<void> close() async {
    await stop();
    _closed = true;
    await _commits.cancel();
    await closeSubscriptions();
    await _status.close();
  }

  Future<void> closeSubscriptions() async {
    final handles = _handles.toList();
    _handles.clear();
    for (final handle in handles) {
      await handle._close();
    }
  }

  Future<SyncSubscription> subscribe(StreamSelection selection) async {
    final id = await db.command<int>('subscribe', selection.toJson());
    final handle = SyncSubscription(this, id, selection);
    _handles.add(handle);
    _connection?.cancel();
    return handle;
  }

  Future<void> release(SyncSubscription handle, {bool all = false}) async {
    if (all) {
      await db.command<void>('unsubscribe', handle.id);
      final matching = _handles.where((item) => item.id == handle.id).toList();
      for (final item in matching) {
        _handles.remove(item);
        await item._close();
      }
    } else if (_handles.remove(handle)) {
      await handle._close();
    }
    _connection?.cancel();
  }

  Future<void> wake() async {
    await _requireEnabled();
    _wake();
  }

  Future<void> _requireEnabled() async {
    if (!await db.command<bool>('syncEnabled')) {
      throw const PebbleException('SYNC_PAUSED', 'Pebble sync is paused');
    }
  }

  Future<DatabaseCheckpointRequest> requestCheckpoint() async {
    await _requireEnabled();
    final stop = _running;
    if (stop == null) {
      throw const PebbleException(
        'SYNC_STOPPED',
        'Start Pebble realtime before requesting a checkpoint',
      );
    }
    final number = await _requestCheckpoint(stop: stop);
    _connection?.cancel();
    return DatabaseCheckpointRequest(this, number);
  }

  Future<DatabaseSyncSummary> synchronize({
    Duration timeout = const Duration(seconds: 60),
  }) async {
    await _requireEnabled();
    final running = _running;
    if (running == null || running.cancelled) {
      throw const PebbleException(
        'SYNC_STOPPED',
        'Start Pebble realtime before synchronizing',
      );
    }
    final wait = Cancellation();
    _waits.add(wait);
    final timer = Timer(timeout, wait.cancel);
    try {
      final before = await db.command<Json>('status');
      final first = before['first_pending'] as int?;
      final last = (before['last_pending'] as int?) ?? 0;
      if (last != 0) {
        _wake();
        await _waitUntil(wait, (state) {
          final queued = state['first_queued'] as int?;
          return queued == null || queued > last;
        });
      }
      final checkpoint = await Future.any<int>([
        _requestCheckpoint(stop: wait),
        wait.signal.then<int>((_) {
          throw const PebbleException('CANCELLED', 'Operation cancelled');
        }),
      ]);
      _fences[wait] = (checkpoint, last);
      _connection?.cancel();
      await _waitUntil(
        wait,
        (state) => (state['applied'] as int? ?? 0) >= checkpoint,
      );
      if (first != null) {
        final failure = await db.command<Json?>('firstFailure', (first, last));
        if (failure != null) {
          final error = object(failure['error']);
          throw PebbleException(
            'SYNC_WRITE_REJECTED',
            error['message'] as String? ?? 'Pebble rejected a local write',
            details: failure,
          );
        }
      }
      final after = await db.command<Json>('status');
      return DatabaseSyncSummary(
        (after['upserts'] as int) - (before['upserts'] as int),
        (after['deletes'] as int) - (before['deletes'] as int),
      );
    } on PebbleException catch (error) {
      if (!wait.cancelled || error.code != 'CANCELLED') rethrow;
      await _requireEnabled();
      if (running.cancelled) {
        throw const PebbleException('SYNC_STOPPED', 'Pebble sync stopped');
      }
      throw TimeoutException('Waiting for Pebble synchronization', timeout);
    } finally {
      timer.cancel();
      _waits.remove(wait);
      _fences.remove(wait);
      wait.cancel();
    }
  }

  Future<void> _waitUntil(Cancellation wait, bool Function(Json) ready) async {
    var changed = Completer<void>();
    final subscription = statuses.listen((_) {
      if (!changed.isCompleted) changed.complete();
    });
    try {
      while (true) {
        wait.check();
        changed = Completer<void>();
        final current = await db.command<Json>('status');
        wait.check();
        if (current['enabled'] == true && ready(current)) return;
        await Future.any([changed.future, wait.signal]);
      }
    } finally {
      await subscription.cancel();
    }
  }

  Future<int> _requestCheckpoint({
    int? write,
    bool seed = false,
    Cancellation? stop,
  }) {
    final scope = _scope();
    final next = _requests.then((_) async {
      stop?.check();
      final status = await db.command<Json>('status');
      final id = seed
          ? max(1, max(status['requested'] as int, status['target'] as int))
          : await db.command<int>('allocate');
      final response = await _auth.send(
        'POST',
        'sync/checkpoint-request',
        body: {
          'client_id': await db.command<String>('identity'),
          'request_number': '$id',
        },
        stop: stop,
        generation: scope,
      );
      final output = object(decodeObject(response)['data']);
      final accepted = int.parse(output['request_number'] as String);
      stop?.check();
      await db.command<void>('acceptCheckpoint', (
        accepted,
        write ?? 0,
        write != null,
      ));
      return accepted;
    });
    _requests = next.then<void>((_) {}, onError: (Object _, StackTrace _) {});
    return next;
  }

  Future<void> _uploads(Cancellation stop) async {
    var attempts = 0;
    while (!stop.cancelled) {
      final work = Completer<void>();
      _work = work;
      try {
        final queued = await db.command<Json?>('upload');
        if (queued != null) {
          _uploading = true;
          await refreshStatus();
          final scope = _scope();
          Json? rejection;
          try {
            final response = await _auth.open(
              'POST',
              'sync/upload',
              bytes: utf8.encode(queued['body'] as String),
              stop: stop,
              generation: scope,
            );
            await response.stream
                .timeout(const Duration(seconds: 30))
                .drain<void>();
          } on PebbleException catch (error) {
            if (error.status != 413 &&
                (error.status != 422 || error.details?['code'] is! String))
              rethrow;
            rejection =
                error.details ??
                {'code': 'TRANSACTION_TOO_LARGE', 'message': error.message};
          }
          stop.check();
          await db.command<void>('received', (queued['id'] as int, rejection));
          attempts = 0;
          _upError = null;
          continue;
        }
        _uploading = false;
        _upError = null;
        final target = await db.command<int?>('target');
        if (target != null) {
          await _requestCheckpoint(write: target, stop: stop);
          _connection?.cancel();
        } else {
          await refreshStatus();
          await Future.any([stop.signal, work.future]);
        }
        attempts = 0;
      } catch (error) {
        if (stop.cancelled) break;
        _uploading = false;
        _upError = _message(error);
        await refreshStatus();
        await delayUntilCancelled(_retry(error, attempts++), stop);
      } finally {
        if (identical(_work, work)) _work = null;
      }
    }
  }

  Future<void> _downloads(Cancellation stop) async {
    var attempts = 0;
    while (!stop.cancelled) {
      final connection = Cancellation();
      _connection = connection;
      _connecting = true;
      try {
        await refreshStatus();
        // A seed failure does not prevent the independent upload queue from draining.
        unawaited(
          _requestCheckpoint(
            seed: true,
            stop: connection,
          ).then<void>((_) {}, onError: (Object _, StackTrace _) {}),
        );
        await _receive(connection, () {
          attempts = 0;
          _downError = null;
          _connected = true;
          _connecting = false;
          _wake();
        });
      } catch (error) {
        if (!stop.cancelled && !connection.cancelled) {
          _downError = _message(error);
          _connected = false;
          _connecting = false;
          await refreshStatus();
          await delayUntilCancelled(_retry(error, attempts++), stop);
        }
      } finally {
        connection.cancel();
        _connection = null;
        _connected = false;
        _connecting = false;
      }
    }
  }

  Future<void> _receive(
    Cancellation connection,
    void Function() connected,
  ) async {
    final scope = _scope();
    final subscriptionIds = _handles
        .map((handle) => handle.id)
        .toSet()
        .toList();
    final selections = await db.command<List<Json>>(
      'subscriptions',
      subscriptionIds,
    );
    final offsets = await db.command<List<Json>>('bucketCursors');
    final response = await _auth.open(
      'POST',
      'sync/stream',
      accept: format == SyncFormat.bson ? bsonContentType : ndjsonContentType,
      acceptEncoding: [
        'gzip',
        ...streamDecoders.keys.where((name) => name != 'gzip'),
      ].join(', '),
      stop: connection,
      generation: scope,
      bytes: jsonBytes({
        'client_id': await db.command<String>('identity'),
        'parameters': _options.connectionParameters,
        'app_metadata': _options.appMetadata,
        'partitions': offsets,
        'streams': {
          'include_defaults': _options.includeDefaultStreams,
          'subscriptions': selections.map(_selectionWire).toList(),
        },
      }),
    );
    final media = response.headers['content-type']?.split(';').first.trim();
    final encoding = response.headers['content-encoding']?.trim().toLowerCase();
    var body = response.stream.timeout(const Duration(seconds: 45));
    if (encoding == 'gzip') {
      body = gzip.decoder.bind(body);
    } else if (encoding != null && encoding != 'identity') {
      final decoder = streamDecoders[encoding];
      if (decoder == null)
        throw FormatException('Unsupported sync stream encoding $encoding');
      body = decoder(body);
    }
    final frames = switch (media) {
      bsonContentType => bsonFrames(body),
      ndjsonContentType => ndjsonFrames(body),
      _ => throw FormatException('Unexpected sync stream Content-Type $media'),
    };
    connected();
    Json? target;
    final partitions = <String, Json>{};
    var haveSnapshot = false;

    await for (final frame in frames) {
      connection.check();
      if (scope != _auth.generation) return;
      final payload = object(frame['body']);
      switch (frame['type']) {
        case 'snapshot':
          haveSnapshot = true;
          partitions
            ..clear()
            ..addEntries(
              (payload['partitions'] as List? ?? const []).map((row) {
                final bucket = object(row);
                return MapEntry(bucket['partition'] as String, bucket);
              }),
            );
          await db.command<void>(
            'drop',
            offsets
                .map((row) => row['partition'] as String)
                .where((name) => !partitions.containsKey(name))
                .toList(),
          );
          target = payload;
        case 'delta':
          if (!haveSnapshot)
            throw const FormatException('Sync delta precedes the snapshot');
          final removed = (payload['drop_partitions'] as List? ?? const [])
              .cast<String>();
          for (final name in removed) {
            partitions.remove(name);
          }
          for (final raw in payload['set_partitions'] as List? ?? const []) {
            final bucket = object(raw);
            partitions[bucket['partition'] as String] = bucket;
          }
          await db.command<void>('drop', removed);
          target = {
            if (target?['streams'] != null) 'streams': target!['streams'],
            ...payload,
          };
        case 'changes':
          if (!partitions.containsKey(payload['partition'])) {
            throw const FormatException(
              'Sync page refers to an unknown bucket',
            );
          }
          await db.command<void>('accept', payload);
          // Let queued client operations run between downloaded pages.
          await Future<void>.delayed(Duration.zero);
        case 'publish_priority' || 'publish':
          if (target == null || target['revision'] != payload['revision']) {
            throw const FormatException(
              'Sync publication does not match the target revision',
            );
          }
          final accepted = int.tryParse(
            (payload['accepted_write'] ?? target['accepted_write'])
                    as String? ??
                '',
          );
          final cutoffs = _fences.values
              .where((fence) => accepted != null && fence.$1 <= accepted)
              .map((fence) => fence.$2);
          final result = await db.command<Json>('publish', {
            ...target,
            ...payload,
            'local_write_cutoff': cutoffs.isEmpty ? null : cutoffs.reduce(max),
            'partitions': partitions.values.toList(),
          });
          if (result['published'] == true) {
            await _publishSubscriptions(
              selections,
              partitions.values,
              target['streams'] as List? ?? [],
            );
          }
        case 'session':
          final seconds = payload['seconds'] as int;
          if (seconds <= 30) {
            await _auth.refresh();
            return;
          }
          final updated = await db.command<List<Json>>(
            'subscriptions',
            _handles.map((handle) => handle.id).toSet().toList(),
          );
          if (jsonEncode(updated.map(_selectionWire).toList()) !=
              jsonEncode(selections.map(_selectionWire).toList()))
            return;
        default:
          throw const FormatException('Unknown sync frame');
      }
    }
    if (!connection.cancelled) {
      throw const PebbleException(
        'STREAM_ENDED',
        'The sync server closed its stream',
      );
    }
  }

  Json _selectionWire(Json row) => {
    'stream': row['stream'],
    'parameters': row['parameters'],
    'override_priority': row['override_priority'],
  };

  Future<void> _publishSubscriptions(
    List<Json> selections,
    Iterable<Json> partitions,
    List streams,
  ) async {
    final bindings = <int, List<String>>{};
    for (final bucket in partitions) {
      for (final ref
          in (bucket['subscriptions'] as List? ?? const []).cast<Json>()) {
        final index = ref['sub'] as int?;
        if (index == null || index < 0 || index >= selections.length) continue;
        (bindings[selections[index]['id'] as int] ??= []).add(
          bucket['partition'] as String,
        );
      }
    }
    await db.command<void>('bindSubscriptions', bindings);
    final known = <String>{};
    final errors = <int, String>{};
    for (final raw in streams) {
      final stream = object(raw);
      known.add(stream['name'] as String);
      for (final issue in (stream['errors'] as List? ?? []).cast<Json>()) {
        if (issue['subscription_index'] case final int index
            when index >= 0 && index < selections.length) {
          errors[selections[index]['id'] as int] = issue['message'] as String;
        }
      }
    }
    for (final handle in _handles) {
      final reason = errors[handle.id];
      handle._ready(
        reason ??
            (known.contains(handle.selection.name)
                ? null
                : 'Unknown sync stream'),
      );
    }
  }
}

Duration _retry(Object error, int attempt) =>
    error is PebbleException && error.retryAfter != null
    ? error.retryAfter!
    : Duration(
        milliseconds:
            min(30000, 500 * (1 << min(attempt, 6))) + Random().nextInt(250),
      );

String _message(Object error) => switch (error) {
  PebbleException e => e.code,
  FormatException _ => 'INVALID_SYNC_PROTOCOL',
  SocketException _ => 'NETWORK_UNAVAILABLE',
  TimeoutException _ => 'NETWORK_TIMEOUT',
  _ => error.runtimeType.toString(),
};

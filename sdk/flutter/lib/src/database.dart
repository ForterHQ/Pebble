import 'dart:async';
import 'dart:convert';
import 'dart:isolate';
import 'dart:typed_data';

import 'package:sqlite3/sqlite3.dart';

import 'core.dart';

part 'database_store.dart';
part 'database_sync.dart';

typedef DatabaseRow = Map<String, Object?>;

class DatabaseSql {
  const DatabaseSql(this.sql, {this.args = const [], this.readsFrom});
  final String sql;
  final List<Object?> args;

  /// Specify physical or logical table names if SQLite cannot infer the region.
  final Set<String>? readsFrom;
}

enum MutationAction {
  create('PUT'),
  update('PATCH'),
  delete('DELETE');

  const MutationAction(this.wire);
  final String wire;
}

class DatabaseMutation {
  const DatabaseMutation.create(this.table, {this.id, this.values = const {}})
    : action = MutationAction.create;
  const DatabaseMutation.update(this.table, String rowId, this.values)
    : id = rowId,
      action = MutationAction.update;
  const DatabaseMutation.delete(this.table, String rowId)
    : id = rowId,
      values = const {},
      action = MutationAction.delete;

  final String table;
  final String? id;
  final Json values;
  final MutationAction action;
}

String sqliteJson(Object? value) => jsonEncode(value);

/// One RPC queue and one SQLite connection own each account's read/write state.
class AccountDatabase {
  AccountDatabase._(
    this._commands,
    this._responses,
    this._results,
    this._worker,
  ) {
    _responses?.listen(_receive);
    _results?.listen((_) => _finish());
  }

  factory AccountDatabase.inProcess(String path, String principal) {
    final database = AccountDatabase._(null, null, null, null);
    database._local = _Store(path, principal, database._receive);
    return database;
  }

  static Future<AccountDatabase> open(String path, String principal) async {
    final ready = ReceivePort();
    final responses = ReceivePort();
    final results = ReceivePort();
    final worker = await Isolate.spawn(_databaseWorker, (
      path,
      principal,
      ready.sendPort,
      responses.sendPort,
    ), onExit: results.sendPort);
    try {
      final result = await ready.first.timeout(const Duration(seconds: 15));
      if (result is! SendPort)
        throw StateError('Cannot open Pebble SQLite: $result');
      return AccountDatabase._(result, responses, results, worker);
    } catch (_) {
      worker.kill();
      responses.close();
      results.close();
      rethrow;
    } finally {
      ready.close();
    }
  }

  final SendPort? _commands;
  final ReceivePort? _responses;
  final ReceivePort? _results;
  final Isolate? _worker;
  _Store? _local;
  final _pending = <int, Completer<Object?>>{};
  final _watches = <int, StreamController<List<List<DatabaseRow>>>>{};
  final _commits = StreamController<void>.broadcast();
  int _sequence = 0;
  bool _closed = false;

  Stream<void> get commits => _commits.stream;

  void _finish() {
    _closed = true;
    _responses?.close();
    _results?.close();
    for (final completer in _pending.values) {
      completer.completeError(StateError('SQLite worker exited'));
    }
    _pending.clear();
    for (final stream in _watches.values) {
      unawaited(stream.close());
    }
    _watches.clear();
    unawaited(_commits.close());
  }

  void _send((String, int, Object?) message) {
    if (_local case final local?) {
      _executeDatabaseCommand(local, message, _receive);
    } else {
      _commands!.send(message);
    }
  }

  void _receive(dynamic message) {
    final (String kind, int id, Object? value) =
        message as (String, int, Object?);
    switch (kind) {
      case 'result':
        _pending.remove(id)?.complete(value);
      case 'error':
        _pending.remove(id)?.completeError(value as PebbleException);
      case 'rows':
        _watches[id]?.add(
          (value as List<List<DatabaseRow>>)
              .map(_immutableRows)
              .toList(growable: false),
        );
      case 'watchError':
        _watches[id]?.addError(PebbleException('SQLITE', value as String));
      case 'watchFailed':
        final stream = _watches.remove(id);
        stream?.addError(PebbleException('SQLITE', value as String));
        unawaited(stream?.close());
      case 'commit':
        _commits.add(null);
    }
  }

  List<DatabaseRow> _immutableRows(List<DatabaseRow> rows) =>
      List.unmodifiable(rows.map(Map<String, Object?>.unmodifiable));

  Future<T> command<T>(String name, [Object? value]) async {
    if (_closed) throw StateError('Pebble SQLite is closed');
    final id = ++_sequence;
    final result = Completer<Object?>();
    _pending[id] = result;
    _send((name, id, value));
    return await result.future as T;
  }

  Future<List<DatabaseRow>> query(DatabaseSql query) async =>
      _immutableRows(await command<List<DatabaseRow>>('query', query));

  Future<List<List<DatabaseRow>>> read(List<DatabaseSql> queries) async =>
      (await command<List<List<DatabaseRow>>>(
        'read',
        queries,
      )).map(_immutableRows).toList(growable: false);

  Stream<List<DatabaseRow>> watch(DatabaseSql query) =>
      observe([query]).map((rows) => rows.single);

  Stream<List<List<DatabaseRow>>> observe(List<DatabaseSql> queries) {
    final id = ++_sequence;
    late StreamController<List<List<DatabaseRow>>> controller;
    controller = StreamController(
      onListen: () {
        if (_closed) {
          controller.addError(StateError('Pebble SQLite is closed'));
          unawaited(controller.close());
        } else {
          _watches[id] = controller;
          _send(('watch', id, queries));
        }
      },
      onCancel: () {
        _watches.remove(id);
        if (!_closed) _send(('unwatch', id, null));
      },
    );
    return controller.stream;
  }

  Future<void> close() async {
    if (_closed) return;
    final ending = command<void>('close');
    _closed = true;
    try {
      await ending.timeout(const Duration(seconds: 5));
    } finally {
      _worker?.kill();
      _local = null;
      _finish();
    }
  }
}

void _databaseWorker((String, String, SendPort, SendPort) input) {
  final (path, principal, ready, responses) = input;
  final commands = ReceivePort();
  late final _Store store;
  try {
    store = _Store(path, principal, responses.send);
    ready.send(commands.sendPort);
  } catch (error) {
    ready.send(error.toString());
    commands.close();
    return;
  }
  commands.listen((message) {
    final command = message as (String, int, Object?);
    _executeDatabaseCommand(store, command, responses.send);
    if (command.$1 == 'close') commands.close();
  });
}

void _executeDatabaseCommand(
  _Store store,
  (String, int, Object?) command,
  void Function(Object?) respond,
) {
  final (name, id, argument) = command;
  try {
    if (name == 'watch') {
      store.watch(id, argument as List<DatabaseSql>);
    } else if (name == 'unwatch') {
      store.watches.remove(id);
    } else {
      respond(('result', id, store.run(name, argument)));
    }
  } catch (error) {
    if (name == 'watch') {
      respond(('watchFailed', id, error.toString()));
    } else {
      respond((
        'error',
        id,
        error is PebbleException
            ? error
            : PebbleException('SQLITE', error.toString()),
      ));
    }
  }
}

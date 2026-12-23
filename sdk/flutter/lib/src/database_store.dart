part of 'database.dart';

const _prefix = 'pebble_';
String _ident(String name) => '"${name.replaceAll('"', '""')}"';
String _literal(String value) => "'${value.replaceAll("'", "''")}'";

void _validateName(String name) {
  if (name.isEmpty ||
      name.contains('\u0000') ||
      name.toLowerCase().startsWith(_prefix) ||
      name.toLowerCase().startsWith('sqlite_')) {
    throw ArgumentError.value(name, 'name', 'Invalid SQLite identifier');
  }
}

class _Table {
  _Table(this.definition)
    : name = definition['name'] as String,
      columns = (definition['columns'] as List? ?? const [])
          .map(object)
          .toList();

  final Json definition;
  final String name;
  final List<Json> columns;
  Iterable<String> get enumArrays => columns
      .where(
        (column) => const {
          'enum_int_array',
          'enum_text_array',
        }.contains(column['logical_type']),
      )
      .map((column) => column['name'] as String);

  Json? rawPut;
  Json? rawDelete;
  String get sqlName => definition['view_name'] as String? ?? name;
  bool get local => definition['local_only'] == true;
  bool get raw => definition['raw'] == true;
  bool get direct => definition['direct'] == true;
  bool get metadata => definition['include_metadata'] == true;
  String get physical => raw
      ? definition['table_name'] as String? ?? name
      : direct
      ? name
      : '${_prefix}data_$name';

  List<String> get fields => raw
      ? (definition['synced_columns'] as List? ?? []).cast<String>()
      : columns.map((column) => column['name'] as String).toList();

  List<String> get visibleFields => [
    'id',
    ...fields,
    if (metadata && !direct && !raw) ...['_metadata', '_deleted'],
  ];
}

class _Watch {
  _Watch(this.queries, this.dependencies);
  final List<DatabaseSql> queries;
  Set<String>? dependencies;
}

class _Store {
  _Store(String path, String principal, this.responses)
    : db = sqlite3.open(path) {
    try {
      _registerFunctions();
      db.execute(
        'PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON;',
      );
      final version =
          db.select('PRAGMA user_version').single.values.first as int;
      if (version > 1)
        throw StateError('SQLite cache requires a newer Pebble SDK');
      db.execute('''
        CREATE TABLE IF NOT EXISTS pebble_identity (key INTEGER PRIMARY KEY CHECK(key=1),
          owner TEXT NOT NULL, client TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 0);
        CREATE TABLE IF NOT EXISTS pebble_versions (name TEXT PRIMARY KEY, revision INTEGER NOT NULL);
        CREATE TABLE IF NOT EXISTS pebble_user_profiles (
          id TEXT PRIMARY KEY, profile TEXT NOT NULL, checked INTEGER NOT NULL,
          avatar_version TEXT, avatar BLOB);
        CREATE TABLE IF NOT EXISTS pebble_schema (name TEXT PRIMARY KEY, definition TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS pebble_capture (tx INTEGER PRIMARY KEY);
        CREATE TABLE IF NOT EXISTS pebble_transactions (id INTEGER PRIMARY KEY AUTOINCREMENT,
          body TEXT, state TEXT NOT NULL DEFAULT 'queued');
        CREATE TABLE IF NOT EXISTS pebble_entries (id INTEGER PRIMARY KEY AUTOINCREMENT,
          tx INTEGER NOT NULL REFERENCES pebble_transactions ON DELETE CASCADE, item TEXT NOT NULL);
        CREATE INDEX IF NOT EXISTS pebble_entries_projection ON pebble_entries(
          json_extract(item,'\$.collection'), json_extract(item,'\$.row_id'), id);
        CREATE TABLE IF NOT EXISTS pebble_failures (tx INTEGER PRIMARY KEY, body TEXT NOT NULL, error TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS pebble_meta (key INTEGER PRIMARY KEY CHECK(key=1),
          requested INTEGER NOT NULL DEFAULT 0, target INTEGER NOT NULL DEFAULT 0,
          seen INTEGER NOT NULL DEFAULT 0, applied INTEGER NOT NULL DEFAULT 0,
          revision INTEGER NOT NULL DEFAULT 0, writes INTEGER NOT NULL DEFAULT 0,
          needs_write INTEGER NOT NULL DEFAULT 0);
        INSERT OR IGNORE INTO pebble_meta(key) VALUES(1);
        CREATE TABLE IF NOT EXISTS pebble_buckets (name TEXT PRIMARY KEY,
          cursor INTEGER NOT NULL DEFAULT 0, checksum INTEGER NOT NULL DEFAULT 0,
          downloaded INTEGER NOT NULL DEFAULT 0, total INTEGER NOT NULL DEFAULT 0);
        CREATE TABLE IF NOT EXISTS pebble_download (bucket TEXT NOT NULL REFERENCES pebble_buckets ON DELETE CASCADE,
          collection TEXT NOT NULL, row_id TEXT NOT NULL, source TEXT NOT NULL,
          op INTEGER NOT NULL, values_json TEXT NOT NULL, PRIMARY KEY(bucket,collection,row_id,source));
        CREATE TABLE IF NOT EXISTS pebble_visible (bucket TEXT NOT NULL, collection TEXT NOT NULL,
          row_id TEXT NOT NULL, source TEXT NOT NULL, op INTEGER NOT NULL, values_json TEXT NOT NULL,
          PRIMARY KEY(bucket,collection,row_id,source));
        CREATE INDEX IF NOT EXISTS pebble_visible_row ON pebble_visible(collection,row_id,op DESC,bucket,source);
        CREATE TABLE IF NOT EXISTS pebble_subscriptions (
          id INTEGER PRIMARY KEY AUTOINCREMENT, stream TEXT NOT NULL, params TEXT NOT NULL,
          priority INTEGER, ttl INTEGER NOT NULL, expires INTEGER NOT NULL, UNIQUE(stream,params));
        CREATE TABLE IF NOT EXISTS pebble_subscription_buckets (
          subscription INTEGER NOT NULL REFERENCES pebble_subscriptions ON DELETE CASCADE,
          bucket TEXT NOT NULL, PRIMARY KEY(subscription,bucket));
        CREATE TABLE IF NOT EXISTS pebble_progress (
          name TEXT PRIMARY KEY, priority INTEGER NOT NULL, published INTEGER, total INTEGER NOT NULL DEFAULT 0);
        CREATE TABLE IF NOT EXISTS pebble_reprojection (
          collection TEXT NOT NULL, row_id TEXT NOT NULL, PRIMARY KEY(collection,row_id));
        PRAGMA user_version=1;
      ''');
      db.execute(
        'INSERT OR IGNORE INTO pebble_identity(key,owner,client) VALUES (1,?,?)',
        [principal, randomToken()],
      );
      final identity = db
          .select('SELECT owner,client FROM pebble_identity')
          .single;
      if (identity['owner'] != principal)
        throw StateError('SQLite file belongs to another account');
      clientId = identity['client'] as String;
      for (final row in db.select('SELECT definition FROM pebble_schema')) {
        final table = _Table(object(jsonDecode(row['definition'] as String)));
        if (table.raw) _configureRaw(table);
        tables[table.name] = table;
      }
      versions = _versions();
      schemaVersion = _schemaVersion();
    } catch (_) {
      db.close();
      rethrow;
    }
  }

  final Database db;
  final void Function(Object?) responses;
  late final String clientId;
  final tables = <String, _Table>{};
  final watches = <int, _Watch>{};
  late Map<String, int> versions;
  late int schemaVersion;
  bool _applicationWrite = false;
  var totalUpserts = 0;
  var totalDeletes = 0;

  void _registerFunctions() {
    db.createFunction(
      functionName: 'pebble_scalar',
      deterministic: true,
      directOnly: false,
      argumentCount: const AllowedArgumentCount(1),
      function: (args) => args[0],
    );
    db.createFunction(
      functionName: 'pebble_merge',
      deterministic: true,
      directOnly: false,
      function: (args) => jsonEncode({
        for (final arg in args) ...object(jsonDecode(arg as String)),
      }),
    );
    db.createFunction(
      functionName: 'pebble_diff',
      deterministic: true,
      directOnly: false,
      argumentCount: const AllowedArgumentCount(2),
      function: (args) {
        final old = object(jsonDecode(args[0] as String));
        final next = object(jsonDecode(args[1] as String));
        return jsonEncode({
          for (final key in {...old.keys, ...next.keys})
            if (old[key] != next[key]) key: next[key],
        });
      },
    );
  }

  Object? run(String name, Object? arg) {
    switch (name) {
      case 'schema':
        replaceSchema(arg as Json);
      case 'raw':
        replaceRaw(arg as List<Json>);
      case 'rawTriggers':
        rawTriggers(arg as String);
      case 'setSyncEnabled':
        transaction(
          () => db.execute('UPDATE pebble_identity SET enabled=?', [
            arg == true ? 1 : 0,
          ]),
        );
      case 'accept':
        accept(arg as Json);
      case 'drop':
        drop(arg as List<String>);
      case 'unsubscribe':
        transaction(
          () =>
              db.execute('DELETE FROM pebble_subscriptions WHERE id=?', [arg]),
        );
      case 'bindSubscriptions':
        bindSubscriptions(arg as Map<int, List<String>>);
      case 'received':
        completeUpload(arg as (int, Json?));
      case 'acceptCheckpoint':
        acceptCheckpoint(arg as (int, int, bool));
      case 'resync':
        resync(arg as (bool, bool));
      case 'clear':
        clear(arg as (bool, bool, bool));
      case 'storeProfiles':
        _storeProfiles(arg as (List<String>, List<Json>, int));
      case 'storeUserAvatar':
        final (id, version, bytes) = arg as (String, String, Uint8List);
        db.execute(
          'UPDATE pebble_user_profiles SET avatar=? WHERE id=? AND avatar_version=?',
          [bytes, id, version],
        );
      case 'close':
        db.close();
      default:
        return _result(name, arg);
    }
    return null;
  }

  Object? _result(String name, Object? arg) => switch (name) {
    'userProfiles' => _userProfiles(arg as List<String>),
    'userAvatar' => _userAvatar(arg as (String, String, int)),
    'query' => query(arg as DatabaseSql),
    'read' => read(arg as List<DatabaseSql>),
    'write' => write(arg as List<DatabaseSql>),
    'mutate' => mutate(arg as List<DatabaseMutation>),
    'syncEnabled' =>
      db.select('SELECT enabled FROM pebble_identity').single['enabled'] == 1,
    'identity' => clientId,
    'bucketCursors' =>
      db
          .select(
            'SELECT name AS partition, CAST(cursor AS TEXT) AS cursor FROM pebble_buckets ORDER BY name',
          )
          .map((r) => <String, Object?>{...r})
          .toList(),
    'publish' => publish(arg as Json),
    'subscribe' => subscribe(arg as Json),
    'subscriptions' => subscriptions(arg as List<int>),
    'subscriptionRows' => subscriptionRows(arg as (int, String)),
    'upload' => nextUpload(),
    'target' => writeTarget(),
    'allocate' => allocateCheckpoint(),
    'status' => status(),
    'failures' => failures(),
    'firstFailure' => firstFailure(arg as (int, int)),
    _ => throw StateError('Unknown SQLite command $name'),
  };

  List<Json> _userProfiles(List<String> ids) {
    if (ids.isEmpty) return [];
    final placeholders = List.filled(ids.length, '?').join(',');
    return db
        .select(
          'SELECT profile, checked FROM pebble_user_profiles WHERE id IN ($placeholders)',
          ids,
        )
        .map(
          (row) => {
            ...object(jsonDecode(row['profile'] as String)),
            'checked': row['checked'],
          },
        )
        .toList();
  }

  Uint8List? _userAvatar((String, String, int) input) {
    final (id, version, cutoff) = input;
    final rows = db.select(
      'SELECT avatar FROM pebble_user_profiles WHERE id=? AND avatar_version=? AND checked>?',
      [id, version, cutoff],
    );
    return rows.isEmpty ? null : rows.single['avatar'] as Uint8List?;
  }

  void _storeProfiles((List<String>, List<Json>, int) input) {
    final (removed, profiles, checked) = input;
    transaction(() {
      for (final id in removed) {
        db.execute('DELETE FROM pebble_user_profiles WHERE id=?', [id]);
      }
      for (final profile in profiles) {
        db.execute(
          '''
          INSERT INTO pebble_user_profiles(id, profile, checked, avatar_version) VALUES (?,?,?,?)
          ON CONFLICT(id) DO UPDATE SET profile=excluded.profile, checked=excluded.checked,
            avatar=CASE WHEN avatar_version IS excluded.avatar_version THEN avatar END,
            avatar_version=excluded.avatar_version
        ''',
          [
            profile['id'],
            jsonEncode(profile),
            checked,
            profile['avatarVersion'],
          ],
        );
      }
    });
  }

  T transaction<T>(T Function() execute) {
    db.execute('BEGIN IMMEDIATE');
    late final T result;
    try {
      result = execute();
      db.execute('COMMIT');
    } catch (_) {
      if (!db.autocommit) db.execute('ROLLBACK');
      _applicationWrite = false;
      rethrow;
    }
    try {
      _afterCommit();
    } finally {
      _applicationWrite = false;
    }
    return result;
  }

  Map<String, int> _versions() => {
    for (final row in db.select('SELECT name, revision FROM pebble_versions'))
      row['name'] as String: row['revision'] as int,
  };

  int _schemaVersion() =>
      db.select('PRAGMA schema_version').single.values.first as int;

  void _afterCommit() {
    final next = _versions();
    final schema = _schemaVersion();
    final schemaChanged = schema != schemaVersion;
    final changed = {
      for (final name in {...next.keys, ...versions.keys})
        if (next[name] != versions[name]) name,
    };
    versions = next;
    schemaVersion = schema;
    responses(('commit', 0, null));
    for (final entry in watches.entries) {
      final watch = entry.value;
      if (!schemaChanged &&
          (watch.dependencies == null
              ? changed.isEmpty && !_applicationWrite
              : !watch.dependencies!.any(changed.contains))) {
        continue;
      }
      try {
        if (schemaChanged)
          watch.dependencies = observeDependencies(watch.queries);
        responses(('rows', entry.key, read(watch.queries)));
      } catch (error) {
        responses(('watchError', entry.key, error.toString()));
      }
    }
  }

  void watch(int id, List<DatabaseSql> queries) {
    final deps = observeDependencies(queries);
    final rows = read(queries);
    watches[id] = _Watch(queries, deps);
    responses(('rows', id, rows));
  }

  Set<String>? observeDependencies(List<DatabaseSql> queries) {
    final result = <String>{};
    for (final query in queries) {
      final tables = dependencies(query);
      if (tables == null) return null;
      result.addAll(tables);
    }
    return result;
  }

  Set<String>? dependencies(DatabaseSql sql) {
    if (sql.readsFrom case final Set<String> dependencies) {
      return dependencies.map((name) => tables[name]?.physical ?? name).toSet();
    }
    final roots = {
      for (final row in db.select(
        "SELECT rootpage,tbl_name FROM sqlite_schema WHERE rootpage>0",
      ))
        row['rootpage'] as int: row['tbl_name'] as String,
    };
    final output = <String>{};
    for (final row in query(
      DatabaseSql('EXPLAIN ${sql.sql}', args: sql.args),
    )) {
      switch (row['opcode']) {
        case 'VOpen':
          return null;
        case 'OpenRead' || 'ReopenIdx':
          final name = row['p3'] == 0 ? roots[row['p2']] : null;
          if (name == null || !versions.containsKey(name)) return null;
          output.add(name);
      }
    }
    return output;
  }

  List<DatabaseRow> query(DatabaseSql sql) {
    final statement = db.prepare(sql.sql, checkNoTail: true);
    try {
      if (!statement.isReadOnly ||
          !RegExp(
            r'^\s*(SELECT|WITH|EXPLAIN)\b',
            caseSensitive: false,
          ).hasMatch(sql.sql)) {
        throw const PebbleException('READ_ONLY', 'Expected a read-only query');
      }
      return statement
          .select(sql.args)
          .map((row) => <String, Object?>{...row})
          .toList();
    } finally {
      statement.close();
    }
  }

  List<List<DatabaseRow>> read(List<DatabaseSql> queries) {
    db.execute('BEGIN');
    try {
      return queries.map(query).toList();
    } finally {
      db.execute('ROLLBACK');
    }
  }

  void replaceRaw(List<Json> raw) => replaceSchema({
    'tables': tables.values
        .where((table) => !table.raw)
        .map((table) => table.definition)
        .toList(),
    'local_mappings': raw,
  });

  void replaceSchema(Json schema) {
    final proposed = [
      for (final value in schema['tables'] as List? ?? [])
        _Table(object(value)),
      for (final value in schema['local_mappings'] as List? ?? [])
        _Table({...object(value), 'raw': true}),
    ];
    final next = <String, _Table>{};
    final sqlNames = <String>{};
    for (final table in proposed) {
      _validateName(table.name);
      _validateName(table.sqlName);
      if (table.raw) _validateName(table.physical);
      if (next.containsKey(table.name) ||
          !sqlNames.add(table.sqlName.toLowerCase()) ||
          table.direct && table.name != table.sqlName ||
          table.visibleFields
                  .map((name) => name.toLowerCase())
                  .toSet()
                  .length !=
              table.visibleFields.length) {
        throw ArgumentError('Invalid or duplicate local table ${table.name}');
      }
      for (final name in table.fields) {
        _validateName(name);
      }
      next[table.name] = table;
    }
    final previous = Map<String, _Table>.of(tables);
    try {
      transaction(() {
        for (final old in previous.values) {
          final replacement = next[old.name];
          if (replacement != null &&
              jsonEncode(old.definition) == jsonEncode(replacement.definition))
            continue;
          final changedEnums = replacement == null
              ? const <String>{}
              : _changedEnumColumns(old, replacement);
          _rejectChangedEnumWrites(old, changedEnums);
          final pending = db
              .select(
                '''
            SELECT 1 FROM pebble_entries e JOIN pebble_transactions t ON t.id=e.tx
            WHERE json_extract(e.item,'\$.collection')=? AND t.state='queued' LIMIT 1
          ''',
                [old.name],
              )
              .isNotEmpty;
          if (pending &&
              !_preservesQueuedColumns(old, replacement, changedEnums))
            throw const PebbleException(
              'PENDING_WRITES',
              'Schema change would alter a queued collection',
            );
          _dropTable(old, replacement);
        }
        tables
          ..clear()
          ..addAll(next);
        for (final table in next.values) {
          final prior = previous[table.name];
          if (prior != null &&
              jsonEncode(prior.definition) == jsonEncode(table.definition)) {
            tables[table.name] = prior;
            continue;
          }
          _installTable(table, prior);
          if (!table.local) {
            for (final row in db.select(
              'SELECT DISTINCT row_id FROM pebble_visible WHERE collection=?',
              [table.name],
            )) {
              _project(table.name, row['row_id'] as String);
            }
          }
        }
        _trackUserTables();
        db.execute('DELETE FROM pebble_schema');
        for (final table in next.values) {
          db.execute('INSERT INTO pebble_schema VALUES (?,?)', [
            table.name,
            jsonEncode(table.definition),
          ]);
        }
      });
    } catch (_) {
      tables
        ..clear()
        ..addAll(previous);
      rethrow;
    }
  }

  String _staging(_Table table) => 'pebble_migration_${table.name}';

  Json _encodeEnumMutation(Json item) {
    final table = tables[item['collection']];
    if (table == null || item['values'] is! Map) return item;
    final values = object(item['values']);
    for (final name in table.enumArrays) {
      if (!values.containsKey(name)) continue;
      final value = values[name];
      if (value is String && value.startsWith('[')) {
        try {
          final decoded = jsonDecode(value);
          if (decoded is List) values[name] = decoded;
        } on FormatException {
          // The server rejects invalid values with the offending field name.
        }
      } else if (value == null && item['action'] == 'PUT') {
        values[name] = [];
      }
    }
    return {...item, 'values': values};
  }

  Set<String> _changedEnumColumns(_Table old, _Table next) {
    final previous = {
      for (final column in old.columns)
        column['name'] as String: column['logical_type'] as String?,
    };
    final changed = <String>{};
    for (final column in next.columns) {
      final name = column['name'] as String;
      final type = column['logical_type'] as String?;
      final before = previous[name];
      if (previous.containsKey(name) &&
          before != type &&
          (before?.startsWith('enum_') == true ||
              type?.startsWith('enum_') == true)) {
        changed.add(name);
      }
    }
    return changed;
  }

  void _rejectChangedEnumWrites(_Table old, Set<String> columns) {
    if (columns.isEmpty) return;
    final transactions = db.select(
      '''
      SELECT DISTINCT t.id,t.body FROM pebble_transactions t
      JOIN pebble_entries e ON e.tx=t.id
      JOIN json_each(e.item,'\$.values') field
      WHERE t.state='queued' AND json_extract(e.item,'\$.collection')=?
        AND field.key IN (SELECT value FROM json_each(?))
      ''',
      [old.name, jsonEncode(columns.toList())],
    );
    for (final row in transactions) {
      db.execute('INSERT OR IGNORE INTO pebble_failures VALUES(?,?,?)', [
        row['id'],
        row['body'],
        jsonEncode({
          'code': 'ENUM_SCHEMA_CHANGED',
          'message': '枚举字段类型已变更，请重新提交这笔离线写入',
        }),
      ]);
      db.execute("UPDATE pebble_transactions SET state='uploaded' WHERE id=?", [
        row['id'],
      ]);
    }
    if (transactions.isNotEmpty) {
      db.execute('UPDATE pebble_meta SET needs_write=1,target=0');
    }
  }

  bool _preservesQueuedColumns(
    _Table old,
    _Table? next,
    Set<String> changedEnums,
  ) {
    if (next == null ||
        old.raw ||
        next.raw ||
        old.local != next.local ||
        old.direct != next.direct ||
        old.metadata != next.metadata) {
      return false;
    }
    final types = {
      for (final column in next.columns)
        column['name']: (
          (column['type'] as String).toUpperCase(),
          column['logical_type'],
        ),
    };
    return old.columns
        .where((column) => !changedEnums.contains(column['name']))
        .every(
          (column) =>
              types[column['name']] ==
              (
                (column['type'] as String).toUpperCase(),
                column['logical_type'],
              ),
        );
  }

  void _dropTable(_Table old, _Table? next) {
    _dropCapture(old);
    db.execute(
      'DROP TRIGGER IF EXISTS ${_ident('pebble_fixed_id_${old.name}')}',
    );
    if (old.raw) return;
    if (!old.direct) db.execute('DROP VIEW IF EXISTS ${_ident(old.sqlName)}');
    if (next != null && !next.raw) {
      db.execute(
        'ALTER TABLE ${_ident(old.physical)} RENAME TO ${_ident(_staging(old))}',
      );
    } else {
      db.execute('DROP TABLE ${_ident(old.physical)}');
    }
    db.execute('DELETE FROM pebble_versions WHERE name=?', [old.physical]);
  }

  void _installTable(_Table table, _Table? previous) {
    if (table.raw) {
      _configureRaw(table);
      if (_exists(table.physical)) _track(table.physical);
      if (previous?.definition['capture'] == true ||
          table.definition['capture'] == true)
        _captureTriggers(table);
      return;
    }
    final allowed = {
      'TEXT',
      'INTEGER',
      'INT',
      'REAL',
      'FLOAT',
      'DOUBLE',
      'DOUBLE PRECISION',
      'NUMERIC',
      'BLOB',
      'ANY',
    };
    final columnSql = <String>[];
    for (final column in table.columns) {
      final affinity = (column['type'] as String).toUpperCase();
      if (!allowed.contains(affinity))
        throw ArgumentError('Unsupported SQLite type $affinity');
      columnSql.add(
        '${_ident(column['name'] as String)} ${table.direct ? 'ANY' : affinity}',
      );
    }
    db.execute(
      'CREATE TABLE ${_ident(table.physical)} (id TEXT PRIMARY KEY NOT NULL'
      '${columnSql.isEmpty ? '' : ',${columnSql.join(',')}'}'
      '${table.metadata && !table.direct ? ',_metadata TEXT,_deleted INTEGER' : ''})${table.direct ? ' STRICT' : ''}',
    );
    if (previous != null && !previous.raw) {
      final common = table.visibleFields
          .where(previous.visibleFields.contains)
          .map(_ident)
          .join(',');
      db.execute(
        'INSERT INTO ${_ident(table.physical)} ($common) '
        'SELECT $common FROM ${_ident(_staging(previous))}',
      );
      db.execute('DROP TABLE ${_ident(_staging(previous))}');
    }
    for (final raw in table.definition['indexes'] as List? ?? []) {
      final index = object(raw);
      final name = index['name'] as String;
      _validateName(name);
      final columns = (index['columns'] as List)
          .map(object)
          .map((column) {
            final field = column['name'] as String;
            if (!table.visibleFields.contains(field))
              throw ArgumentError('Unknown index column $field');
            return '${_ident(field)} ${column['ascending'] == false ? 'DESC' : 'ASC'}';
          })
          .join(',');
      db.execute(
        'CREATE INDEX ${_ident('${table.physical}__$name')} ON ${_ident(table.physical)}($columns)',
      );
    }
    if (!table.direct) _view(table);
    _track(table.physical);
    if (!table.local) _captureTriggers(table);
  }

  void _view(_Table table) {
    final physical = _ident(table.physical);
    final presentation = _ident(table.sqlName);
    final fields = table.visibleFields.map(_ident).toList();
    db.execute(
      'CREATE VIEW $presentation AS SELECT ${fields.join(',')} FROM $physical',
    );
    final insert =
        'INSERT INTO $physical(${fields.join(',')}) VALUES(${fields.map((f) => 'NEW.$f').join(',')})';
    final update =
        'UPDATE $physical SET ${fields.map((f) => '$f=NEW.$f').join(',')} WHERE id=OLD.id';
    final delete = 'DELETE FROM $physical WHERE id=OLD.id';
    for (final entry in {
      'INSERT': insert,
      'UPDATE': update,
      'DELETE': delete,
    }.entries) {
      db.execute(
        'CREATE TRIGGER ${_ident('pebble_view_${table.name}_${entry.key}')} '
        'INSTEAD OF ${entry.key} ON $presentation BEGIN ${entry.value}; END',
      );
    }
  }

  bool _exists(String table) => db.select(
    "SELECT 1 FROM sqlite_schema WHERE name=? AND type='table'",
    [table],
  ).isNotEmpty;

  void _configureRaw(_Table table) {
    var put = table.definition['put'];
    var delete = table.definition['delete'];
    if (!table.local && (put == null || delete == null)) {
      final source = table.definition['table_name'] as String?;
      final columns = source == null
          ? <String>[]
          : db
                .select('SELECT name FROM pragma_table_info(?) ORDER BY cid', [
                  source,
                ])
                .map((row) => row['name'] as String)
                .toList();
      if (!columns.remove('id')) {
        throw ArgumentError(
          'Raw table ${table.name} needs a local table with an id column',
        );
      }
      final configured = table.definition['synced_columns'] as List?;
      final fields = configured == null
          ? columns
          : columns.where(configured.contains).toList();
      final physical = _ident(table.physical);
      final names = fields.map(_ident).toList();
      final bindings = List.filled(names.length + 1, '?').join(',');
      final conflict = names.isEmpty
          ? 'NOTHING'
          : 'UPDATE SET ${names.map((name) => '$name=excluded.$name').join(',')}';
      put ??= {
        'sql':
            'INSERT INTO $physical(${['id', ...names].join(',')}) VALUES($bindings) ON CONFLICT(id) DO $conflict',
        'bindings': [
          {'source': 'id'},
          for (final field in fields) {'source': 'field', 'field': field},
        ],
      };
      delete ??= {
        'sql': 'DELETE FROM $physical WHERE id=?',
        'bindings': [
          {'source': 'id'},
        ],
      };
    }
    for (final (mapping, removal) in [(put, false), (delete, true)]) {
      if (mapping == null) continue;
      final definition = object(mapping);
      final bindings = (definition['bindings'] as List? ?? const []).map(
        object,
      );
      for (final binding in bindings) {
        final source = binding['source'];
        final field = binding['field'] as String? ?? '';
        final valid = switch (source) {
          'id' => field.isEmpty,
          'record' || 'remaining' => !removal && field.isEmpty,
          'field' => !removal && field.isNotEmpty,
          _ => false,
        };
        if (!valid)
          throw ArgumentError('Invalid raw binding for ${table.name}');
      }
      final statement = db.prepare(
        definition['sql'] as String,
        checkNoTail: true,
      );
      try {
        if (statement.isReadOnly ||
            statement.parameterCount != bindings.length) {
          throw ArgumentError('Invalid raw write statement for ${table.name}');
        }
      } finally {
        statement.close();
      }
    }
    table.rawPut = put == null ? null : object(put);
    table.rawDelete = delete == null ? null : object(delete);
  }

  void _trackUserTables() {
    for (final row in db.select(
      "SELECT name FROM pragma_table_list WHERE schema='main' AND type='table' AND name NOT GLOB 'sqlite_*' AND name NOT GLOB 'pebble_*'",
    )) {
      final name = row['name'] as String;
      _track(name);
    }
  }

  void _track(String name) {
    db.execute('INSERT OR IGNORE INTO pebble_versions VALUES (?,0)', [name]);
    final fields = db
        .select('SELECT name FROM pragma_table_xinfo(?) WHERE hidden=0', [name])
        .map((row) => _ident(row['name'] as String))
        .toList();
    if (fields.isEmpty) return;
    for (final action in ['INSERT', 'UPDATE', 'DELETE']) {
      final test = action == 'UPDATE'
          ? 'WHEN ${fields.map((f) => 'NEW.$f IS NOT OLD.$f').join(' OR ')}'
          : '';
      db.execute('''
        CREATE TRIGGER IF NOT EXISTS ${_ident('pebble_track_${name}_$action')}
        AFTER $action ON ${_ident(name)} $test BEGIN
          UPDATE pebble_versions SET revision=revision+1 WHERE name=${_literal(name)};
        END
      ''');
    }
  }

  void rawTriggers(String name) {
    final table = tables[name];
    if (table == null || !table.raw)
      throw ArgumentError('Unknown raw table $name');
    replaceSchema({
      'tables': tables.values
          .where((table) => !table.raw)
          .map((table) => table.definition)
          .toList(),
      'local_mappings': tables.values
          .where((table) => table.raw)
          .map(
            (table) => table.name == name
                ? {...table.definition, 'capture': true}
                : table.definition,
          )
          .toList(),
    });
  }

  void _dropCapture(_Table table) {
    for (final action in ['INSERT', 'UPDATE', 'DELETE']) {
      db.execute(
        'DROP TRIGGER IF EXISTS ${_ident('pebble_capture_${table.name}_$action')}',
      );
    }
  }

  String _jsonFields(List<String> fields, String ref) {
    if (fields.isEmpty) return "'{}'";
    final groups = <String>[];
    for (var offset = 0; offset < fields.length; offset += 40) {
      final group = fields.skip(offset).take(40);
      groups.add(
        'json_object(${[
          for (final field in group) ...[_literal(field), 'pebble_scalar($ref.${_ident(field)})'],
        ].join(',')})',
      );
    }
    return groups.length == 1
        ? groups.single
        : 'pebble_merge(${groups.join(',')})';
  }

  void _captureTriggers(_Table table) {
    if (table.local) return;
    final fields = table.fields;
    final includeOld = table.definition['include_old'];
    final previous = switch (includeOld) {
      true => fields,
      List list => list.cast<String>(),
      _ => const <String>[],
    };
    for (final action in ['INSERT', 'UPDATE', 'DELETE']) {
      final row = action == 'DELETE' ? 'OLD' : 'NEW';
      final wire = switch (action) {
        'INSERT' => 'PUT',
        'UPDATE' => 'PATCH',
        _ => 'DELETE',
      };
      final patch =
          'pebble_diff(${_jsonFields(fields, 'OLD')},${_jsonFields(fields, 'NEW')})';
      final condition = [
        'EXISTS(SELECT 1 FROM pebble_capture)',
        if ((table.raw || table.definition['ignore_empty_update'] == true) &&
            action == 'UPDATE')
          '$patch <> \'{}\'',
      ].join(' AND ');
      final values = switch (action) {
        'INSERT' => "pebble_diff('{}',${_jsonFields(fields, 'NEW')})",
        'UPDATE' => patch,
        _ => null,
      };
      final changedOld =
          table.definition['include_old_only_when_changed'] == true &&
          action == 'UPDATE';
      final old = changedOld
          ? 'pebble_diff(${_jsonFields(previous, 'NEW')},${_jsonFields(previous, 'OLD')})'
          : _jsonFields(previous, 'OLD');
      final json = [
        "'action'",
        _literal(wire),
        "'collection'",
        _literal(table.name),
        "'row_id'",
        '$row.id',
        if (values != null) ...["'values'", 'json($values)'],
        if (action != 'INSERT' && previous.isNotEmpty) ...[
          "'previous'",
          'json($old)',
        ],
        if (table.metadata && !table.direct && !table.raw) ...[
          "'metadata'",
          '$row._metadata',
        ],
      ].join(',');
      final statement =
          table.definition['insert_only'] == true && action != 'INSERT'
          ? "SELECT RAISE(ABORT, 'Table only accepts inserts')"
          : 'INSERT INTO pebble_entries(tx,item) SELECT tx,json_object($json) FROM pebble_capture';
      db.execute('''
        CREATE TRIGGER ${_ident('pebble_capture_${table.name}_$action')}
        AFTER $action ON ${_ident(table.physical)} WHEN $condition
        BEGIN $statement; END
      ''');
    }
    db.execute(
      'CREATE TRIGGER IF NOT EXISTS ${_ident('pebble_fixed_id_${table.name}')} '
      'BEFORE UPDATE ON ${_ident(table.physical)} WHEN OLD.id IS NOT NEW.id AND EXISTS(SELECT 1 FROM pebble_capture) '
      "BEGIN SELECT RAISE(ABORT,'id is immutable'); END",
    );
  }

  T _capture<T>(T Function(int tx) write) => transaction(() {
    db.execute('INSERT INTO pebble_transactions DEFAULT VALUES');
    final id = db.lastInsertRowId;
    db.execute('INSERT INTO pebble_capture VALUES (?)', [id]);
    final result = write(id);
    _applicationWrite = true;
    db.execute('DELETE FROM pebble_capture');
    final entries = db.select(
      'SELECT item FROM pebble_entries WHERE tx=? ORDER BY id',
      [id],
    );
    if (entries.isEmpty) {
      db.execute('DELETE FROM pebble_transactions WHERE id=?', [id]);
    } else {
      final payload = jsonEncode({
        'client_id': clientId,
        'transaction': '$id',
        'mutations': entries
            .map(
              (row) => _encodeEnumMutation(
                object(jsonDecode(row['item'] as String)),
              ),
            )
            .toList(),
      });
      if (utf8.encode(payload).length > 2 << 20) {
        throw const PebbleException(
          'TRANSACTION_TOO_LARGE',
          'A sync transaction may not exceed 2 MiB',
        );
      }
      db.execute('UPDATE pebble_transactions SET body=? WHERE id=?', [
        payload,
        id,
      ]);
      db.execute(
        'UPDATE pebble_meta SET writes=writes+1, needs_write=1, target=0, seen=0 WHERE key=1',
      );
    }
    return result;
  });

  int write(List<DatabaseSql> statements) => _capture((id) {
    for (final input in statements) {
      final sql = input.sql.trimLeft();
      if (RegExp(
            r'\b(pebble_|sqlite_)[a-z0-9_]+\b',
            caseSensitive: false,
          ).hasMatch(sql) ||
          !RegExp(
            r'^(INSERT|UPDATE|DELETE|REPLACE|WITH|CREATE (TABLE|INDEX|VIEW)|ALTER TABLE|DROP (TABLE|INDEX|VIEW))\b',
            caseSensitive: false,
          ).hasMatch(sql)) {
        throw const PebbleException(
          'SQLITE',
          'Unsupported SQL in the application write transaction',
        );
      }
      final prepared = db.prepare(sql, checkNoTail: true);
      try {
        prepared.execute(input.args);
      } finally {
        prepared.close();
      }
      _trackUserTables();
    }
    return id;
  });

  List<String> mutate(List<DatabaseMutation> mutations) => _capture((_) {
    final ids = <String>[];
    for (final mutation in mutations) {
      final table = tables[mutation.table];
      if (table == null || table.raw)
        throw ArgumentError('Unknown managed table ${mutation.table}');
      final id = mutation.id ?? newRecordId();
      if (id.isEmpty ||
          id.length > 255 ||
          mutation.values.keys.any(
            (key) => !table.visibleFields.contains(key) || key == 'id',
          )) {
        throw ArgumentError('Invalid record ID or field');
      }
      final name = _ident(table.physical);
      final fields = mutation.values.keys.map(_ident).toList();
      final args = mutation.values.values.map(_sqliteValue).toList();
      if (mutation.action == MutationAction.create) {
        final columns = ['id', ...fields];
        db.execute(
          'INSERT INTO $name(${columns.join(',')}) VALUES(${List.filled(columns.length, '?').join(',')})',
          [id, ...args],
        );
      } else {
        if (db.select('SELECT 1 FROM $name WHERE id=?', [id]).isEmpty) {
          throw const PebbleException(
            'ROW_NOT_FOUND',
            'Local record does not exist',
          );
        }
        if (mutation.action == MutationAction.delete) {
          db.execute('DELETE FROM $name WHERE id=?', [id]);
        } else if (fields.isNotEmpty) {
          db.execute(
            'UPDATE $name SET ${fields.map((field) => '$field=?').join(',')} WHERE id=?',
            [...args, id],
          );
        }
      }
      ids.add(id);
    }
    return ids;
  });
}

Object? _sqliteValue(Object? value) => switch (value) {
  bool boolean => boolean ? 1 : 0,
  Uint8List bytes => bytes,
  Map() || List() => jsonEncode(value),
  _ => value,
};

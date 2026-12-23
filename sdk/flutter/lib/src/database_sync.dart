part of 'database.dart';

extension _Replication on _Store {
  void accept(Json page) {
    final bucket = page['partition'] as String;
    final operations = (page['operations'] as List? ?? []).cast<Json>();
    if (bucket.isEmpty) throw const FormatException('Empty bucket name');
    final after = _wireInt(page['cursor']);
    final next = _wireInt(page['next_cursor']);
    transaction(() {
      db.execute('INSERT OR IGNORE INTO pebble_buckets(name) VALUES (?)', [
        bucket,
      ]);
      final state = db.select(
        'SELECT cursor,checksum FROM pebble_buckets WHERE name=?',
        [bucket],
      ).single;
      var cursor = state['cursor'] as int;
      var checksum = state['checksum'] as int;
      var last = after;
      if (next <= cursor) return;
      if (after != cursor)
        throw const FormatException(
          'Sync page does not continue the saved bucket',
        );
      for (final op in operations) {
        final sequence = _wireInt(op['sequence']);
        if (sequence <= last)
          throw const FormatException('Sync operations are out of order');
        last = sequence;
        final value = op['checksum'] as int;
        if (value < 0 || value > 0xffffffff)
          throw const FormatException('Invalid operation checksum');
        final change = op['change'] as String;
        final source = op['source'] as String? ?? '';
        checksum = change == 'CLEAR' ? value : (checksum + value) & 0xffffffff;
        switch (change) {
          case 'PUT':
            final data = op['values'] as String;
            object(jsonDecode(data));
            db.execute(
              '''
              INSERT INTO pebble_download VALUES(?,?,?,?,?,?)
              ON CONFLICT(bucket,collection,row_id,source) DO UPDATE SET op=excluded.op,values_json=excluded.values_json
            ''',
              [bucket, op['table'], op['row'], source, sequence, data],
            );
          case 'REMOVE':
            db.execute(
              'DELETE FROM pebble_download WHERE bucket=? AND collection=? AND row_id=? AND source=?',
              [bucket, op['table'], op['row'], source],
            );
          case 'CLEAR':
            db.execute('DELETE FROM pebble_download WHERE bucket=?', [bucket]);
          case 'MOVE':
            break;
          default:
            throw FormatException('Invalid bucket operation $change');
        }
      }
      cursor = last;
      if (cursor != next) throw const FormatException('Invalid page cursor');
      db.execute(
        'UPDATE pebble_buckets SET cursor=?,checksum=?,downloaded=downloaded+? WHERE name=?',
        [cursor, checksum, operations.length, bucket],
      );
    });
  }

  void drop(List<String> names) {
    if (names.isEmpty) return;
    transaction(() {
      for (final name in names) {
        db.execute('DELETE FROM pebble_buckets WHERE name=?', [name]);
        db.execute('DELETE FROM pebble_progress WHERE name=?', [name]);
      }
    });
  }

  Json publish(Json checkpoint) {
    final buckets = (checkpoint['partitions'] as List? ?? []).cast<Json>();
    final priority = checkpoint['priority'] as int?;
    if (priority != null && (priority < 0 || priority > 3)) {
      throw const FormatException('Invalid publication priority');
    }
    final revision = _wireInt(checkpoint['revision']);
    final write = checkpoint['accepted_write'] == null
        ? null
        : _wireInt(checkpoint['accepted_write']);
    final cutoff = checkpoint['local_write_cutoff'] as int?;
    final invalid = <String>[];
    final result = transaction(() {
      final covered = buckets
          .where(
            (bucket) =>
                priority == null || (bucket['priority'] as int) <= priority,
          )
          .toList();
      for (final bucket in covered) {
        final bucketPriority = bucket['priority'] as int;
        if (bucketPriority < 0 ||
            bucketPriority > 3 ||
            (bucket['operation_count'] as int) < 0) {
          throw const FormatException('Invalid checkpoint bucket');
        }
        final name = bucket['partition'] as String;
        final expected = (bucket['checksum'] as int) & 0xffffffff;
        final known = db.select(
          'SELECT checksum FROM pebble_buckets WHERE name=?',
          [name],
        );
        final actual = known.isEmpty ? 0 : known.single['checksum'] as int;
        if (actual != expected) invalid.add(name);
      }
      if (invalid.isNotEmpty) {
        for (final name in invalid) {
          db.execute('DELETE FROM pebble_buckets WHERE name=?', [name]);
        }
        return {'published': false};
      }
      final byName = {
        for (final bucket in covered) bucket['partition'] as String: bucket,
      };
      for (final entry in byName.entries) {
        db.execute(
          '''
          INSERT INTO pebble_buckets(name,cursor,total) VALUES(?,?,?)
          ON CONFLICT(name) DO UPDATE SET cursor=max(cursor,excluded.cursor),total=excluded.total
        ''',
          [entry.key, revision, entry.value['operation_count']],
        );
        db.execute(
          '''
          INSERT INTO pebble_progress(name,priority,total) VALUES(?,?,?)
          ON CONFLICT(name) DO UPDATE SET priority=excluded.priority,total=excluded.total
        ''',
          [entry.key, entry.value['priority'], entry.value['operation_count']],
        );
      }
      if (priority == null && write != null) {
        db.execute('UPDATE pebble_meta SET seen=max(seen,?)', [write]);
      }
      final meta = db.select('SELECT * FROM pebble_meta').single;
      final firstQueued =
          db
                  .select(
                    "SELECT min(id) AS id FROM pebble_transactions WHERE state='queued'",
                  )
                  .single['id']
              as int?;
      final blocked =
          firstQueued != null ||
          meta['needs_write'] == 1 ||
          (meta['target'] as int) > (meta['seen'] as int);
      final zeroOnly =
          priority == null &&
          covered.isNotEmpty &&
          covered.every((b) => b['priority'] == 0);
      final fenceReady =
          cutoff != null && (firstQueued == null || firstQueued > cutoff);
      final full = priority == null && (!blocked || fenceReady);
      if (!full && blocked && priority != 0 && !zeroOnly) {
        return {'published': false};
      }
      final touched = <(String, String)>{};
      void collect(String sql, [List<Object?> args = const []]) {
        for (final row in db.select(sql, args)) {
          touched.add((row['collection'] as String, row['row_id'] as String));
        }
      }

      for (final name in byName.keys) {
        collect(
          '''
          SELECT d.collection,d.row_id FROM pebble_download d
          LEFT JOIN pebble_visible v USING(bucket,collection,row_id,source)
          WHERE d.bucket=? AND (v.op IS NOT d.op OR v.values_json IS NOT d.values_json)
        ''',
          [name],
        );
        if (full) {
          collect(
            '''
            SELECT v.collection,v.row_id FROM pebble_visible v
            LEFT JOIN pebble_download d USING(bucket,collection,row_id,source)
            WHERE v.bucket=? AND d.op IS NULL
          ''',
            [name],
          );
          db.execute('DELETE FROM pebble_visible WHERE bucket=?', [name]);
        }
        db.execute(
          '''
          INSERT INTO pebble_visible SELECT * FROM pebble_download WHERE bucket=?
          ON CONFLICT(bucket,collection,row_id,source) DO UPDATE SET op=excluded.op,values_json=excluded.values_json
        ''',
          [name],
        );
        db.execute('UPDATE pebble_progress SET published=? WHERE name=?', [
          DateTime.now().microsecondsSinceEpoch,
          name,
        ]);
      }

      if (full) {
        collect('SELECT collection,row_id FROM pebble_reprojection');
        db.execute('DELETE FROM pebble_reprojection');
        for (final row in db.select(
          'SELECT DISTINCT bucket FROM pebble_visible',
        )) {
          final name = row['bucket'] as String;
          if (byName.containsKey(name)) continue;
          collect(
            'SELECT collection,row_id FROM pebble_visible WHERE bucket=?',
            [name],
          );
          db.execute('DELETE FROM pebble_visible WHERE bucket=?', [name]);
        }
        // A manual checkpoint only covers its captured range. Later writes
        // must keep their optimistic overlays until their own acknowledgement.
        final uploaded = !blocked
            ? "state='uploaded'"
            : "state='uploaded' AND id<=$cutoff";
        collect('''
          SELECT json_extract(item,'\$.collection') AS collection,json_extract(item,'\$.row_id') AS row_id
          FROM pebble_entries e WHERE e.tx IN (SELECT id FROM pebble_transactions WHERE $uploaded)
        ''');
        db.execute('DELETE FROM pebble_transactions WHERE $uploaded');
        db.execute(
          'UPDATE pebble_meta SET revision=?,applied=max(applied,coalesce(?,0))',
          [revision, write],
        );
      }
      var upserts = 0;
      var deletes = 0;
      for (final (table, id) in touched) {
        final result = _project(table, id);
        upserts += result > 0 ? 1 : 0;
        deletes += result < 0 ? 1 : 0;
      }
      return {'published': full, 'upserts': upserts, 'deletes': deletes};
    });
    if (invalid.isNotEmpty) {
      throw const PebbleException(
        'CHECKPOINT_CHECKSUM',
        'Bucket checksum mismatch',
      );
    }
    totalUpserts += result['upserts'] as int? ?? 0;
    totalDeletes += result['deletes'] as int? ?? 0;
    return result;
  }

  int _project(String collection, String id) {
    final table = tables[collection];
    if (table == null || table.local) return 0;
    final baseline = db.select(
      '''
      SELECT values_json FROM pebble_visible WHERE collection=? AND row_id=?
      ORDER BY op DESC,bucket,source LIMIT 1
    ''',
      [collection, id],
    );
    Json? row = baseline.isEmpty
        ? null
        : object(jsonDecode(baseline.single['values_json'] as String));
    for (final statement in db.select(
      '''
      SELECT item FROM pebble_entries WHERE json_extract(item,'\$.collection')=?
        AND json_extract(item,'\$.row_id')=? ORDER BY id
    ''',
      [collection, id],
    )) {
      final entry = object(jsonDecode(statement['item'] as String));
      switch (entry['action']) {
        case 'DELETE':
          row = null;
        case 'PUT':
          row = object(entry['values']);
        case 'PATCH':
          row = {...?row, ...object(entry['values'])};
      }
    }
    if (table.raw) return _projectRaw(table, id, row);
    final physical = _ident(table.physical);
    if (row == null) {
      db.execute('DELETE FROM $physical WHERE id=?', [id]);
      return db.updatedRows == 0 ? 0 : -1;
    }
    final fields = table.visibleFields.where((field) => field != 'id').toList();
    final names = fields.map(_ident).toList();
    final all = ['id', ...names];
    final conflict = names.isEmpty
        ? 'DO NOTHING'
        : 'DO UPDATE SET ${names.map((n) => '$n=excluded.$n').join(',')} '
              'WHERE ${names.map((n) => '$n IS NOT excluded.$n').join(' OR ')}';
    db.execute(
      'INSERT INTO $physical(${all.join(',')}) VALUES(${List.filled(all.length, '?').join(',')}) '
      'ON CONFLICT(id) $conflict',
      [id, ...fields.map((field) => _sqliteValue(row?[field]))],
    );
    return db.updatedRows > 0 ? 1 : 0;
  }

  int _projectRaw(_Table table, String id, Json? row) {
    final definition = row == null ? table.rawDelete : table.rawPut;
    if (definition == null) return 0;
    final bindings = (definition['bindings'] as List? ?? [])
        .map(object)
        .toList();
    final selected = {
      for (final binding in bindings)
        if (binding['source'] == 'field') binding['field'] as String,
    };
    final remaining = {
      for (final entry in (row ?? const <String, Object?>{}).entries)
        if (!selected.contains(entry.key)) entry.key: entry.value,
    };
    final parameters = [
      for (final binding in bindings)
        switch (binding['source']) {
          'id' => id,
          'record' => row == null ? null : jsonEncode(row),
          'field' => _sqliteValue(row?[binding['field']]),
          'remaining' => remaining.isEmpty ? null : jsonEncode(remaining),
          _ => throw const FormatException('Invalid raw table parameter'),
        },
    ];
    final statement = db.prepare(
      definition['sql'] as String,
      checkNoTail: true,
    );
    try {
      statement.execute(parameters);
      return db.updatedRows == 0
          ? 0
          : row == null
          ? -1
          : 1;
    } finally {
      statement.close();
    }
  }

  int subscribe(Json selection) => transaction(() {
    final name = selection['stream'] as String;
    final params = selection['parameters'] as String;
    final priority = selection['override_priority'] as int?;
    final ttl = selection['ttl'] as int;
    if (name.isEmpty ||
        ttl < 0 ||
        (priority != null && (priority < 0 || priority > 3))) {
      throw ArgumentError('Invalid sync subscription');
    }
    final expires = _expires(ttl);
    return db
            .select(
              '''
      INSERT INTO pebble_subscriptions(stream,params,priority,ttl,expires) VALUES(?,?,?,?,?)
      ON CONFLICT(stream,params) DO UPDATE SET
        ttl=excluded.ttl,expires=excluded.expires,
        priority=coalesce(min(priority,excluded.priority),priority,excluded.priority)
      RETURNING id
    ''',
              [name, params, priority, ttl, expires],
            )
            .single['id']
        as int;
  });

  int _expires(int ttl) =>
      DateTime.now().add(Duration(seconds: ttl)).microsecondsSinceEpoch;

  List<Json> subscriptions(List<int> active) => transaction(() {
    final now = DateTime.now().microsecondsSinceEpoch;
    for (final id in active) {
      db.execute(
        'UPDATE pebble_subscriptions SET expires=?+ttl*1000000 WHERE id=?',
        [now, id],
      );
    }
    db.execute('DELETE FROM pebble_subscriptions WHERE expires<?', [now]);
    return db
        .select('SELECT * FROM pebble_subscriptions ORDER BY id')
        .map(
          (r) => <String, Object?>{
            'id': r['id'],
            'stream': r['stream'],
            'parameters': jsonDecode(r['params'] as String),
            'override_priority': r['priority'],
            'expires': r['expires'],
          },
        )
        .toList();
  });

  void bindSubscriptions(Map<int, List<String>> bindings) => transaction(() {
    db.execute('DELETE FROM pebble_subscription_buckets');
    for (final entry in bindings.entries) {
      for (final name in entry.value) {
        db.execute(
          '''
          INSERT OR IGNORE INTO pebble_subscription_buckets(subscription,bucket)
          SELECT id,? FROM pebble_subscriptions WHERE id=?
        ''',
          [name, entry.key],
        );
      }
    }
  });

  List<DatabaseRow> subscriptionRows((int, String) input) {
    final (id, name) = input;
    final table = tables[name];
    if (table == null) return [];
    return query(
      DatabaseSql(
        '''
      SELECT record.* FROM ${_ident(table.physical)} record WHERE EXISTS (
        SELECT 1 FROM pebble_subscription_buckets b JOIN pebble_visible v USING(bucket)
        WHERE b.subscription=? AND v.collection=? AND v.row_id=record.id
      ) ORDER BY record.id
    ''',
        args: [id, name],
      ),
    );
  }

  Json? nextUpload() {
    final rows = db.select(
      "SELECT id,body FROM pebble_transactions WHERE state='queued' ORDER BY id LIMIT 1",
    );
    return rows.isEmpty ? null : {...rows.single};
  }

  void completeUpload((int, Json?) value) => transaction(() {
    final (id, rejection) = value;
    if (rejection != null) {
      db.execute(
        '''
        INSERT OR IGNORE INTO pebble_failures SELECT id,body,? FROM pebble_transactions WHERE id=?
      ''',
        [jsonEncode(rejection), id],
      );
    }
    db.execute("UPDATE pebble_transactions SET state='uploaded' WHERE id=?", [
      id,
    ]);
    db.execute('UPDATE pebble_meta SET needs_write=1,target=0');
  });

  int? writeTarget() {
    final meta = db.select('''
      SELECT writes,needs_write,
        EXISTS(SELECT 1 FROM pebble_transactions WHERE state='queued') AS queued FROM pebble_meta
    ''').single;
    return meta['queued'] == 0 && meta['needs_write'] == 1
        ? meta['writes'] as int
        : null;
  }

  int allocateCheckpoint() => transaction(
    () =>
        db
                .select(
                  'UPDATE pebble_meta SET requested=requested+1 RETURNING requested',
                )
                .single['requested']
            as int,
  );

  void acceptCheckpoint((int, int, bool) input) => transaction(() {
    final (id, generation, automatic) = input;
    db.execute('UPDATE pebble_meta SET requested=max(requested,?)', [id]);
    if (automatic) {
      db.execute(
        '''
        UPDATE pebble_meta SET target=?,needs_write=0 WHERE writes=?
          AND NOT EXISTS(SELECT 1 FROM pebble_transactions WHERE state='queued')
      ''',
        [id, generation],
      );
    }
  });

  Json status() {
    final meta = db.select('SELECT * FROM pebble_meta').single;
    final pending = db.select('''
      SELECT min(id) AS first, max(id) AS last,
        min(CASE WHEN state='queued' THEN id END) AS first_queued,
        count(CASE WHEN state='queued' THEN 1 END) AS queued
      FROM pebble_transactions
    ''').single;
    return {
      ...meta,
      'enabled':
          db.select('SELECT enabled FROM pebble_identity').single['enabled'] ==
          1,
      'queued': pending['queued'],
      'first_queued': pending['first_queued'],
      'first_pending': pending['first'],
      'last_pending': pending['last'],
      'failed': db
          .select('SELECT count(*) AS count FROM pebble_failures')
          .single['count'],
      'upserts': totalUpserts,
      'deletes': totalDeletes,
      'progress': db
          .select('''
        SELECT p.name,p.priority,p.published,p.total,coalesce(b.downloaded,0) AS downloaded
        FROM pebble_progress p LEFT JOIN pebble_buckets b USING(name)
      ''')
          .map((row) => <String, Object?>{...row})
          .toList(),
      'subscriptions': db
          .select(
            'SELECT id,stream,params,priority,expires FROM pebble_subscriptions',
          )
          .map((r) => <String, Object?>{...r})
          .toList(),
    };
  }

  Json? firstFailure((int, int) range) {
    final rows = db.select(
      'SELECT tx,error FROM pebble_failures WHERE tx BETWEEN ? AND ? ORDER BY tx LIMIT 1',
      [range.$1, range.$2],
    );
    if (rows.isEmpty) return null;
    final row = rows.single;
    return {
      'transaction': row['tx'],
      'error': jsonDecode(row['error'] as String),
    };
  }

  List<Json> failures() => db
      .select('SELECT tx,body,error FROM pebble_failures ORDER BY tx')
      .map(
        (row) => <String, Object?>{
          'transaction': row['tx'],
          'request': jsonDecode(row['body'] as String),
          'error': jsonDecode(row['error'] as String),
        },
      )
      .toList();

  void resync((bool, bool) arg) => transaction(() {
    final (clearProgress, redownload) = arg;
    db.execute(
      'INSERT OR IGNORE INTO pebble_reprojection SELECT collection,row_id FROM pebble_visible',
    );
    if (redownload) db.execute('DELETE FROM pebble_buckets');
    if (clearProgress || redownload) db.execute('DELETE FROM pebble_progress');
  });

  void clear((bool, bool, bool) arg) => transaction(() {
    final (local, soft, discard) = arg;
    if (!discard &&
        db.select('SELECT 1 FROM pebble_transactions LIMIT 1').isNotEmpty) {
      throw const PebbleException(
        'PENDING_WRITES',
        'Re-sync to keep pending changes or explicitly discard them',
      );
    }
    if (!soft) db.execute('DELETE FROM pebble_buckets');
    db.execute('''
      DELETE FROM pebble_visible;
      DELETE FROM pebble_subscriptions;
      DELETE FROM pebble_progress;
      DELETE FROM pebble_transactions;
      DELETE FROM pebble_reprojection;
      UPDATE pebble_meta SET needs_write=0, target=0, seen=0, applied=0, revision=0;
    ''');
    if (discard) db.execute('DELETE FROM pebble_failures');
    for (final table in tables.values) {
      if (table.local && !local) continue;
      if (table.raw) {
        if (table.definition['clear'] case final String sql) db.execute(sql);
      } else {
        db.execute('DELETE FROM ${_ident(table.physical)}');
      }
    }
  });
}

int _wireInt(Object? value) {
  if (value is! String || !RegExp(r'^[0-9]+$').hasMatch(value)) {
    throw const FormatException('Expected a non-negative decimal integer');
  }
  return int.parse(value);
}

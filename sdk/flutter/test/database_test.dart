import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:pebble_flutter/pebble_flutter.dart';
import 'package:pebble_flutter/src/database.dart';

void main() {
  late Directory directory;
  late AccountDatabase db;
  late String file;

  setUp(() async {
    directory = await Directory.systemTemp.createTemp('pebble-sqlite-');
    file = '${directory.path}/account.sqlite';
    db = await AccountDatabase.open(file, 'users:test');
    await db.command<void>('schema', {
      'tables': [
        {
          'name': 'todos',
          'columns': [
            {'name': 'title', 'type': 'text'},
            {'name': 'tag_id', 'type': 'text'},
          ],
        },
        {
          'name': 'tags',
          'local_only': true,
          'columns': [
            {'name': 'name', 'type': 'text'},
          ],
        },
        {'name': 'other', 'local_only': true, 'columns': []},
      ],
    });
  });

  tearDown(() async {
    await db.close();
    await directory.delete(recursive: true);
  });

  test(
    'watch emits consistent JOIN snapshots after local commits only',
    () async {
      final received = <List<DatabaseRow>>[];
      final stream = db
          .watch(
            const DatabaseSql(
              'SELECT todos.title, tags.name FROM todos LEFT JOIN tags ON tags.id=todos.tag_id',
            ),
          )
          .listen(received.add);
      await db.query(const DatabaseSql('SELECT id FROM todos'));
      expect(received, [[]]);
      await db.command<int>('write', const [
        DatabaseSql(
          'INSERT INTO todos(id,title,tag_id) VALUES(?,?,?)',
          args: ['a', 'First', 't'],
        ),
        DatabaseSql(
          'INSERT INTO tags(id,name) VALUES(?,?)',
          args: ['t', 'Work'],
        ),
      ]);
      expect(received.last, [
        {'title': 'First', 'name': 'Work'},
      ]);
      await db.command<int>('write', const [
        DatabaseSql("INSERT INTO other(id) VALUES ('o')"),
      ]);
      expect(received.length, 2);
      await expectLater(
        db.command<int>('write', const [
          DatabaseSql("UPDATE tags SET name='Rolled back'"),
          DatabaseSql("INSERT INTO tags(id) VALUES ('t')"),
        ]),
        throwsA(isA<PebbleException>()),
      );
      expect(received.length, 2);
      await db.command<int>('write', const [
        DatabaseSql("UPDATE tags SET name='Home'"),
      ]);
      expect(received.last, [
        {'title': 'First', 'name': 'Home'},
      ]);
      await stream.cancel();
    },
  );

  test('queued mutations and visible rows survive restart', () async {
    await db.command<List<String>>('mutate', const [
      DatabaseMutation.create('todos', id: 'a', values: {'title': 'Offline'}),
    ]);
    final original = await db.command<Json?>('upload');
    await db.close();
    db = await AccountDatabase.open(file, 'users:test');
    expect(await db.command<Json?>('upload'), original);
    expect(await db.query(const DatabaseSql('SELECT title FROM todos')), [
      {'title': 'Offline'},
    ]);
    await db.command<void>('schema', {
      'tables': [
        {
          'name': 'todos',
          'columns': [
            {'name': 'title', 'type': 'text'},
            {'name': 'tag_id', 'type': 'text'},
            {'name': 'note', 'type': 'text'},
          ],
        },
      ],
    });
    expect(await db.command<Json?>('upload'), original);
    expect(await db.query(const DatabaseSql('SELECT title,note FROM todos')), [
      {'title': 'Offline', 'note': null},
    ]);
  });

  test('download updates watch only after verified publication', () async {
    final received = <List<DatabaseRow>>[];
    final stream = db
        .watch(const DatabaseSql('SELECT title FROM todos'))
        .listen(received.add);
    await db.command<void>('accept', {
      'partition': 'todos[]',
      'cursor': '0',
      'next_cursor': '1',
      'operations': [
        {
          'change': 'PUT',
          'sequence': '1',
          'table': 'todos',
          'row': 'remote',
          'source': 'remote',
          'values': '{"title":"Remote"}',
          'checksum': 5,
        },
      ],
    });
    expect(received, [[]]);
    final result = await db.command<Json>('publish', {
      'revision': '1',
      'partitions': [
        {
          'partition': 'todos[]',
          'checksum': 5,
          'priority': 0,
          'operation_count': 1,
        },
      ],
    });
    expect(result['published'], true);
    expect(received.last, [
      {'title': 'Remote'},
    ]);
    await stream.cancel();
  });

  test('a row remains visible through the remaining bucket', () async {
    Future<void> stage(String bucket, int sequence, String title) =>
        db.command<void>('accept', {
          'partition': bucket,
          'cursor': '0',
          'next_cursor': '$sequence',
          'operations': [
            {
              'change': 'PUT',
              'sequence': '$sequence',
              'table': 'todos',
              'row': 'shared',
              'source': 'shared',
              'values': jsonEncode({'title': title}),
              'checksum': sequence,
            },
          ],
        });
    Json partition(String name, int checksum, int priority) => {
      'partition': name,
      'checksum': checksum,
      'priority': priority,
      'operation_count': 1,
    };
    final primary = partition('primary', 1, 0);
    final secondary = partition('secondary', 2, 3);
    const titles = DatabaseSql('SELECT title FROM todos');
    await stage('primary', 1, 'Primary');
    await stage('secondary', 2, 'Secondary');
    await db.command<Json>('publish', {
      'revision': '2',
      'priority': 0,
      'partitions': [primary, secondary],
    });
    expect(await db.query(titles), [
      {'title': 'Primary'},
    ]);
    await db.command<Json>('publish', {
      'revision': '2',
      'partitions': [primary, secondary],
    });
    expect(await db.query(titles), [
      {'title': 'Secondary'},
    ]);
    await db.command<void>('drop', ['secondary']);
    expect(await db.query(titles), [
      {'title': 'Secondary'},
    ]);
    await db.command<Json>('publish', {
      'revision': '3',
      'partitions': [primary],
    });
    expect(await db.query(titles), [
      {'title': 'Primary'},
    ]);
  });

  test('a write checkpoint keeps local changes beyond its cutoff', () async {
    await db.command<List<String>>('mutate', const [
      DatabaseMutation.create('todos', id: 'a', values: {'title': 'First'}),
    ]);
    final upload = (await db.command<Json?>('upload'))!;
    final first = upload['id'] as int;
    await db.command<void>('received', (first, null));
    await db.command<List<String>>('mutate', const [
      DatabaseMutation.update('todos', 'a', {'title': 'Later'}),
    ]);
    await db.command<void>('accept', {
      'partition': 'todos[]',
      'cursor': '0',
      'next_cursor': '1',
      'operations': [
        {
          'change': 'PUT',
          'sequence': '1',
          'table': 'todos',
          'row': 'a',
          'source': 'a',
          'values': '{"title":"First"}',
          'checksum': 5,
        },
      ],
    });
    final result = await db.command<Json>('publish', {
      'revision': '1',
      'accepted_write': '1',
      'local_write_cutoff': first,
      'partitions': [
        {
          'partition': 'todos[]',
          'checksum': 5,
          'priority': 3,
          'operation_count': 1,
        },
      ],
    });
    expect(result['published'], isTrue);
    expect(await db.command<Json>('status'), containsPair('applied', 1));
    expect(await db.command<Json>('status'), containsPair('queued', 1));
    expect(await db.query(const DatabaseSql('SELECT title FROM todos')), [
      {'title': 'Later'},
    ]);
  });

  test(
    'raw SQL captures synchronized columns and observes private fields',
    () async {
      await db.command<int>('write', const [
        DatabaseSql(
          'CREATE TABLE local_docs(id TEXT PRIMARY KEY, body TEXT, local TEXT)',
        ),
      ]);
      await db.command<void>('raw', [
        {
          'name': 'docs',
          'table_name': 'local_docs',
          'synced_columns': ['body'],
        },
      ]);
      await db.command<void>('rawTriggers', 'docs');
      final received = <List<DatabaseRow>>[];
      final stream = db
          .watch(const DatabaseSql('SELECT * FROM local_docs'))
          .listen(received.add);
      await db.command<int>('write', const [
        DatabaseSql("INSERT INTO local_docs VALUES('doc','body','private')"),
        DatabaseSql("UPDATE local_docs SET local='still private'"),
        DatabaseSql('UPDATE local_docs SET body=NULL'),
      ]);
      expect(received.last, [
        {'id': 'doc', 'body': null, 'local': 'still private'},
      ]);
      final upload = await db.command<Json?>('upload');
      final wire = jsonDecode(upload!['body'] as String) as Json;
      final entries = (wire['mutations'] as List).cast<Json>();
      expect(entries.map((entry) => entry['action']), ['PUT', 'PATCH']);
      expect(entries.map((entry) => entry['values']), [
        {'body': 'body'},
        {'body': null},
      ]);
      await stream.cancel();
    },
  );

  test(
    'inferred raw mapping updates the synced field and preserves local data',
    () async {
      await db.command<int>('write', const [
        DatabaseSql(
          'CREATE TABLE local_docs(id TEXT PRIMARY KEY, body TEXT, local TEXT)',
        ),
        DatabaseSql(
          "INSERT INTO local_docs VALUES('doc','old body','private')",
        ),
      ]);
      final mapping = [
        {
          'name': 'docs',
          'table_name': 'local_docs',
          'synced_columns': ['body'],
        },
      ];
      await db.command<void>('raw', mapping);
      await db.command<void>('raw', mapping);
      await db.command<void>('accept', {
        'partition': 'docs',
        'cursor': '0',
        'next_cursor': '1',
        'operations': [
          {
            'change': 'PUT',
            'sequence': '1',
            'table': 'docs',
            'row': 'doc',
            'source': 'doc',
            'values': '{"body":"remote content"}',
            'checksum': 1,
          },
        ],
      });
      await db.command<Json>('publish', {
        'revision': '1',
        'partitions': [
          {
            'partition': 'docs',
            'checksum': 1,
            'priority': 0,
            'operation_count': 1,
          },
        ],
      });
      expect(
        await db.query(const DatabaseSql('SELECT body,local FROM local_docs')),
        [
          {'body': 'remote content', 'local': 'private'},
        ],
      );
      expect(await db.command<Json?>('upload'), isNull);
    },
  );
}

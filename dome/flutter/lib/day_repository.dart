import 'dart:convert';

import 'package:pebble_flutter/pebble_flutter.dart';

final daySchema = <String, Object?>{
  'tables': [
    for (final (name, columns) in const [
      (
        'todos',
        [
          'title',
          'note',
          'status',
          'completed_at',
          'created',
          'tag_ids',
          'schedule_kind',
          'starts_at',
          'ends_at',
          'time_zone',
          'reminder',
          'status_at',
          'pinned_at',
          'archived_at',
          'group_id',
          'owner_id',
        ],
      ),
      ('tags', ['name', 'color']),
      (
        'countdowns',
        [
          'title',
          'note',
          'target_date',
          'category',
          'color',
          'created',
          'calendar_type',
          'repeat_rule',
          'reminder',
          'pinned_at',
          'archived_at',
          'group_id',
          'owner_id',
        ],
      ),
      ('withday_groups', ['name', 'detail', 'owner_id', 'dissolved_at']),
      (
        'withday_invites',
        ['group_id', 'invited_user_id', 'inviter_id', 'group_name', 'status'],
      ),
      ('withday_reminders', ['record_id', 'kind', 'rule']),
    ])
      {
        'name': name,
        'ignore_empty_update': true,
        'columns': [
          for (final column in columns) {'name': column, 'type': 'text'},
        ],
      },
  ],
};

class DayRepository {
  DayRepository(this.database);
  final DatabaseClient database;

  Future<void> initialize() => database.replaceSchema(daySchema);
  Stream<List<DatabaseRow>> tasks() => database.watch(
    const DatabaseSql('SELECT * FROM todos ORDER BY created DESC, id'),
  );
  Stream<List<DatabaseRow>> tags() =>
      database.watch(const DatabaseSql('SELECT * FROM tags ORDER BY name, id'));
  Stream<List<DatabaseRow>> countdowns() => database.watch(
    const DatabaseSql('SELECT * FROM countdowns ORDER BY target_date, id'),
  );
  Stream<List<DatabaseRow>> groups() => database.watch(
    const DatabaseSql('SELECT * FROM withday_groups ORDER BY name, id'),
  );
  Stream<List<DatabaseRow>> invites() => database.watch(
    const DatabaseSql('SELECT * FROM withday_invites ORDER BY id'),
  );
  Stream<List<DatabaseRow>> overrides() => database.watch(
    const DatabaseSql('SELECT * FROM withday_reminders ORDER BY id'),
  );

  Future<void> save(String collection, String? id, Json data) async {
    await database.execute(
      id == null
          ? DatabaseMutation.create(collection, values: data)
          : DatabaseMutation.update(collection, id, data),
    );
  }

  Future<void> invite(DatabaseRow group, String uid) =>
      save('withday_invites', null, {
        'group_id': group['id'],
        'group_name': group['name'],
        'invited_user_id': uid,
        'status': 'pending',
      });

  Future<void> respond(String id, String status) =>
      save('withday_invites', id, {'status': status});

  Future<void> delete(String collection, String id) async {
    await database.execute(DatabaseMutation.delete(collection, id));
  }

  Future<void> setState(String id, String state) {
    final now = DateTime.now().toUtc().toIso8601String();
    return save('todos', id, {
      'status': state,
      'status_at': now,
      'completed_at': state == 'completed' ? now : '',
    });
  }

  Future<void> stamp(String collection, String id, String field, bool value) =>
      save(collection, id, {
        field: value ? DateTime.now().toUtc().toIso8601String() : '',
      });

  Future<void> setReminder(
    String kind,
    String record,
    String rule,
    DatabaseRow? existing,
  ) async {
    final id = existing?['id'] as String?;
    if (rule.isEmpty) {
      if (id != null) await delete('withday_reminders', id);
      return;
    }
    await save('withday_reminders', id, {
      if (id == null) ...{'kind': kind, 'record_id': record},
      'rule': rule,
    });
  }

  Future<void> deleteTag(String id) => database.writeTransaction([
    DatabaseSql(
      '''
      UPDATE todos
      SET tag_ids = (SELECT json_group_array(value) FROM json_each(todos.tag_ids) WHERE value != ?)
      WHERE CASE WHEN json_valid(tag_ids) THEN
         json_type(tag_ids) = 'array' AND EXISTS (SELECT 1 FROM json_each(todos.tag_ids) WHERE value = ?)
      ELSE 0 END
    ''',
      args: [id, id],
    ),
    DatabaseSql('DELETE FROM tags WHERE id = ?', args: [id]),
  ]);
}

List<String> tagIds(Object? value) {
  if (value is! String || value.isEmpty) return const [];
  try {
    final decoded = jsonDecode(value);
    return decoded is List ? decoded.whereType<String>().toList() : const [];
  } on FormatException {
    return const [];
  }
}

import 'package:material_ui/material_ui.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

import 'day_planning.dart';
import 'day_repository.dart';
import 'day_widgets.dart';

Future<Json?> editTask(
  BuildContext context,
  DatabaseRow? row,
  List<DatabaseRow> tags, {
  required bool readOnly,
  required bool owner,
  required String personalReminder,
}) {
  final initialTitle = readText(row, 'title');
  final initialNote = readText(row, 'note');
  var title = initialTitle;
  var note = initialNote;
  final selected = tagIds(row?['tag_ids']).toSet();
  final schedule = TaskSchedule(row);
  if (!owner) schedule.reminder = personalReminder;
  return showDialog<Json>(
    context: context,
    builder: (context) => StatefulBuilder(
      builder: (context, refresh) => AlertDialog(
        title: Text(
          readOnly
              ? '任务详情'
              : row == null
              ? '新建待办'
              : '编辑待办',
        ),
        content: SizedBox(
          width: 420,
          child: SingleChildScrollView(
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                TextFormField(
                  initialValue: initialTitle,
                  readOnly: readOnly,
                  onChanged: (value) => title = value,
                  decoration: const InputDecoration(labelText: '标题'),
                ),
                TextFormField(
                  initialValue: initialNote,
                  readOnly: readOnly,
                  onChanged: (value) => note = value,
                  maxLines: 3,
                  minLines: 1,
                  decoration: const InputDecoration(labelText: '备注'),
                ),
                if (tags.isNotEmpty)
                  Padding(
                    padding: const EdgeInsets.symmetric(vertical: 8),
                    child: Wrap(
                      spacing: 8,
                      children: [
                        for (final tag in tags)
                          FilterChip(
                            label: Text(readText(tag, 'name')),
                            selected: selected.contains(tag['id']),
                            onSelected: readOnly
                                ? null
                                : (checked) => refresh(() {
                                    final id = tag['id'] as String;
                                    if (checked) {
                                      selected.add(id);
                                    } else {
                                      selected.remove(id);
                                    }
                                  }),
                          ),
                      ],
                    ),
                  ),
                DayChoice(
                  '日期类型',
                  schedule.kind,
                  scheduleKinds,
                  readOnly
                      ? null
                      : (next) => refresh(() => schedule.changeKind(next)),
                ),
                if (schedule.kind != 'none') ...[
                  _TaskDateField(
                    schedule.kind == 'all_day' ? '日期' : '开始',
                    schedule.start,
                    allDay: schedule.kind == 'all_day',
                    onChanged: readOnly
                        ? null
                        : (value) => refresh(() => schedule.start = value),
                  ),
                  if (schedule.kind == 'range')
                    _TaskDateField(
                      '结束',
                      schedule.end,
                      onChanged: readOnly
                          ? null
                          : (value) => refresh(() => schedule.end = value),
                    ),
                  TextFormField(
                    initialValue: schedule.zone,
                    readOnly: readOnly,
                    decoration: const InputDecoration(
                      labelText: '时区 · 例如 Asia/Shanghai',
                    ),
                    onChanged: (value) =>
                        refresh(() => schedule.zone = value.trim()),
                  ),
                  DayChoice(
                    '提醒',
                    schedule.reminder.startsWith('at:')
                        ? 'at'
                        : schedule.reminder,
                    {
                      ...reminders(schedule.kind),
                      if (!owner) ...{'': '跟随任务默认', 'off': '本账号不提醒'},
                      'at': '自定义时间',
                    },
                    readOnly
                        ? null
                        : (next) => refresh(
                            () => schedule.reminder = next == 'at'
                                ? 'at:${DateTime.now().millisecondsSinceEpoch ~/ 1000 + 3600}'
                                : next,
                          ),
                  ),
                  if (schedule.reminder.startsWith('at:'))
                    _TaskDateField(
                      '提醒时间',
                      schedule.reminderWallTime,
                      onChanged: readOnly
                          ? null
                          : (value) {
                              final picked = schedule.instant(value);
                              if (picked == null) {
                                ScaffoldMessenger.of(context).showSnackBar(
                                  const SnackBar(
                                    content: Text('此时区没有这个时刻，请重新选择。'),
                                  ),
                                );
                                return;
                              }
                              refresh(
                                () => schedule.reminder =
                                    'at:${picked.millisecondsSinceEpoch ~/ 1000}',
                              );
                            },
                    ),
                  if (schedule.values == null)
                    Text(
                      '请检查日期、结束时间和时区。',
                      style: TextStyle(
                        color: Theme.of(context).colorScheme.error,
                      ),
                    ),
                ],
              ],
            ),
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: Text(readOnly ? '完成' : '取消'),
          ),
          if (!readOnly)
            FilledButton(
              onPressed: schedule.values == null
                  ? null
                  : () {
                      if (title.trim().isEmpty) return;
                      Navigator.pop(context, {
                        'title': title.trim(),
                        'note': note.trim(),
                        'tag_ids': sqliteJson(selected.toList()..sort()),
                        ...schedule.values!,
                      });
                    },
              child: const Text('保存'),
            ),
        ],
      ),
    ),
  );
}

class _TaskDateField extends StatelessWidget {
  const _TaskDateField(
    this.label,
    this.value, {
    this.allDay = false,
    this.onChanged,
  });
  final String label, value;
  final bool allDay;
  final ValueChanged<String>? onChanged;

  @override
  Widget build(BuildContext context) => ListTile(
    contentPadding: EdgeInsets.zero,
    leading: const Icon(Icons.event_outlined),
    title: Text(label),
    subtitle: Text(value.replaceFirst('T', ' ')),
    onTap: onChanged == null
        ? null
        : () async {
            final current =
                DateTime.tryParse(value + (allDay ? 'T00:00Z' : 'Z')) ??
                DateTime.now();
            final date = await showDatePicker(
              context: context,
              initialDate: DateTime(
                current.year.clamp(1900, 2200),
                current.month,
                current.day,
              ),
              firstDate: DateTime(1900),
              lastDate: DateTime(2200, 12, 31),
            );
            if (date == null || !context.mounted) return;
            if (allDay) {
              onChanged!(dayString(date));
              return;
            }
            final time = await showTimePicker(
              context: context,
              initialTime: TimeOfDay(
                hour: current.hour,
                minute: current.minute,
              ),
            );
            if (time == null || !context.mounted) return;
            final wall = DateTime.utc(
              date.year,
              date.month,
              date.day,
              time.hour,
              time.minute,
            );
            onChanged!(wall.toIso8601String().substring(0, 16));
          },
  );
}

Future<Json?> editTag(BuildContext context, DatabaseRow? row) {
  var name = readText(row, 'name');
  var color = readText(row, 'color', 'blue');
  return showDialog<Json>(
    context: context,
    builder: (context) => StatefulBuilder(
      builder: (context, update) => AlertDialog(
        title: Text(row == null ? '新建标签' : '编辑标签'),
        content: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            TextFormField(
              initialValue: name,
              autofocus: true,
              decoration: const InputDecoration(labelText: '名称'),
              onChanged: (value) => name = value.trim(),
            ),
            DayChoice(
              '颜色',
              color,
              presetColors,
              (value) => update(() => color = value),
            ),
          ],
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () {
              if (name.isNotEmpty) {
                Navigator.pop(context, {'name': name, 'color': color});
              }
            },
            child: const Text('保存'),
          ),
        ],
      ),
    ),
  );
}

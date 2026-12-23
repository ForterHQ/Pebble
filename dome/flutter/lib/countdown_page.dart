import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

import 'day_planning.dart';
import 'day_membership.dart';
import 'day_repository.dart';
import 'day_widgets.dart';

class CountdownPage extends StatefulWidget {
  const CountdownPage({
    required this.database,
    this.groupId = '',
    this.userId = '',
    this.writable = true,
    this.groupPicker,
    this.overrides = const [],
    this.snapshot,
    this.membership,
    super.key,
  });
  final DatabaseClient database;
  final String groupId, userId;
  final bool writable;
  final Widget? groupPicker;
  final List<DatabaseRow> overrides;
  final List<DatabaseRow>? snapshot;
  final DayMembership? membership;

  @override
  State<CountdownPage> createState() => _CountdownPageState();
}

class _CountdownPageState extends State<CountdownPage> {
  late final DayRepository repo = DayRepository(widget.database);
  late final rows = repo.countdowns();
  late final Timer _clock;
  String filter = 'all', sort = 'near';

  @override
  void initState() {
    super.initState();
    _clock = Timer.periodic(const Duration(minutes: 1), (_) {
      if (mounted) setState(() {});
    });
  }

  @override
  void dispose() {
    _clock.cancel();
    super.dispose();
  }

  Future<void> _edit(DatabaseRow? row) async {
    var title = readText(row, 'title');
    var note = readText(row, 'note');
    var date = parseDay(readText(row, 'target_date')) ?? civil(DateTime.now());
    var category = readText(row, 'category', '生活');
    var color = readText(row, 'color', 'blue');
    var custom = !presetColors.containsKey(color);
    var calendar = readText(row, 'calendar_type', 'gregorian');
    var repeat = readText(row, 'repeat_rule', 'none');
    final owner = readText(row, 'owner_id', widget.userId) == widget.userId;
    final id = row?['id'] as String?;
    final override = widget.overrides
        .where((r) => r['kind'] == 'countdown' && r['record_id'] == id)
        .firstOrNull;
    var reminder = owner
        ? readText(row, 'reminder')
        : readText(override, 'rule');
    final readOnly =
        !widget.writable || readText(row, 'archived_at').isNotEmpty;
    final group = widget.groupId;
    final values = await showDialog<Json>(
      context: context,
      builder: (context) => StatefulBuilder(
        builder: (context, refresh) => AlertDialog(
          title: Text(
            readOnly
                ? '倒数日详情'
                : row == null
                ? '新建倒数日'
                : '编辑倒数日',
          ),
          content: SizedBox(
            width: 420,
            child: SingleChildScrollView(
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  TextFormField(
                    initialValue: title,
                    readOnly: readOnly,
                    decoration: const InputDecoration(labelText: '名称'),
                    onChanged: (value) => title = value,
                  ),
                  TextFormField(
                    initialValue: note,
                    readOnly: readOnly,
                    decoration: const InputDecoration(labelText: '备注'),
                    onChanged: (value) => note = value,
                  ),
                  DayChoice(
                    '历法',
                    calendar,
                    calendars,
                    readOnly
                        ? null
                        : (value) => refresh(() => calendar = value),
                  ),
                  ListTile(
                    title: Text('日期：${dayString(date)}'),
                    subtitle: calendar == 'lunar'
                        ? Text(lunarLabel(date))
                        : null,
                    trailing: const Icon(Icons.calendar_month),
                    contentPadding: EdgeInsets.zero,
                    onTap: readOnly
                        ? null
                        : () async {
                            final selected = await showDatePicker(
                              context: context,
                              initialDate: date,
                              firstDate: DateTime(1900),
                              lastDate: DateTime(2200, 12, 31),
                            );
                            if (selected != null && context.mounted) {
                              refresh(() => date = civil(selected));
                            }
                          },
                  ),
                  DayChoice(
                    '重复',
                    repeat,
                    repeats,
                    readOnly ? null : (value) => refresh(() => repeat = value),
                  ),
                  DayChoice(
                    '提醒',
                    reminder,
                    owner
                        ? countdownReminders
                        : {
                            ...countdownReminders,
                            '': '跟随事件默认',
                            'off': '本账号不提醒',
                          },
                    readOnly
                        ? null
                        : (value) => refresh(() => reminder = value),
                  ),
                  DayChoice(
                    '分类',
                    category,
                    const {
                      '生活': '生活',
                      '工作': '工作',
                      '学习': '学习',
                      '旅行': '旅行',
                      '纪念日': '纪念日',
                      '生日': '生日',
                      '其他': '其他',
                    },
                    readOnly
                        ? null
                        : (value) => refresh(() => category = value),
                  ),
                  DayChoice(
                    '颜色',
                    custom ? 'custom' : color,
                    {...presetColors, 'custom': '自定义'},
                    readOnly
                        ? null
                        : (value) => refresh(() {
                            custom = value == 'custom';
                            color = custom ? '#8855CC' : value;
                          }),
                  ),
                  if (custom)
                    TextFormField(
                      initialValue: color,
                      readOnly: readOnly,
                      decoration: const InputDecoration(labelText: '十六进制颜色'),
                      onChanged: (value) => refresh(() => color = value.trim()),
                    ),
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
                onPressed: !validColor(color)
                    ? null
                    : () {
                        if (title.trim().isEmpty) return;
                        Navigator.pop(context, <String, Object?>{
                          'title': title.trim(),
                          'note': note.trim(),
                          'target_date': dayString(date),
                          'category': category,
                          'color': color,
                          'calendar_type': calendar,
                          'repeat_rule': repeat,
                          if (owner) 'reminder': reminder,
                          if (row == null) 'group_id': group,
                        });
                      },
                child: const Text('保存'),
              ),
          ],
        ),
      ),
    );
    if (!mounted || values == null) return;
    await _run(() async {
      await repo.save('countdowns', id, values);
      if (!owner && id != null) {
        await repo.setReminder('countdown', id, reminder, override);
      }
    });
  }

  Future<void> _run(Future<void> Function() action) async {
    try {
      await action();
    } catch (error) {
      if (mounted) showDayError(context, error);
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(
      title: const Text('倒数日'),
      actions: [
        PopupMenuButton<String>(
          tooltip: '排序',
          icon: const Icon(Icons.sort),
          initialValue: sort,
          itemBuilder: (_) => const [
            PopupMenuItem(value: 'near', child: Text('最近')),
            PopupMenuItem(value: 'far', child: Text('最远')),
            PopupMenuItem(value: 'new', child: Text('最新创建')),
          ],
          onSelected: (value) => setState(() => sort = value),
        ),
      ],
    ),
    floatingActionButton: !widget.writable
        ? null
        : FloatingActionButton(
            onPressed: () => _edit(null),
            tooltip: '新建倒数日',
            child: const Icon(Icons.add),
          ),
    body: widget.snapshot != null
        ? _body(context, widget.snapshot!)
        : StreamBuilder(
            stream: rows,
            builder: (context, snapshot) {
              if (snapshot.hasError) {
                return Center(child: Text('${snapshot.error}'));
              }
              if (!snapshot.hasData) {
                return const Center(child: CircularProgressIndicator());
              }
              return _body(context, snapshot.data!);
            },
          ),
  );

  Widget _body(BuildContext context, List<DatabaseRow> rows) {
    final today = civil(DateTime.now());
    final items = <(DatabaseRow, DateTime?, int?)>[];
    for (final row in rows) {
      if (readText(row, 'group_id') != widget.groupId ||
          (readText(row, 'archived_at').isNotEmpty != (filter == 'archive'))) {
        continue;
      }
      final target = parseDay(readText(row, 'target_date'));
      final next = target == null
          ? null
          : nextOccurrence(
              target,
              today,
              readText(row, 'repeat_rule', 'none'),
              lunar: row['calendar_type'] == 'lunar',
            );
      final days = next?.difference(today).inDays;
      if (filter == 'future' && (days == null || days <= 0) ||
          filter == 'past' && (days == null || days >= 0) ||
          filter == 'today' && days != 0) {
        continue;
      }
      items.add((row, next, days));
    }
    items.sort((a, b) {
      final pinned = readText(
        b.$1,
        'pinned_at',
      ).compareTo(readText(a.$1, 'pinned_at'));
      if (pinned != 0) return pinned;
      final compared = sort == 'new'
          ? readText(b.$1, 'created').compareTo(readText(a.$1, 'created'))
          : (a.$3?.abs() ?? 999999).compareTo(b.$3?.abs() ?? 999999) *
                (sort == 'far' ? -1 : 1);
      return compared != 0
          ? compared
          : readText(a.$1, 'id').compareTo(readText(b.$1, 'id'));
    });
    return ListView(
      padding: const EdgeInsets.fromLTRB(16, 0, 16, 96),
      children: [
        if (widget.groupPicker != null)
          Align(alignment: Alignment.centerLeft, child: widget.groupPicker),
        SingleChildScrollView(
          scrollDirection: Axis.horizontal,
          child: Row(
            children: [
              for (final entry in const {
                'all': '全部',
                'future': '未来',
                'today': '今天',
                'past': '过去',
                'archive': '归档',
              }.entries)
                Padding(
                  padding: const EdgeInsets.only(right: 6),
                  child: ChoiceChip(
                    label: Text(entry.value),
                    selected: filter == entry.key,
                    onSelected: (_) => setState(() => filter = entry.key),
                  ),
                ),
            ],
          ),
        ),
        if (items.isEmpty)
          const Padding(
            padding: EdgeInsets.all(24),
            child: Center(child: Text('记录值得期待的日子')),
          ),
        for (final (row, next, days) in items) _card(row, next, days, today),
      ],
    );
  }

  Widget _card(DatabaseRow row, DateTime? next, int? days, DateTime today) {
    final id = readText(row, 'id');
    final pin = readText(row, 'pinned_at').isNotEmpty;
    final archived = readText(row, 'archived_at').isNotEmpty;
    final color = dayColor(
      readText(row, 'color'),
      Theme.of(context).colorScheme.primary,
    );
    final created = DateTime.tryParse(readText(row, 'created'));
    final elapsed = created == null
        ? null
        : today.difference(civil(created)).inDays.clamp(0, 999999);
    return Card(
      child: ListTile(
        leading: Icon(pin ? Icons.push_pin : Icons.star_outline, color: color),
        title: Text(readText(row, 'title')),
        subtitle: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(
              [
                readText(row, 'category'),
                if (next != null && row['calendar_type'] == 'lunar')
                  lunarLabel(next),
                next == null ? readText(row, 'target_date') : dayString(next),
                if (readText(row, 'repeat_rule', 'none') != 'none')
                  repeats[row['repeat_rule']] ?? '',
              ].join(' · '),
            ),
            if (days != null && elapsed != null && days >= 0)
              LinearProgressIndicator(
                value: days == 0 ? 1 : elapsed / (days + elapsed),
                color: color,
              ),
          ],
        ),
        trailing: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            if (days != null)
              Text(
                days == 0 ? '今天' : '${days < 0 ? '已过去' : '还有'} ${days.abs()} 天',
                style: TextStyle(color: color),
              ),
            if (widget.writable)
              PopupMenuButton<String>(
                tooltip: '倒数日操作',
                itemBuilder: (_) => [
                  if (!archived)
                    PopupMenuItem(
                      value: 'pin',
                      child: Text(pin ? '取消置顶' : '置顶'),
                    ),
                  PopupMenuItem(
                    value: 'archive',
                    child: Text(archived ? '恢复' : '归档'),
                  ),
                  const PopupMenuItem(value: 'delete', child: Text('删除')),
                ],
                onSelected: (value) async {
                  if (value == 'pin') {
                    final member = widget.membership;
                    if (!pin && member != null && !member.active) {
                      await showDayMembership(context, member);
                      return;
                    }
                    await _run(
                      () => repo.stamp('countdowns', id, 'pinned_at', !pin),
                    );
                  } else if (value == 'archive') {
                    await _run(
                      () => repo.stamp(
                        'countdowns',
                        id,
                        'archived_at',
                        !archived,
                      ),
                    );
                  } else if (await confirmDayAction(
                        context,
                        '删除倒数日？',
                        readText(row, 'title'),
                        '删除',
                      ) &&
                      mounted) {
                    await _run(() => repo.delete('countdowns', id));
                  }
                },
              ),
          ],
        ),
        onTap: () => _edit(row),
      ),
    );
  }
}

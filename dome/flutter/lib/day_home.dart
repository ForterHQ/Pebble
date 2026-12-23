import 'dart:async';
import 'dart:convert';

import 'package:material_ui/material_ui.dart';
import 'package:pebble_flutter/pebble_flutter.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'account_page.dart';
import 'countdown_page.dart';
import 'day_notifications.dart';
import 'day_membership.dart';
import 'day_planning.dart';
import 'day_repository.dart';
import 'day_widgets.dart';
import 'mobile_oauth.dart';
import 'server_address.dart';
import 'task_editor.dart';
import 'workspace_page.dart';
import 'group_invitations.dart';

class TodoPage extends StatefulWidget {
  const TodoPage({
    required this.pebble,
    required this.user,
    required this.oauth,
    this.editAddress,
    this.theme = ThemeMode.system,
    this.onTheme,
    super.key,
  });
  final Pebble pebble;
  final PebbleUser user;
  final MobileOAuth oauth;
  final VoidCallback? editAddress;
  final ThemeMode theme;
  final ValueChanged<ThemeMode>? onTheme;
  @override
  State<TodoPage> createState() => _TodoPageState();
}

class _TodoPageState extends State<TodoPage> with WidgetsBindingObserver {
  late final DayRepository repo = DayRepository(widget.pebble.database);
  final _watchers = <StreamSubscription<Object?>>[];
  List<DatabaseRow> _tasks = [],
      _tags = [],
      _groups = [],
      _invites = [],
      _overrides = [],
      _countdowns = [];
  int get _pendingInvites => _invites
      .where(
        (row) => row['invited_user_id'] == _uid && row['status'] == 'pending',
      )
      .length;
  DatabaseSyncStatus? _status;
  Object? _error;
  bool _ready = false;
  bool _alertsEnabled = true, _canNotify = false;
  final _alerts = DayAlerts.instance;
  final _membership = DayMembership();

  Timer? _scheduleTimer;
  String _group = '', _tab = 'tasks', _filter = 'active', _search = '';
  String? _tag;
  String get _uid => widget.user.id;
  DatabaseRow? get _workspace =>
      _groups.where((row) => row['id'] == _group).firstOrNull;
  bool get _writable =>
      _ready &&
      (_group.isEmpty ||
          _workspace != null && readText(_workspace, 'dissolved_at').isEmpty);

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _alerts.setUser(_uid);
    unawaited(_membership.restore(explicit: false));
    _alerts.route.addListener(_openAlert);
    unawaited(_init());
    unawaited(_loadNotifications());
  }

  Future<void> _init() async {
    try {
      await repo.initialize();
      if (!mounted) return;
      void watch<T>(Stream<T> stream, ValueChanged<T> change) {
        _watchers.add(
          stream.listen(
            (value) {
              if (mounted) {
                setState(() => change(value));
                _scheduleAlerts();
                _openAlert();
              }
            },
            onError: (Object error) {
              if (mounted) setState(() => _error = error);
            },
          ),
        );
      }

      watch(repo.tasks(), (rows) {
        _tasks = rows;
        _ready = true;
      });
      watch(repo.tags(), (rows) {
        _tags = rows;
        if (!rows.any((r) => r['id'] == _tag)) _tag = null;
      });
      watch(repo.groups(), (rows) {
        _groups = rows;
        if (_group.isNotEmpty && _workspace == null) _group = '';
      });
      watch(repo.invites(), (rows) => _invites = rows);
      watch(repo.overrides(), (rows) => _overrides = rows);
      watch(repo.countdowns(), (rows) => _countdowns = rows);
      watch(repo.database.syncStatuses(), (status) => _status = status);
    } catch (error) {
      if (mounted) setState(() => _error = error);
    }
  }

  Future<void> _loadNotifications() async {
    try {
      final enabled = await SharedPreferencesAsync().getBool(
        'withday-reminders',
      );
      if (mounted && enabled != null) setState(() => _alertsEnabled = enabled);
    } catch (_) {
      /* No preference store in widget tests. */
    }
    await _checkNotifications();
  }

  Future<void> _saveNotifications(bool enabled) async {
    try {
      await SharedPreferencesAsync().setBool('withday-reminders', enabled);
    } catch (_) {
      /* Unit test hosts have no preference store. */
    }
  }

  Future<void> _checkNotifications() async {
    try {
      final allowed = await _alerts.permission();
      if (mounted && allowed != _canNotify) {
        setState(() => _canNotify = allowed);
      }
      if (mounted) _scheduleAlerts();
    } catch (_) {
      /* The in-app check is not an OS permission grant. */
    }
  }

  void _scheduleAlerts() {
    if (!_ready || !_canNotify) return;
    _scheduleTimer?.cancel();
    _scheduleTimer = Timer(const Duration(milliseconds: 80), () {
      if (mounted) {
        _alerts.reconcile(
          _uid,
          _tasks,
          _countdowns,
          _overrides,
          _groups,
          _alertsEnabled,
        );
      }
    });
  }

  void _openAlert() {
    final route = _alerts.route.value;
    if (!mounted || !_ready || route == null) return;
    if (route.user != _uid) {
      _alerts.route.value = null;
      return;
    }
    final row = (route.kind == 'task' ? _tasks : _countdowns)
        .where((row) => row['id'] == route.record)
        .firstOrNull;
    if (row == null) return;
    _alerts.route.value = null;
    setState(() {
      _group = readText(row, 'group_id');
      _tab = route.kind == 'task' ? 'tasks' : 'countdowns';
    });
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      unawaited(
        showDialog<void>(
          context: context,
          builder: (context) => AlertDialog(
            title: Text(readText(row, 'title')),
            content: Text(
              [
                readText(
                  row,
                  route.kind == 'task' ? 'starts_at' : 'target_date',
                ),
                readText(row, 'note'),
              ].where((value) => value.isNotEmpty).join('\n'),
            ),
            actions: [
              TextButton(
                onPressed: () => Navigator.pop(context),
                child: const Text('完成'),
              ),
            ],
          ),
        ),
      );
    });
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) unawaited(_checkNotifications());
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _alerts.route.removeListener(_openAlert);
    _scheduleTimer?.cancel();
    _alerts.setUser(null);
    _membership.dispose();
    for (final sub in _watchers) {
      unawaited(sub.cancel());
    }
    super.dispose();
  }

  Future<void> _run(Future<void> Function() action) async {
    try {
      await action();
    } catch (error) {
      if (mounted) showDayError(context, error);
    }
  }

  Future<void> _task(DatabaseRow? row) async {
    final id = row?['id'] as String?;
    final group = _group;
    final ownerId = readText(row, 'owner_id');
    final owner = ownerId.isEmpty || ownerId == _uid;
    final override = _overrides
        .where((r) => r['record_id'] == id && r['kind'] == 'task')
        .firstOrNull;
    final values = await editTask(
      context,
      row,
      group.isEmpty ? _tags : [],
      readOnly: !_writable || readText(row, 'archived_at').isNotEmpty,
      owner: owner,
      personalReminder: readText(override, 'rule'),
    );
    if (!mounted || values == null) return;
    final personal = readText(values, 'reminder');
    if (!owner) values.remove('reminder');
    if (id == null) {
      values.addAll({
        'group_id': group,
        'status': 'open',
        'status_at': DateTime.now().toUtc().toIso8601String(),
      });
    } else if (group.isNotEmpty) {
      values.remove('tag_ids');
    }
    await _run(() async {
      await repo.save('todos', id, values);
      if (!owner && id != null) {
        await repo.setReminder('task', id, personal, override);
      }
    });
  }

  Future<void> _editTag(DatabaseRow? row) async {
    final values = await editTag(context, row);
    if (!mounted || values == null) return;
    await _run(() => repo.save('tags', row?['id'] as String?, values));
  }

  Future<void> _deleteTag(DatabaseRow row) async {
    if (await confirmDayAction(context, '删除标签？', '任务会保留，相关标签将从任务中移除。', '删除') &&
        mounted) {
      await _run(() => repo.deleteTag(readText(row, 'id')));
    }
  }

  Future<void> _showFailures() => _run(() async {
    final failures = await repo.database.syncFailures();
    if (!mounted) return;
    await showDialog<void>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('同步失败'),
        content: SingleChildScrollView(
          child: Text(
            failures.isEmpty
                ? '没有失败的事务'
                : const JsonEncoder.withIndent('  ').convert(
                    failures
                        .map(
                          (row) => {
                            'transaction': row['transaction'],
                            'error': row['error'],
                          },
                        )
                        .toList(),
                  ),
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('关闭'),
          ),
        ],
      ),
    );
  });

  Widget _picker() => WorkspacePicker(
    groups: _groups,
    groupId: _group,
    pebble: widget.pebble,
    repository: repo,
    uid: _uid,
    membership: _membership,
    onChange: (value) => setState(() {
      _group = value;
      _tag = null;
    }),
  );

  @override
  Widget build(BuildContext context) => Scaffold(
    body: switch (_tab) {
      'countdowns' => CountdownPage(
        database: repo.database,
        groupId: _group,
        userId: _uid,
        writable: _writable,
        groupPicker: _picker(),
        overrides: _overrides,
        snapshot: _countdowns,
        membership: _membership,
      ),
      'me' => _myPage(),
      _ => _tasksPage(),
    },
    bottomNavigationBar: NavigationBar(
      selectedIndex: ['tasks', 'countdowns', 'me'].indexOf(_tab),
      onDestinationSelected: (index) =>
          setState(() => _tab = ['tasks', 'countdowns', 'me'][index]),
      destinations: [
        NavigationDestination(
          icon: Icon(Icons.checklist),
          label: '清单',
          tooltip: '清单',
        ),
        NavigationDestination(
          icon: Icon(Icons.star_outline),
          label: '倒数日',
          tooltip: '倒数日',
        ),
        NavigationDestination(
          icon: Badge(
            isLabelVisible: _pendingInvites > 0,
            label: Text('$_pendingInvites'),
            child: const Icon(Icons.account_circle_outlined),
          ),
          label: '我的',
          tooltip: '我的',
        ),
      ],
    ),
  );

  Widget _myPage() => Scaffold(
    appBar: AppBar(title: const Text('我的')),
    body: ListView(
      padding: const EdgeInsets.all(12),
      children: [
        ListTile(
          leading: const CircleAvatar(child: Icon(Icons.person_outline)),
          title: Text(widget.user.name.isEmpty ? '个人账号' : widget.user.name),
          subtitle: SelectableText('ID：$_uid'),
          trailing: const Icon(Icons.chevron_right),
          onTap: () => Navigator.push<void>(
            context,
            MaterialPageRoute(
              builder: (_) =>
                  AccountPage(pebble: widget.pebble, oauth: widget.oauth),
            ),
          ),
        ),
        ListTile(
          leading: const Icon(Icons.qr_code),
          title: const Text('我的二维码'),
          onTap: () => Navigator.push<void>(
            context,
            MaterialPageRoute(builder: (_) => PersonalInviteCode(_uid)),
          ),
        ),
        ListTile(
          leading: const Icon(Icons.mail_outline),
          title: Text(_pendingInvites == 0 ? '分组邀请' : '分组邀请（$_pendingInvites）'),
          onTap: () => Navigator.push<void>(
            context,
            MaterialPageRoute(
              builder: (_) => InvitationInbox(
                repository: repo,
                users: widget.pebble.users,
                uid: _uid,
              ),
            ),
          ),
        ),
        ListTile(
          leading: const Icon(Icons.workspace_premium_outlined),
          title: const Text('会员订阅'),
          onTap: () => showDayMembership(context, _membership),
        ),
        if (widget.onTheme != null)
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 12),
            child: DayChoice('主题', widget.theme.name, const {
              'system': '跟随系统',
              'light': '浅色',
              'dark': '深色',
            }, (value) => widget.onTheme!(ThemeMode.values.byName(value))),
          ),
        SwitchListTile(
          title: const Text('任务与倒数日通知'),
          subtitle: const Text('本机提醒'),
          value: _alertsEnabled,
          onChanged: (value) {
            setState(() => _alertsEnabled = value);
            _scheduleAlerts();
            unawaited(_saveNotifications(value));
          },
        ),
        if (!_canNotify)
          ListTile(
            leading: const Icon(Icons.notifications_off_outlined),
            title: const Text('请求系统通知权限'),
            onTap: () => _run(() async {
              final allowed = await _alerts.request();
              if (!mounted) return;
              setState(() => _canNotify = allowed);
              _scheduleAlerts();
              if (!allowed) showDayError(context, '请在系统设置中允许本应用通知。');
            }),
          ),
        SwitchListTile(
          title: Text(
            _status?.enabled != true
                ? '同步已暂停'
                : _status?.connected == true
                ? '同步已连接'
                : '等待同步连接',
          ),
          subtitle: Text(
            '${_status?.queuedTransactions ?? 0} 笔待上传 · ${_status?.failedTransactions ?? 0} 笔失败',
          ),
          value: _status?.enabled ?? false,
          onChanged: _status == null
              ? null
              : (value) => _run(() => widget.pebble.setSyncEnabled(value)),
        ),
        ListTile(
          leading: const Icon(Icons.sync_problem),
          title: const Text('同步失败'),
          onTap: _showFailures,
        ),
        ListTile(
          leading: const Icon(Icons.logout),
          title: const Text('退出登录'),
          onTap: () => _run(widget.pebble.auth.logout),
        ),
      ],
    ),
  );

  Widget _tasksPage() {
    final all = _tasks
        .where((row) => readText(row, 'group_id') == _group)
        .toList();
    final tags = _group.isEmpty ? _tags : const <DatabaseRow>[];
    final query = _search.trim().toLowerCase();
    final active = all
        .where((row) => readText(row, 'archived_at').isEmpty)
        .toList();
    final done = active.where((row) => row['status'] == 'completed').length;
    final visible =
        all.where((row) {
          if (readText(row, 'archived_at').isNotEmpty !=
              (_filter == 'archive')) {
            return false;
          }
          final state = readText(row, 'status', 'open');
          if (_filter == 'active' &&
              (state == 'completed' || state == 'closed')) {
            return false;
          }
          if ((_filter == 'completed' || _filter == 'closed') &&
              state != _filter) {
            return false;
          }
          if (_tag != null && !tagIds(row['tag_ids']).contains(_tag)) {
            return false;
          }
          return query.isEmpty ||
              '${row['title']} ${row['note']}'.toLowerCase().contains(query);
        }).toList()..sort((a, b) {
          final pinned = readText(
            b,
            'pinned_at',
          ).compareTo(readText(a, 'pinned_at'));
          if (pinned != 0) return pinned;
          final created = readText(
            b,
            'created',
          ).compareTo(readText(a, 'created'));
          return created != 0
              ? created
              : readText(a, 'id').compareTo(readText(b, 'id'));
        });

    return Scaffold(
      appBar: AppBar(
        title: const Text('清单'),
        actions: [
          if (widget.editAddress case final VoidCallback edit)
            ServerAddressButton(onPressed: edit),
          IconButton(
            tooltip: '同步',
            icon: const Icon(Icons.sync),
            onPressed: _status?.enabled == true
                ? () => _run(repo.database.synchronize)
                : null,
          ),
        ],
      ),
      body: !_ready && _error == null
          ? const Center(child: CircularProgressIndicator())
          : ListView(
              padding: const EdgeInsets.fromLTRB(16, 0, 16, 24),
              children: [
                Align(alignment: Alignment.centerLeft, child: _picker()),
                if (_error != null) Text('$_error'),
                if (_workspace != null && !_writable)
                  const ListTile(
                    leading: Icon(Icons.lock_outline),
                    title: Text('此分组已解散，内容只读'),
                  ),
                Card(
                  color: Theme.of(context).colorScheme.primaryContainer,
                  child: Padding(
                    padding: const EdgeInsets.all(16),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text(
                          '你的进度',
                          style: Theme.of(context).textTheme.titleLarge,
                        ),
                        Text('已完成 $done 件 · 共 ${active.length} 件'),
                        const SizedBox(height: 10),
                        LinearProgressIndicator(
                          value: active.isEmpty ? 0 : done / active.length,
                        ),
                      ],
                    ),
                  ),
                ),
                const SizedBox(height: 12),
                TextField(
                  onChanged: (value) => setState(() => _search = value),
                  decoration: const InputDecoration(
                    prefixIcon: Icon(Icons.search),
                    hintText: '搜索任务或备注',
                  ),
                ),
                SingleChildScrollView(
                  scrollDirection: Axis.horizontal,
                  child: Row(
                    children: [
                      for (final entry in const {
                        'active': '待完成',
                        'all': '全部任务',
                        'completed': '已完成',
                        'closed': '已关闭',
                        'archive': '归档',
                      }.entries)
                        Padding(
                          padding: const EdgeInsets.only(right: 6),
                          child: ChoiceChip(
                            label: Text(entry.value),
                            selected: _filter == entry.key,
                            onSelected: (_) =>
                                setState(() => _filter = entry.key),
                          ),
                        ),
                    ],
                  ),
                ),
                Wrap(
                  spacing: 8,
                  crossAxisAlignment: WrapCrossAlignment.center,
                  children: [
                    if (_writable)
                      ActionChip(
                        avatar: const Icon(Icons.add),
                        label: const Text('添加待办'),
                        onPressed: () => _task(null),
                      ),
                    for (final tag in tags)
                      InputChip(
                        avatar: Icon(
                          Icons.circle,
                          color: dayColor(readText(tag, 'color'), Colors.grey),
                          size: 14,
                        ),
                        label: Text(readText(tag, 'name')),
                        selected: _tag == tag['id'],
                        onSelected: (_) => _editTag(tag),
                        onDeleted: () => _deleteTag(tag),
                      ),
                    if (_writable && _group.isEmpty)
                      ActionChip(
                        label: const Text('添加标签'),
                        onPressed: () => _editTag(null),
                      ),
                  ],
                ),
                if (tags.isNotEmpty)
                  DayChoice(
                    '筛选标签',
                    _tag ?? '',
                    {
                      '': '全部标签',
                      for (final tag in tags)
                        readText(tag, 'id'): readText(tag, 'name'),
                    },
                    (value) =>
                        setState(() => _tag = value.isEmpty ? null : value),
                  ),
                if (visible.isEmpty)
                  const Padding(
                    padding: EdgeInsets.all(24),
                    child: Center(child: Text('还没有待办')),
                  ),
                for (final row in visible) _taskCard(row, tags),
              ],
            ),
    );
  }

  Widget _taskCard(DatabaseRow row, List<DatabaseRow> tags) {
    final id = readText(row, 'id');
    final state = readText(row, 'status', 'open');
    final archive = readText(row, 'archived_at').isNotEmpty;
    final pinned = readText(row, 'pinned_at').isNotEmpty;
    final owner = readText(row, 'owner_id', _uid) == _uid;
    final linked = tags.where(
      (tag) => tagIds(row['tag_ids']).contains(tag['id']),
    );
    final next = <String, String>{...taskStates}..remove(state);
    return Card(
      child: ListTile(
        title: Text(
          readText(row, 'title'),
          style: TextStyle(
            decoration: state == 'completed'
                ? TextDecoration.lineThrough
                : null,
          ),
        ),
        subtitle: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(
              [
                if (pinned) '置顶',
                taskStates[state] ?? '待办',
                if (readText(row, 'starts_at').isNotEmpty)
                  readText(row, 'starts_at'),
                if (readText(row, 'note').isNotEmpty) readText(row, 'note'),
              ].join(' · '),
            ),
            if (linked.isNotEmpty)
              Wrap(
                spacing: 8,
                children: [
                  for (final tag in linked) Text(readText(tag, 'name')),
                ],
              ),
          ],
        ),
        leading: Checkbox(
          value: state == 'completed',
          onChanged: !_writable || archive
              ? null
              : (next) => _run(
                  () => repo.setState(id, next == true ? 'completed' : 'open'),
                ),
        ),
        trailing: !_writable
            ? null
            : PopupMenuButton<String>(
                tooltip: '任务操作',
                itemBuilder: (_) => [
                  if (!archive) ...[
                    for (final option in next.entries)
                      PopupMenuItem(
                        value: option.key,
                        child: Text('设为${option.value}'),
                      ),
                    PopupMenuItem(
                      value: 'pin',
                      child: Text(pinned ? '取消置顶' : '置顶'),
                    ),
                  ],
                  PopupMenuItem(
                    value: 'archive',
                    child: Text(archive ? '恢复任务' : '归档任务'),
                  ),
                  if (owner)
                    const PopupMenuItem(value: 'delete', child: Text('删除任务')),
                ],
                onSelected: (value) async {
                  if (value == 'delete' && owner) {
                    if (await confirmDayAction(
                          context,
                          '删除任务？',
                          readText(row, 'title'),
                          '删除',
                        ) &&
                        mounted) {
                      await _run(() => repo.delete('todos', id));
                    }
                  } else if (value == 'archive') {
                    await _run(
                      () => repo.stamp('todos', id, 'archived_at', !archive),
                    );
                  } else if (value == 'pin') {
                    await _run(
                      () => repo.stamp('todos', id, 'pinned_at', !pinned),
                    );
                  } else {
                    await _run(() => repo.setState(id, value));
                  }
                },
              ),
        onTap: () => _task(row),
      ),
    );
  }
}

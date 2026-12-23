import 'package:material_ui/material_ui.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

import 'day_planning.dart';
import 'day_membership.dart';
import 'day_repository.dart';
import 'day_widgets.dart';
import 'group_invitations.dart';

class WorkspacePicker extends StatelessWidget {
  const WorkspacePicker({
    required this.groups,
    required this.groupId,
    required this.pebble,
    required this.repository,
    required this.uid,
    required this.onChange,
    required this.membership,
    super.key,
  });
  final List<DatabaseRow> groups;
  final String groupId, uid;
  final Pebble pebble;
  final DayRepository repository;
  final ValueChanged<String> onChange;
  final DayMembership membership;

  @override
  Widget build(BuildContext context) {
    final selected = groups.where((row) => row['id'] == groupId).firstOrNull;
    return PopupMenuButton<String>(
      tooltip: '切换分组',
      onSelected: (next) async {
        if (next != '@manage') {
          onChange(next);
          return;
        }
        final selection = await Navigator.push<String>(
          context,
          MaterialPageRoute(
            builder: (_) => WorkspacePage(
              repository: repository,
              pebble: pebble,
              uid: uid,
              membership: membership,
            ),
          ),
        );
        if (context.mounted && selection != null) onChange(selection);
      },
      itemBuilder: (_) => [
        const PopupMenuItem(value: '', child: Text('个人空间')),
        for (final group in groups)
          PopupMenuItem(
            value: readText(group, 'id'),
            child: Text(
              '${readText(group, 'name')}${readText(group, 'dissolved_at').isEmpty ? '' : '（已解散）'}',
            ),
          ),
        const PopupMenuDivider(),
        const PopupMenuItem(value: '@manage', child: Text('管理分组')),
      ],
      child: Padding(
        padding: const EdgeInsets.all(10),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            const Icon(Icons.groups_outlined),
            const SizedBox(width: 6),
            Flexible(
              child: Text(
                readText(selected, 'name', '个人空间'),
                overflow: TextOverflow.ellipsis,
              ),
            ),
            const Icon(Icons.arrow_drop_down),
          ],
        ),
      ),
    );
  }
}

class WorkspacePage extends StatefulWidget {
  const WorkspacePage({
    required this.repository,
    required this.pebble,
    required this.uid,
    required this.membership,
    super.key,
  });
  final DayRepository repository;
  final Pebble pebble;
  final String uid;
  final DayMembership membership;

  @override
  State<WorkspacePage> createState() => _WorkspacePageState();
}

class _WorkspacePageState extends State<WorkspacePage> {
  late final _groups = widget.repository.groups();
  late final _invites = widget.repository.invites();

  Future<void> _run(Future<void> Function() action) async {
    try {
      await action();
    } catch (error) {
      if (mounted) showDayError(context, error);
    }
  }

  Future<void> _edit(DatabaseRow? group) async {
    var name = readText(group, 'name');
    var detail = readText(group, 'detail');
    final values = await showDialog<Json>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(group == null ? '新建分组' : '编辑分组'),
        content: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            TextFormField(
              initialValue: name,
              maxLength: 80,
              decoration: const InputDecoration(labelText: '名称'),
              onChanged: (text) => name = text.trim(),
            ),
            TextFormField(
              initialValue: detail,
              maxLength: 2000,
              decoration: const InputDecoration(labelText: '说明'),
              onChanged: (text) => detail = text.trim(),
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
                Navigator.pop(context, {'name': name, 'detail': detail});
              }
            },
            child: const Text('保存'),
          ),
        ],
      ),
    );
    if (values != null && mounted) {
      await _run(
        () => widget.repository.save(
          'withday_groups',
          group?['id'] as String?,
          values,
        ),
      );
    }
  }

  Future<void> _invite(
    DatabaseRow group,
    List<DatabaseRow> active, {
    bool scan = false,
  }) async {
    if (!widget.membership.active && active.isNotEmpty) {
      await showDayMembership(context, widget.membership);
      return;
    }
    String? input;
    if (scan) {
      input = await Navigator.push<String>(
        context,
        MaterialPageRoute(builder: (_) => const InviteScannerPage()),
      );
    } else {
      var userId = '';
      input = await showDialog<String>(
        context: context,
        builder: (context) => AlertDialog(
          title: const Text('邀请成员'),
          content: TextField(
            autocorrect: false,
            decoration: const InputDecoration(labelText: '对方的用户 ID'),
            onChanged: (text) => userId = text.trim(),
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(context),
              child: const Text('取消'),
            ),
            FilledButton(
              onPressed: () {
                if (userId.isNotEmpty) Navigator.pop(context, userId);
              },
              child: const Text('查找用户'),
            ),
          ],
        ),
      );
    }
    if (input == null || !mounted) return;
    final uid = input;
    await _run(() async {
      if (uid == widget.uid) throw StateError('不能邀请自己。');
      if (active.any((invite) => invite['invited_user_id'] == uid)) {
        throw StateError('该用户已在分组中，或已有待确认的邀请。');
      }
      final profile = await widget.pebble.users.get(uid);
      if (!mounted) return;
      if (profile == null) throw StateError('未找到该用户。');
      final name = profile.name.isEmpty ? profile.id : profile.name;
      if (await confirmDayAction(
            context,
            '邀请 $name 加入分组？',
            '对方同意后，才会同步分组和组内内容。',
            '发送邀请',
          ) &&
          mounted) {
        await widget.repository.invite(group, profile.id);
      }
    });
  }

  Future<void> _confirm(
    String title,
    String detail,
    Future<void> Function() action,
  ) async {
    if (await confirmDayAction(context, title, detail, '确认') && mounted) {
      await _run(action);
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('分组管理')),
    floatingActionButton: FloatingActionButton.extended(
      onPressed: () async {
        final rows = await widget.repository.groups().first;
        if (!context.mounted) return;
        if (!widget.membership.active &&
            rows.any(
              (group) => readText(group, 'owner_id', widget.uid) == widget.uid,
            )) {
          await showDayMembership(context, widget.membership);
        } else {
          await _edit(null);
        }
      },
      icon: const Icon(Icons.add),
      label: const Text('新建分组'),
    ),
    body: StreamBuilder(
      stream: _groups,
      builder: (context, groups) => StreamBuilder(
        stream: _invites,
        builder: (context, invites) {
          if (groups.hasError || invites.hasError) {
            return Center(child: Text('${groups.error ?? invites.error}'));
          }
          return ListView(
            padding: const EdgeInsets.fromLTRB(12, 8, 12, 92),
            children: [
              ListTile(
                title: const Text('个人空间'),
                subtitle: const Text('只自己可见'),
                onTap: () => Navigator.pop(context, ''),
              ),
              for (final g in groups.data ?? const <DatabaseRow>[])
                _group(g, invites.data ?? const []),
            ],
          );
        },
      ),
    ),
  );

  Widget _group(DatabaseRow group, List<DatabaseRow> allInvites) {
    final id = readText(group, 'id');
    final owner = readText(group, 'owner_id');
    final own = owner == widget.uid;
    final dissolved = readText(group, 'dissolved_at').isNotEmpty;
    final members = allInvites
        .where((m) => m['group_id'] == id && m['status'] == 'accepted')
        .toList();
    final pending = allInvites
        .where((m) => m['group_id'] == id && m['status'] == 'pending')
        .toList();
    final mine = members
        .where((m) => m['invited_user_id'] == widget.uid)
        .firstOrNull;
    return Card(
      child: ExpansionTile(
        title: Text(readText(group, 'name')),
        subtitle: Text(dissolved ? '已解散 · 只读' : '${members.length + 1} 位成员'),
        children: [
          if (readText(group, 'detail').isNotEmpty)
            ListTile(subtitle: Text(readText(group, 'detail'))),
          ListTile(
            title: const Text('进入该分组'),
            trailing: const Icon(Icons.chevron_right),
            onTap: () => Navigator.pop(context, id),
          ),
          if (owner.isNotEmpty) _member(owner, '创建者', null),
          for (final member in members)
            _member(
              readText(member, 'invited_user_id'),
              '成员',
              own
                  ? () => _confirm(
                      '移除此成员？',
                      '对方将失去对组内内容的访问权。',
                      () => widget.repository.respond(
                        readText(member, 'id'),
                        'revoked',
                      ),
                    )
                  : null,
            ),
          if (own && !dissolved)
            ListTile(
              leading: const Icon(Icons.person_add),
              title: const Text('按用户 ID 邀请'),
              onTap: () => _invite(group, [...members, ...pending]),
            ),
          if (own && !dissolved)
            ListTile(
              leading: const Icon(Icons.qr_code_scanner),
              title: const Text('扫描对方的二维码'),
              onTap: () => _invite(group, [...members, ...pending], scan: true),
            ),
          if (own)
            for (final invite in pending)
              _member(
                readText(invite, 'invited_user_id'),
                '等待对方同意',
                () => _run(
                  () => widget.repository.respond(
                    readText(invite, 'id'),
                    'cancelled',
                  ),
                ),
                action: '撤回',
              ),
          if (own && !dissolved)
            ListTile(title: const Text('编辑分组'), onTap: () => _edit(group)),
          if (own && !dissolved)
            ListTile(
              title: const Text('解散分组'),
              onTap: () => _confirm(
                '解散分组？',
                '解散后该分组将变为只读。',
                () => widget.repository.stamp(
                  'withday_groups',
                  id,
                  'dissolved_at',
                  true,
                ),
              ),
            ),
          if (own && dissolved)
            ListTile(
              title: const Text('恢复分组'),
              onTap: () => _run(
                () => widget.repository.stamp(
                  'withday_groups',
                  id,
                  'dissolved_at',
                  false,
                ),
              ),
            ),
          if (own && dissolved)
            ListTile(
              title: const Text('永久删除分组'),
              onTap: () => _confirm(
                '永久删除分组？',
                '组内任务和倒数日也将删除。',
                () => widget.repository.delete('withday_groups', id),
              ),
            ),
          if (!own && mine != null)
            ListTile(
              title: const Text('退出分组'),
              onTap: () => _confirm(
                '退出分组？',
                '退出后将失去对组内内容的访问权。',
                () => widget.repository.respond(readText(mine, 'id'), 'left'),
              ),
            ),
        ],
      ),
    );
  }

  Widget _member(
    String id,
    String role,
    VoidCallback? remove, {
    String action = '移除',
  }) => _WorkspaceMember(
    key: ValueKey((id, role)),
    id: id,
    role: role,
    users: widget.pebble.users,
    remove: remove,
    action: action,
  );
}

class _WorkspaceMember extends StatefulWidget {
  const _WorkspaceMember({
    required this.id,
    required this.role,
    required this.users,
    this.remove,
    required this.action,
    super.key,
  });
  final String id, role, action;
  final UsersClient users;
  final VoidCallback? remove;
  @override
  State<_WorkspaceMember> createState() => _WorkspaceMemberState();
}

class _WorkspaceMemberState extends State<_WorkspaceMember> {
  late final _profile = widget.users.get(widget.id);
  @override
  Widget build(BuildContext context) => FutureBuilder(
    future: _profile,
    builder: (context, data) => ListTile(
      leading: const Icon(Icons.person_outline),
      title: Text(
        data.data?.name.isNotEmpty == true ? data.data!.name : widget.id,
      ),
      subtitle: Text(widget.role),
      trailing: widget.remove == null
          ? null
          : TextButton(onPressed: widget.remove, child: Text(widget.action)),
    ),
  );
}

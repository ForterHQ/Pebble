import 'package:material_ui/material_ui.dart';
import 'package:mobile_scanner/mobile_scanner.dart';
import 'package:pebble_flutter/pebble_flutter.dart';
import 'package:qr_flutter/qr_flutter.dart';

import 'day_planning.dart';
import 'day_repository.dart';

const inviteCodePrefix = 'withday:invite:v1:';
final _userIdPattern = RegExp(r'^[A-Za-z0-9_-]{1,80}$');

String? inviteUserFromCode(String code) {
  if (!code.startsWith(inviteCodePrefix)) return null;
  final id = code.substring(inviteCodePrefix.length);
  final match = _userIdPattern.firstMatch(id);
  return match?.end == id.length ? id : null;
}

class PersonalInviteCode extends StatelessWidget {
  const PersonalInviteCode(this.uid, {super.key});
  final String uid;

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('我的二维码')),
    body: Center(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(24),
        child: Column(
          children: [
            Semantics(
              label: '个人邀请二维码',
              child: QrImageView(
                data: '$inviteCodePrefix$uid',
                size: 252,
                padding: const EdgeInsets.all(20),
                backgroundColor: Colors.white,
              ),
            ),
            const SizedBox(height: 20),
            const Text(
              '请对方在分组管理中扫码。只有你同意邀请后才会加入分组。',
              textAlign: TextAlign.center,
            ),
            const SizedBox(height: 12),
            SelectableText(uid),
          ],
        ),
      ),
    ),
  );
}

class InviteScannerPage extends StatefulWidget {
  const InviteScannerPage({super.key});

  @override
  State<InviteScannerPage> createState() => _InviteScannerPageState();
}

class _InviteScannerPageState extends State<InviteScannerPage> {
  final _controller = MobileScannerController(formats: [BarcodeFormat.qrCode]);
  bool _finished = false;
  bool _invalid = false;

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('扫描用户二维码')),
    body: Column(
      children: [
        Expanded(
          child: MobileScanner(
            controller: _controller,
            onDetect: (capture) {
              if (_finished || !mounted) return;
              for (final barcode in capture.barcodes) {
                final user = inviteUserFromCode(barcode.rawValue ?? '');
                if (user == null) continue;
                _finished = true;
                Navigator.pop(context, user);
                return;
              }
              if (!_invalid) setState(() => _invalid = true);
            },
            errorBuilder: (_, _) => const Center(
              child: Padding(
                padding: EdgeInsets.all(24),
                child: Text('相机不可用。请在系统设置中允许相机访问，或返回输入用户 ID。'),
              ),
            ),
          ),
        ),
        SafeArea(
          top: false,
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Text(
              _invalid ? '这不是 WithDay 用户二维码。' : '将对方的 WithDay 二维码放入画面',
            ),
          ),
        ),
      ],
    ),
  );
}

class InvitationInbox extends StatefulWidget {
  const InvitationInbox({
    required this.repository,
    required this.users,
    required this.uid,
    super.key,
  });
  final DayRepository repository;
  final UsersClient users;
  final String uid;

  @override
  State<InvitationInbox> createState() => _InvitationInboxState();
}

class _InvitationInboxState extends State<InvitationInbox> {
  late final _invites = widget.repository.invites();
  late final _sync = widget.repository.database.syncStatuses();
  final _senders = <String, Future<UserProfile?>>{};
  bool _busy = false;
  String? _message;
  Object? _error;

  Future<UserProfile?> _sender(String id) => _senders.putIfAbsent(id, () async {
    try {
      return id.isEmpty ? null : await widget.users.get(id);
    } catch (_) {
      return null;
    }
  });

  Future<void> _reply(DatabaseRow item, bool accept) async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _message = null;
      _error = null;
    });
    try {
      await widget.repository.respond(
        readText(item, 'id'),
        accept ? 'accepted' : 'declined',
      );
      if (mounted) {
        setState(
          () => _message = accept ? '已提交同意。同步成功后，分组会自动出现在列表里。' : '已提交拒绝，等待同步。',
        );
      }
    } catch (error) {
      if (mounted) setState(() => _error = error);
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('分组邀请')),
    body: StreamBuilder(
      stream: _invites,
      builder: (context, data) {
        final items = (data.data ?? []).where(
          (row) =>
              row['invited_user_id'] == widget.uid &&
              row['status'] == 'pending',
        );
        return ListView(
          padding: const EdgeInsets.all(16),
          children: [
            if (_error != null || data.hasError)
              Text('操作失败：${_error ?? data.error}'),
            StreamBuilder(
              stream: _sync,
              builder: (_, sync) => (sync.data?.failedTransactions ?? 0) > 0
                  ? const Text('有同步失败的更改，请在「我的」中检查同步状态。')
                  : const SizedBox.shrink(),
            ),
            if (_message != null) Text(_message!),
            if (!data.hasData && !data.hasError)
              const Center(child: CircularProgressIndicator())
            else if (items.isEmpty)
              const ListTile(title: Text('暂无待处理邀请')),
            for (final item in items)
              Card(
                child: Padding(
                  padding: const EdgeInsets.all(16),
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        readText(item, 'group_name'),
                        style: Theme.of(context).textTheme.titleMedium,
                      ),
                      FutureBuilder(
                        future: _sender(readText(item, 'inviter_id')),
                        builder: (_, profile) {
                          final name = profile.data?.name;
                          final sender = name == null || name.isEmpty
                              ? readText(item, 'inviter_id')
                              : name;
                          return Text('$sender 邀请你加入分组。');
                        },
                      ),
                      const SizedBox(height: 12),
                      Row(
                        mainAxisAlignment: MainAxisAlignment.end,
                        children: [
                          OutlinedButton(
                            onPressed: _busy ? null : () => _reply(item, false),
                            child: const Text('拒绝'),
                          ),
                          const SizedBox(width: 8),
                          FilledButton(
                            onPressed: _busy ? null : () => _reply(item, true),
                            child: const Text('同意加入'),
                          ),
                        ],
                      ),
                    ],
                  ),
                ),
              ),
          ],
        );
      },
    ),
  );
}

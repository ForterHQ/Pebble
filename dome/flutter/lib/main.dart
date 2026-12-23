import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:app_links/app_links.dart';
import 'package:flutter/foundation.dart';
import 'package:material_ui/material_ui.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

import 'account_page.dart';
import 'mobile_oauth.dart';
import 'server_address.dart';
import 'sign_in_page.dart';

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  const endpoint = String.fromEnvironment('PEBBLE_URL');
  const production = bool.fromEnvironment('PEBBLE_PRODUCTION');
  const editable = kDebugMode && !production;
  runApp(
    PebbleDemo(
      defaultAddress: endpoint.isEmpty && editable
          ? 'http://${Platform.isAndroid ? '10.0.2.2' : '127.0.0.1'}:8090'
          : endpoint,
      environment: production
          ? PebbleEnvironment.production
          : PebbleEnvironment.development,
      addressStore: editable ? const ServerAddressStore() : null,
    ),
  );
}

final Json _schema = {
  'tables': [
    for (final (table, columns) in [
      (
        'todos',
        ['title', 'note', 'status', 'completed_at', 'created', 'tag_ids'],
      ),
      ('tags', ['name', 'color']),
    ])
      {
        'name': table,
        'ignore_empty_update': true,
        'columns': [
          for (final column in columns) {'name': column, 'type': 'text'},
        ],
      },
  ],
};

class PebbleDemo extends StatefulWidget {
  const PebbleDemo({
    required this.defaultAddress,
    this.environment = PebbleEnvironment.development,
    this.addressStore,
    this.openClient = Pebble.new,
    super.key,
  });

  final String defaultAddress;
  final PebbleEnvironment environment;
  final ServerAddressStore? addressStore;
  final Pebble Function(PebbleOptions) openClient;

  @override
  State<PebbleDemo> createState() => _PebbleDemoState();
}

class _DemoConnection {
  _DemoConnection(this.pebble)
    : restore = pebble.auth.restoreSession(),
      events = pebble.auth.events,
      oauth = MobileOAuth(pebble.auth);

  final Pebble pebble;
  final Future<PebbleUser?> restore;
  final Stream<PebbleUser?> events;
  final MobileOAuth oauth;
}

class _PebbleDemoState extends State<PebbleDemo> with WidgetsBindingObserver {
  _DemoConnection? _connection;
  String? _configurationError;
  String? _notice;
  bool _opening = true;
  bool _started = false;
  Uri? _initialLink;
  bool _editing = false;
  bool _foreground = true;
  StreamSubscription<Uri>? _links;
  final _messenger = GlobalKey<ScaffoldMessengerState>();

  bool get _editable =>
      widget.addressStore != null &&
      widget.environment == PebbleEnvironment.development;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    final lifecycle = WidgetsBinding.instance.lifecycleState;
    _foreground = lifecycle == null || lifecycle == AppLifecycleState.resumed;
    if (MobileOAuth.enableApple || MobileOAuth.googleCallback.isNotEmpty) {
      _links = AppLinks().uriLinkStream.listen(_resumeOAuth);
    }
    unawaited(_openInitialAddress());
  }

  Future<void> _openInitialAddress() async {
    var input = widget.defaultAddress;
    var unreadable = false;
    if (_editable) {
      try {
        final saved = await widget.addressStore!.read();
        if (saved != null) {
          input = parseServerAddress(saved, allowHttp: true).toString();
        }
      } on Exception {
        unreadable = true;
      }
    }
    if (!mounted) return;
    if (unreadable) _notice = '无法读取保存的服务器地址，已使用默认配置。';
    try {
      _open(parseServerAddress(input, allowHttp: _editable));
    } on FormatException catch (error) {
      setState(() {
        _configurationError = error.message;
        _opening = false;
      });
    }
  }

  void _open(Uri address) {
    final connection = _DemoConnection(
      widget.openClient(
        PebbleOptions(
          baseUrl: address,
          environment: widget.environment,
          allowInsecureDevelopment: _editable,
          languages: WidgetsBinding.instance.platformDispatcher.locales
              .map((locale) => locale.toLanguageTag())
              .toList(),
        ),
      ),
    );
    setState(() {
      _connection = connection;
      _configurationError = null;
      _opening = false;
    });
    if (_foreground) unawaited(connection.pebble.realtime.start());
    _started = true;
    final initialLink = _initialLink;
    _initialLink = null;
    if (initialLink != null) unawaited(_resumeOAuth(initialLink));
  }

  Future<void> _editAddress(BuildContext context) async {
    if (_editing || !_editable) return;
    _editing = true;
    try {
      final previous = _connection;
      final current = previous?.pebble.options.baseUrl;
      final address = await showDialog<Uri>(
        context: context,
        barrierDismissible: false,
        builder: (context) => ServerAddressDialog(
          current: current?.toString() ?? widget.defaultAddress,
          defaultAddress: widget.defaultAddress,
          store: widget.addressStore!,
        ),
      );
      if (!mounted || address == null || address == current) return;
      setState(() {
        _connection = null;
        _opening = true;
        _notice = null;
        _initialLink = null;
      });
      _messenger.currentState?.clearSnackBars();
      try {
        await previous?.pebble.close(discardPendingOAuth: true);
      } on Exception {
        _notice = '旧服务器连接关闭时发生异常。';
      }
      if (mounted) _open(address);
    } finally {
      _editing = false;
    }
  }

  Future<void> _resumeOAuth(Uri link) async {
    final connection = _connection;
    if (connection == null) {
      if (!_started && _opening) _initialLink = link;
      return;
    }
    try {
      await connection.restore;
      if (mounted && identical(_connection, connection)) {
        await connection.oauth.resume(link);
      }
    } catch (_) {
      if (mounted && identical(_connection, connection)) {
        _messenger.currentState?.showSnackBar(
          const SnackBar(content: Text('第三方授权未完成，请重试。')),
        );
      }
    }
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    _foreground = state == AppLifecycleState.resumed;
    if (_connection case final _DemoConnection connection) {
      unawaited(
        _foreground
            ? connection.pebble.realtime.start()
            : connection.pebble.realtime.stop(),
      );
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    unawaited(_links?.cancel());
    unawaited(_connection?.pebble.close());
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => MaterialApp(
    scaffoldMessengerKey: _messenger,
    title: 'Pebble 待办',
    theme: ThemeData(colorSchemeSeed: const Color(0xff226850)),
    home: Builder(builder: _buildHome),
  );

  Widget _buildHome(BuildContext context) {
    final connection = _connection;
    final editAddress = _editable ? () => _editAddress(context) : null;
    if (connection == null) {
      return Scaffold(
        appBar: AppBar(
          title: const Text('Pebble 待办'),
          actions: [
            if (!_opening && editAddress != null)
              ServerAddressButton(onPressed: editAddress),
          ],
        ),
        body: Center(
          child: _opening
              ? const CircularProgressIndicator()
              : Padding(
                  padding: const EdgeInsets.all(24),
                  child: Text(_configurationError ?? '无法打开服务器连接。'),
                ),
        ),
      );
    }
    return FutureBuilder(
      key: ObjectKey(connection),
      future: connection.restore,
      builder: (context, restore) =>
          restore.connectionState != ConnectionState.done
          ? const Scaffold(body: Center(child: CircularProgressIndicator()))
          : StreamBuilder(
              stream: connection.events,
              initialData: connection.pebble.auth.currentUser,
              builder: (context, auth) => switch (auth.data) {
                final PebbleUser user => TodoPage(
                  key: ValueKey(user.principal),
                  pebble: connection.pebble,
                  user: user,
                  oauth: connection.oauth,
                  editAddress: editAddress,
                ),
                null => SignInPage(
                  auth: connection.pebble.auth,
                  oauth: connection.oauth,
                  editAddress: editAddress,
                  notice: restore.hasError ? '无法恢复上次会话，请重新登录。' : _notice,
                ),
              },
            ),
    );
  }
}

class TodoPage extends StatefulWidget {
  const TodoPage({
    required this.pebble,
    required this.user,
    required this.oauth,
    this.editAddress,
    super.key,
  });
  final Pebble pebble;
  final PebbleUser user;
  final MobileOAuth oauth;
  final VoidCallback? editAddress;

  @override
  State<TodoPage> createState() => _TodoPageState();
}

class _TodoPageState extends State<TodoPage> {
  late final Future<void> _initialize;
  late final Stream<List<DatabaseRow>> _todos;
  late final Stream<List<DatabaseRow>> _tags;
  late final Stream<DatabaseSyncStatus> _status;

  Pebble get pebble => widget.pebble;

  @override
  void initState() {
    super.initState();
    _initialize = _setup();
    _todos = pebble.database.watch(
      const DatabaseSql('SELECT * FROM todos ORDER BY created DESC, id'),
    );
    _tags = pebble.database.watch(
      const DatabaseSql('SELECT * FROM tags ORDER BY name, id'),
    );
    _status = pebble.database.syncStatuses();
  }

  Future<void> _setup() async {
    await pebble.database.replaceSchema(_schema);
  }

  Future<void> _run(Future<void> Function() operation) async {
    try {
      await operation();
    } catch (error) {
      if (mounted) {
        ScaffoldMessenger.of(context)
            .showSnackBar(SnackBar(content: Text(error.toString())));
      }
    }
  }

  Future<void> _editTodo(DatabaseRow? row, List<DatabaseRow> tags) async {
    final initialTitle = row?['title'] as String? ?? '';
    final initialNote = row?['note'] as String? ?? '';
    var title = initialTitle;
    var note = initialNote;
    final selected = _tagIds(row?['tag_ids']).toSet();
    final values = await showDialog<Json>(
      context: context,
      builder: (context) => StatefulBuilder(
        builder: (context, setState) => AlertDialog(
          title: Text(row == null ? '新建待办' : '编辑待办'),
          content: SingleChildScrollView(
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                TextFormField(
                  initialValue: initialTitle,
                  onChanged: (value) => title = value,
                  decoration: const InputDecoration(labelText: '标题'),
                ),
                TextFormField(
                  initialValue: initialNote,
                  onChanged: (value) => note = value,
                  decoration: const InputDecoration(labelText: '备注'),
                ),
                Wrap(
                  spacing: 8,
                  children: [
                    for (final tag in tags)
                      FilterChip(
                        label: Text('${tag['name']}'),
                        selected: selected.contains(tag['id']),
                        onSelected: (checked) => setState(() {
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
              ],
            ),
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(context),
              child: const Text('取消'),
            ),
            FilledButton(
              onPressed: () {
                final trimmedTitle = title.trim();
                if (trimmedTitle.isEmpty) return;
                Navigator.pop(context, {
                  'title': trimmedTitle,
                  'note': note.trim(),
                  'tag_ids': sqliteJson(selected.toList()..sort()),
                  if (row == null) 'status': 'open',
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
      await pebble.database.execute(
        row == null
            ? DatabaseMutation.create('todos', values: values)
            : DatabaseMutation.update('todos', row['id'] as String, values),
      );
    });
  }

  Future<void> _addTag() async {
    var draftName = '';
    final name = await showDialog<String>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('新建标签'),
        content: TextField(
          decoration: const InputDecoration(labelText: '名称'),
          autofocus: true,
          onChanged: (value) => draftName = value.trim(),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () {
              if (draftName.isNotEmpty) {
                Navigator.pop(context, draftName);
              }
            },
            child: const Text('保存'),
          ),
        ],
      ),
    );
    if (!mounted || name == null) return;
    await _run(() async {
      await pebble.database.execute(
        DatabaseMutation.create(
          'tags',
          values: {'name': name, 'color': 'blue'},
        ),
      );
    });
  }

  Future<void> _showFailures() => _run(() async {
    final failures = await pebble.database.syncFailures();
    if (!mounted) return;
    await showDialog<void>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('同步失败'),
        content: Text(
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
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('关闭'),
          ),
        ],
      ),
    );
  });

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(
      title: const Text('待办'),
      actions: [
        if (widget.editAddress case final VoidCallback edit)
          ServerAddressButton(onPressed: edit),
        PopupMenuButton<String>(
          tooltip: widget.user.name.isEmpty ? '账号' : widget.user.name,
          onSelected: (entry) {
            if (entry == 'failures') unawaited(_showFailures());
            if (entry == 'logout') unawaited(_run(pebble.auth.logout));
            if (entry == 'profile') {
              unawaited(
                Navigator.push<void>(
                  context,
                  MaterialPageRoute(
                    builder: (_) =>
                        AccountPage(pebble: pebble, oauth: widget.oauth),
                  ),
                ),
              );
            }
          },
          itemBuilder: (_) => const [
            PopupMenuItem(value: 'profile', child: Text('账号与设备')),
            PopupMenuItem(value: 'failures', child: Text('同步失败')),
            PopupMenuItem(value: 'logout', child: Text('退出登录')),
          ],
        ),
      ],
    ),
    body: FutureBuilder(
      future: _initialize,
      builder: (context, snapshot) {
        if (snapshot.hasError) return Center(child: Text('${snapshot.error}'));
        if (snapshot.connectionState != ConnectionState.done) {
          return const Center(child: CircularProgressIndicator());
        }
        return StreamBuilder(
          stream: _tags,
          builder: (context, tagSnapshot) {
            final tags = tagSnapshot.data ?? const [];
            final names = {for (final tag in tags) tag['id']: tag['name']};
            return Column(
              children: [
                StreamBuilder(
                  stream: _status,
                  builder: (context, status) {
                    final sync = status.data;
                    final enabled = sync?.enabled ?? false;
                    return SwitchListTile(
                      title: Text(
                        !enabled
                            ? '同步已暂停'
                            : sync?.connected == true
                            ? '同步已连接'
                            : '等待同步连接',
                      ),
                      subtitle: Text(
                        [
                          '${sync?.queuedTransactions ?? 0} 笔待上传',
                          if ((sync?.failedTransactions ?? 0) > 0)
                            '${sync!.failedTransactions} 笔失败，查看同步失败',
                          if (sync?.uploadError case final String error)
                            '上传错误：$error',
                          if (sync?.downloadError case final String error)
                            '下载错误：$error',
                        ].join('\n'),
                      ),
                      value: enabled,
                      onChanged: (value) =>
                          _run(() => pebble.setSyncEnabled(value)),
                    );
                  },
                ),
                Padding(
                  padding: const EdgeInsets.symmetric(horizontal: 16),
                  child: Wrap(
                    spacing: 8,
                    children: [
                      for (final tag in tags)
                        InputChip(
                          label: Text('${tag['name']}'),
                          onDeleted: () => _run(() async {
                            await pebble.database.execute(
                              DatabaseMutation.delete(
                                'tags',
                                tag['id'] as String,
                              ),
                            );
                          }),
                        ),
                      ActionChip(label: const Text('添加标签'), onPressed: _addTag),
                      ActionChip(
                        label: const Text('添加待办'),
                        onPressed: () => _editTodo(null, tags),
                      ),
                    ],
                  ),
                ),
                Expanded(
                  child: StreamBuilder(
                    stream: _todos,
                    builder: (context, result) {
                      if (result.hasError) {
                        return Center(child: Text('${result.error}'));
                      }
                      final rows = result.data ?? const [];
                      if (rows.isEmpty) {
                        return const Center(child: Text('还没有待办'));
                      }
                      return ListView.builder(
                        itemCount: rows.length,
                        itemBuilder: (context, index) {
                          final todo = rows[index];
                          final complete = todo['status'] == 'completed';
                          final tags = _tagIds(todo['tag_ids'])
                              .map((id) => names[id])
                              .whereType<String>()
                              .join(' · ');
                          return ListTile(
                            leading: Checkbox(
                              value: complete,
                              onChanged: (next) => _run(() async {
                                await pebble.database.execute(
                                  DatabaseMutation.update(
                                    'todos',
                                    todo['id'] as String,
                                    {
                                      'status': next == true
                                          ? 'completed'
                                          : 'open',
                                      'completed_at': next == true
                                          ? DateTime.now()
                                                .toUtc()
                                                .toIso8601String()
                                          : '',
                                    },
                                  ),
                                );
                              }),
                            ),
                            title: Text('${todo['title'] ?? ''}'),
                            subtitle: tags.isEmpty ? null : Text(tags),
                            onTap: () =>
                                _editTodo(todo, tagSnapshot.data ?? const []),
                            trailing: IconButton(
                              icon: const Icon(Icons.delete_outline),
                              tooltip: '删除待办',
                              onPressed: () => _run(() async {
                                await pebble.database.execute(
                                  DatabaseMutation.delete(
                                    'todos',
                                    todo['id'] as String,
                                  ),
                                );
                              }),
                            ),
                          );
                        },
                      );
                    },
                  ),
                ),
              ],
            );
          },
        );
      },
    ),
  );
}

List<String> _tagIds(Object? value) {
  if (value is! String || value.isEmpty) return const [];
  try {
    final decoded = jsonDecode(value);
    return decoded is List ? decoded.whereType<String>().toList() : const [];
  } on FormatException {
    return const [];
  }
}

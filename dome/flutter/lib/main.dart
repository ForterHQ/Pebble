import 'dart:async';
import 'dart:io';

import 'package:app_links/app_links.dart';
import 'package:flutter/foundation.dart';
import 'package:material_ui/material_ui.dart';
import 'package:pebble_flutter/pebble_flutter.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'mobile_oauth.dart';
import 'server_address.dart';
import 'sign_in_page.dart';
import 'day_home.dart';
import 'day_notifications.dart';

export 'day_home.dart' show TodoPage;

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  DayAlerts.instance.initialize();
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
  ThemeMode _theme = ThemeMode.system;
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
    unawaited(_loadTheme());
  }

  Future<void> _loadTheme() async {
    try {
      final mode = await SharedPreferencesAsync().getString('withday-theme');
      if (mounted && mode != null) {
        setState(() => _theme = ThemeMode.values.byName(mode));
      }
    } catch (_) {
      /* Development tests can run without a platform preference store. */
    }
  }

  void _setTheme(ThemeMode mode) {
    setState(() => _theme = mode);
    unawaited(_saveTheme(mode));
  }

  Future<void> _saveTheme(ThemeMode mode) async {
    try {
      await SharedPreferencesAsync().setString('withday-theme', mode.name);
    } catch (_) {
      /* Unit test hosts have no preference store. */
    }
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
    title: 'WithDay Demo',
    themeMode: _theme,
    darkTheme: ThemeData(
      brightness: Brightness.dark,
      colorSchemeSeed: const Color(0xff226850),
    ),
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
                  theme: _theme,
                  onTheme: _setTheme,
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

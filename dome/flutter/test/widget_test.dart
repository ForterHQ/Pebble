import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:material_ui/material_ui.dart';
import 'package:pebble/main.dart';
import 'package:pebble/mobile_oauth.dart';
import 'package:pebble/server_address.dart';
import 'package:pebble/sign_in_page.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

const _defaultAddress = 'https://default.example.test';
const _otherAddress = 'http://192.168.1.10:8090/pebble';
final _target = find.byKey(const ValueKey('auth-target'));
final _password = find.byKey(const ValueKey('auth-password'));
final _confirmation = find.byKey(const ValueKey('auth-confirmation'));
final _code = find.byKey(const ValueKey('auth-code'));
final _addressButton = find.byTooltip('服务器地址');
final _addressField = find.widgetWithText(TextFormField, '测试服务地址');

http.Response _json(Object data, [int status = 200]) => http.Response(
  jsonEncode(data),
  status,
  headers: {'content-type': 'application/json; charset=utf-8'},
);

Json _method(
  String key, {
  bool password = true,
  bool code = true,
  bool ready = true,
}) => {
  'key': key,
  'enabled': true,
  'ready': ready,
  'config': {'password': password, 'code': code},
};

http.Response _methods(
  List<Json> methods, {
  bool registration = true,
  int? passwordMin,
}) => _json({
  'methods': methods,
  'registration_enabled': registration,
  if (passwordMin != null) 'password_min_length': passwordMin,
});

int get _unixNow => DateTime.now().millisecondsSinceEpoch ~/ 1000;

http.Response _challenge(String id, {int lifetime = 120, int cooldown = 0}) =>
    _json({
      'challenge_id': id,
      'expires_at': _unixNow + lifetime,
      'retry_after': cooldown,
    });

http.Response _session() => _json({
  'access_token': 'fixture',
  'refresh_token': 'fixture',
  'session_id': 'fixture',
  'key_id': 'fixture',
  'signing_key': base64UrlEncode(List<int>.filled(32, 0)),
  'expires_at': _unixNow + 300,
  'record': {'id': 'signed-in', 'collectionId': 'users'},
});

extension on http.Request {
  Json get fields => jsonDecode(body) as Json;
  String get route => url.path.split('/api/auth/v1/').last;
}

class _TestServer {
  _TestServer(this.handler);

  final FutureOr<http.Response> Function(http.Request) handler;
  final requests = <http.Request>[];
  final clients = <Pebble>[];
  final sessions = MemorySessionStore();
  final directory = Directory.systemTemp.createTempSync('pebble-demo-auth-');

  Pebble open(PebbleOptions options) {
    final client = Pebble(
      options,
      httpClient: MockClient((request) async {
        requests.add(request);
        return handler(request);
      }),
      sessionStore: sessions,
      databaseDirectory: () async => directory,
      deviceIdProvider: () async => 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
    );
    clients.add(client);
    return client;
  }

  Future<Pebble> showSignIn(WidgetTester tester) async {
    final client = open(
      PebbleOptions(
        baseUrl: Uri.parse(_defaultAddress),
        environment: PebbleEnvironment.development,
      ),
    );
    await tester.pumpWidget(
      MaterialApp(
        home: SignInPage(auth: client.auth, oauth: MobileOAuth(client.auth)),
      ),
    );
    await _settle(tester);
    return client;
  }

  Future<void> dispose(WidgetTester tester) async {
    await tester.pumpWidget(const SizedBox.shrink());
    final closing = Future.wait(clients.map((client) => client.close()));
    var closed = false;
    unawaited(closing.then((_) => closed = true));
    await _pumpUntil(tester, () => closed);
    await closing;
    await tester.runAsync(() => directory.delete(recursive: true));
  }
}

class _MemoryAddressStore extends ServerAddressStore {
  String? value;

  @override
  Future<String?> read() async => value;

  @override
  Future<void> save(Uri address) async => value = address.toString();

  @override
  Future<void> reset() async => value = null;
}

Future<void> _pumpUntil(WidgetTester tester, bool Function() done) async {
  final deadline = DateTime.now().add(const Duration(seconds: 5));
  do {
    // Let HTTP response streams and file operations make progress on the real
    // event loop while animations use the test clock.
    await tester.runAsync(
      () => Future<void>.delayed(const Duration(milliseconds: 5)),
    );
    await tester.pump(const Duration(milliseconds: 20));
    if (done()) return;
  } while (DateTime.now().isBefore(deadline));
  fail('Authentication operation did not complete');
}

Future<void> _settle(WidgetTester tester) async {
  await _pumpUntil(
    tester,
    () =>
        find
            .byWidgetPredicate(
              (widget) =>
                  widget is LinearProgressIndicator && widget.value == null,
            )
            .evaluate()
            .isEmpty &&
        find.byType(CircularProgressIndicator).evaluate().isEmpty,
  );
  await tester.pumpAndSettle();
}

Future<void> _tap(WidgetTester tester, String label) async {
  await tester.pump();
  final button = find.ancestor(
    of: find.text(label),
    matching: find.byWidgetPredicate((widget) => widget is ButtonStyleButton),
  );
  await tester.ensureVisible(button);
  await tester.tap(button);
  await _settle(tester);
}

Future<void> _signIn(WidgetTester tester, Pebble client, String label) async {
  await _tap(tester, label);
  expect(client.auth.currentUser?.id, 'signed-in');
}

Future<void> _mountApp(WidgetTester tester, PebbleDemo app) async {
  await tester.pumpWidget(app);
  await _settle(tester);
}

void main() {
  testWidgets('discovery failure can retry and phone can be the only channel', (
    tester,
  ) async {
    var attempts = 0;
    final server = _TestServer((request) {
      expect(request.route, 'methods');
      if (++attempts == 1) return _json({'code': 'HTTP_ERROR'}, 503);
      return _methods([
        _method('phone', code: false, ready: false),
      ], registration: false);
    });
    await server.showSignIn(tester);
    expect(find.text('无法获取登录方式，请检查网络和服务器地址。'), findsOneWidget);
    expect(_target, findsNothing);
    await _tap(tester, '重试获取登录方式');
    expect(find.widgetWithText(TextField, '手机号'), findsOneWidget);
    expect(find.text('邮箱'), findsNothing);
    expect(find.text('验证码登录'), findsNothing);
    expect(find.text('找回密码'), findsNothing);
    expect(find.text('注册'), findsNothing);
    expect(attempts, 2);
    await server.dispose(tester);
  });

  testWidgets(
    'password login validates input and passes the original password',
    (tester) async {
      final server = _TestServer((request) {
        if (request.route == 'methods') return _methods([_method('phone')]);
        expect(request.route, 'password/login');
        expect(request.fields, containsPair('channel', 'phone'));
        expect(request.fields, containsPair('target', '+8613800138000'));
        expect(
          request.fields,
          containsPair('password', ' password with spaces '),
        );
        return _session();
      });
      final client = await server.showSignIn(tester);
      await _tap(tester, '登录');
      expect(find.textContaining('请输入带国家区号'), findsOneWidget);
      expect(server.requests, hasLength(1));
      await tester.enterText(_target, '138 0013 8000');
      await tester.enterText(_password, ' password with spaces ');
      await _signIn(tester, client, '登录');
      expect(server.requests.map((request) => request.route), [
        'methods',
        'password/login',
      ]);
      await server.dispose(tester);
    },
  );

  testWidgets(
    'code login locks its target and drops the proof when editing it',
    (tester) async {
      var sends = 0;
      final server = _TestServer((request) {
        switch (request.route) {
          case 'methods':
            return _methods([_method('email')]);
          case 'challenges':
            expect(request.fields, {
              'channel': 'email',
              'target': ++sends == 1
                  ? 'first@example.test'
                  : 'second@example.test',
              'purpose': 'login',
            });
            return _challenge('proof-$sends', cooldown: 60);
          case 'verify':
            expect(request.fields, containsPair('challenge_id', 'proof-2'));
            expect(
              request.fields,
              containsPair('target', 'second@example.test'),
            );
            expect(request.fields, containsPair('purpose', 'login'));
            expect(request.fields, containsPair('code', '012345'));
            expect(request.fields, isNot(contains('password')));
            return _session();
          default:
            throw StateError('Unexpected route ${request.route}');
        }
      });
      final client = await server.showSignIn(tester);
      await tester.enterText(_target, ' First@example.test ');
      await tester.enterText(_password, 'previous password');
      await _tap(tester, '验证码登录');
      expect(_password, findsNothing);
      await _tap(tester, '发送验证码');
      expect(tester.widget<TextField>(_target).enabled, false);
      final resend = tester.widget<TextButton>(
        find.widgetWithText(TextButton, '60 秒后可重发'),
      );
      expect(resend.onPressed, isNull);
      await tester.enterText(_code, '999999');
      await _tap(tester, '修改邮箱');
      expect(_code, findsNothing);
      expect(tester.widget<TextField>(_target).enabled, true);
      await tester.enterText(_target, 'second@example.test');
      await _tap(tester, '发送验证码');
      expect(tester.widget<TextField>(_code).controller!.text, isEmpty);
      await tester.enterText(_code, '012345');
      await _signIn(tester, client, '验证并登录');
      expect(sends, 2);
      await server.dispose(tester);
    },
  );

  testWidgets(
    'expired code can be resent without verifying the old challenge',
    (tester) async {
      var sends = 0;
      final server = _TestServer((request) {
        if (request.route == 'methods') {
          return _methods([_method('email', password: false)]);
        }
        expect(request.route, 'challenges');
        sends++;
        return _challenge('proof-$sends', lifetime: sends == 1 ? -1 : 120);
      });
      await server.showSignIn(tester);
      await tester.enterText(_target, 'demo@example.test');
      await _tap(tester, '发送验证码');
      expect(find.text('验证码已过期，请重新发送。'), findsOneWidget);
      expect(
        tester
            .widget<FilledButton>(find.widgetWithText(FilledButton, '验证并登录'))
            .onPressed,
        isNull,
      );
      await _tap(tester, '重新发送');
      expect(find.text('验证码已过期，请重新发送。'), findsNothing);
      expect(
        tester
            .widget<FilledButton>(find.widgetWithText(FilledButton, '验证并登录'))
            .onPressed,
        isNotNull,
      );
      expect(sends, 2);
      await server.dispose(tester);
    },
  );

  testWidgets('registration is independent of the code-login switch', (
    tester,
  ) async {
    const shortPassword = 'abc123!xyZ9';
    const validPassword = 'a new password for Pebble';
    final server = _TestServer((request) {
      switch (request.route) {
        case 'methods':
          return _methods([_method('email', code: false)], passwordMin: 15);
        case 'challenges':
          expect(request.fields['purpose'], 'register');
          return _challenge('registration');
        case 'verify':
          expect(request.fields, containsPair('purpose', 'register'));
          expect(request.fields, containsPair('challenge_id', 'registration'));
          if (request.fields['password'] == shortPassword) {
            return _json({
              'code': 'WEAK_PASSWORD',
              'message': '密码至少需要 15 个字符',
            }, 400);
          }
          expect(request.fields, containsPair('password', validPassword));
          return _session();
        default:
          throw StateError('Unexpected route ${request.route}');
      }
    });
    final client = await server.showSignIn(tester);
    expect(find.text('验证码登录'), findsNothing);
    await tester.enterText(_target, 'demo@example.test');
    await _tap(tester, '注册');
    await _tap(tester, '发送验证码');
    expect(find.text('当前服务器要求至少 15 个字符'), findsOneWidget);
    await tester.enterText(_code, '123456');
    await tester.enterText(_password, shortPassword);
    await _tap(tester, '完成注册');
    expect(find.text('两次输入的密码不一致。'), findsOneWidget);
    expect(server.requests, hasLength(2));
    await tester.enterText(_confirmation, shortPassword);
    await _tap(tester, '完成注册');
    expect(find.text('密码至少需要 15 个字符'), findsOneWidget);
    expect(client.auth.currentUser, isNull);
    await tester.enterText(_password, validPassword);
    await tester.enterText(_confirmation, validPassword);
    await _signIn(tester, client, '完成注册');
    await server.dispose(tester);
  });

  testWidgets('code-only registration keeps the guest option available', (
    tester,
  ) async {
    final server = _TestServer((request) {
      if (request.route == 'methods') {
        return _methods([
          _method('email', password: false, code: false),
          _method('anonymous'),
        ]);
      }
      expect(request.route, 'anonymous');
      return _session();
    });
    final client = await server.showSignIn(tester);
    expect(find.text('注册'), findsOneWidget);
    expect(_password, findsNothing);
    await _signIn(tester, client, '访客登录');
    await server.dispose(tester);
  });

  testWidgets('password reset uses its dedicated endpoint and clears secrets', (
    tester,
  ) async {
    final server = _TestServer((request) {
      switch (request.route) {
        case 'methods':
          return _methods([_method('email', code: false)], registration: false);
        case 'challenges':
          expect(request.fields['purpose'], 'reset');
          return _challenge('reset');
        case 'password/reset':
          expect(request.fields, {
            'channel': 'email',
            'target': 'demo@example.test',
            'purpose': 'reset',
            'challenge_id': 'reset',
            'code': '123456',
            'password': 'a different password for Pebble',
          });
          return _json({'ok': true});
        default:
          throw StateError('Unexpected route ${request.route}');
      }
    });
    final client = await server.showSignIn(tester);
    await tester.enterText(_target, 'demo@example.test');
    await _tap(tester, '找回密码');
    await _tap(tester, '发送验证码');
    await tester.enterText(_code, '12');
    await _tap(tester, '重置密码');
    expect(find.text('请输入 6 位数字验证码。'), findsOneWidget);
    await tester.enterText(_code, '123456');
    await tester.enterText(_password, 'a different password for Pebble');
    await tester.enterText(_confirmation, 'a different password for Pebble');
    await _tap(tester, '重置密码');
    expect(client.auth.currentUser, isNull);
    expect(find.text('密码已重置，请使用新密码登录。'), findsOneWidget);
    expect(
      tester.widget<TextField>(_target).controller!.text,
      'demo@example.test',
    );
    expect(tester.widget<TextField>(_password).controller!.text, isEmpty);
    expect(_code, findsNothing);
    expect(_confirmation, findsNothing);
    await server.dispose(tester);
  });

  testWidgets(
    'switching address abandons the old form and ignores a late send',
    (tester) async {
      final lateCode = Completer<http.Response>();
      final server = _TestServer((request) {
        if (request.route == 'methods') return _methods([_method('email')]);
        expect(request.route, 'challenges');
        return request.url.host == 'default.example.test'
            ? lateCode.future
            : _challenge('new-server');
      });
      final store = _MemoryAddressStore();
      PebbleDemo app() => PebbleDemo(
        defaultAddress: _defaultAddress,
        addressStore: store,
        openClient: server.open,
      );
      await _mountApp(tester, app());
      await tester.enterText(_target, 'old@example.test');
      await _tap(tester, '验证码登录');
      await tester.tap(find.widgetWithText(FilledButton, '发送验证码'));
      await tester.pump();

      await tester.tap(_addressButton);
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 350));
      await tester.enterText(_addressField, 'https://user:pass@example.test');
      await tester.tap(find.text('保存并切换'));
      await tester.pump();
      expect(find.textContaining('请输入完整的 HTTP 或 HTTPS 地址'), findsOneWidget);
      expect(store.value, isNull);

      await tester.enterText(_addressField, ' $_otherAddress/ ');
      await _tap(tester, '保存并切换');
      expect(store.value, _otherAddress);
      expect(tester.widget<TextField>(_target).controller!.text, isEmpty);
      lateCode.complete(_challenge('old-server'));
      await _settle(tester);
      expect(_code, findsNothing);
      expect(find.textContaining('old@example.test'), findsNothing);

      await tester.enterText(_target, 'new@example.test');
      await _tap(tester, '验证码登录');
      await _tap(tester, '发送验证码');
      expect(_code, findsOneWidget);
      expect(server.requests.map((request) => request.url.path), [
        '/api/auth/v1/methods',
        '/api/auth/v1/challenges',
        '/pebble/api/auth/v1/methods',
        '/pebble/api/auth/v1/challenges',
      ]);
      expect(server.requests.last.url.host, '192.168.1.10');
      expect(server.requests.last.fields['target'], 'new@example.test');

      await tester.pumpWidget(const SizedBox.shrink());
      await tester.pumpAndSettle();
      await _mountApp(tester, app());
      expect(server.requests.last.url.host, '192.168.1.10');
      await tester.tap(_addressButton);
      await tester.pumpAndSettle();
      expect(find.text(_otherAddress), findsOneWidget);
      await _tap(tester, '恢复默认');
      expect(store.value, isNull);
      expect(server.requests.last.url.host, 'default.example.test');
      await server.dispose(tester);
    },
  );

  testWidgets(
    'switching back restores the original server session and local todos',
    (tester) async {
      final server = _TestServer(
        (request) => switch (request.route) {
          'methods' => _methods([_method('email')]),
          'password/login' => _session(),
          'events' => http.Response(': connected\n\n', 200),
          _ => throw StateError('Unexpected route ${request.route}'),
        },
      );
      await _mountApp(
        tester,
        PebbleDemo(
          defaultAddress: _defaultAddress,
          addressStore: _MemoryAddressStore(),
          openClient: server.open,
        ),
      );
      await tester.enterText(_target, 'demo@example.test');
      await tester.enterText(_password, 'fixture');
      await _signIn(tester, server.clients.single, '登录');
      expect(find.byType(TodoPage), findsOneWidget);

      final written = server.clients.single.database.execute(
        const DatabaseMutation.create(
          'todos',
          id: 'local',
          values: {'title': '旧服务器的本地待办'},
        ),
      );
      await _pumpUntil(
        tester,
        () => find.text('旧服务器的本地待办').evaluate().isNotEmpty,
      );
      await written;

      await tester.tap(_addressButton);
      await tester.pumpAndSettle();
      await tester.enterText(_addressField, _otherAddress);
      await _tap(tester, '保存并切换');
      expect(server.clients.last.auth.currentUser, isNull);
      expect(find.byType(TodoPage), findsNothing);

      await tester.tap(_addressButton);
      await tester.pumpAndSettle();
      await _tap(tester, '恢复默认');
      await _pumpUntil(
        tester,
        () => find.text('旧服务器的本地待办').evaluate().isNotEmpty,
      );
      expect(server.clients.last.auth.currentUser?.id, 'signed-in');
      expect(
        server.requests.where((request) => request.route == 'password/login'),
        hasLength(1),
      );
      await server.dispose(tester);
    },
  );

  testWidgets('countdown can be created and edited locally', (tester) async {
    final server = _TestServer(
      (request) => switch (request.route) {
        'methods' => _methods([_method('email')]),
        'password/login' => _session(),
        'events' => http.Response(': connected\n\n', 200),
        _ => throw StateError('Unexpected route ${request.route}'),
      },
    );
    await _mountApp(
      tester,
      PebbleDemo(defaultAddress: _defaultAddress, openClient: server.open),
    );
    await tester.enterText(_target, 'demo@example.test');
    await tester.enterText(_password, 'fixture');
    await _signIn(tester, server.clients.single, '登录');
    await _pumpUntil(tester, () => find.text('还没有待办').evaluate().isNotEmpty);
    await tester.tap(find.widgetWithText(NavigationDestination, '倒数日'));
    await _pumpUntil(
      tester,
      () => find.text('记录值得期待的日子').evaluate().isNotEmpty,
    );
    await tester.pump(const Duration(milliseconds: 500));
    await tester.tap(find.byType(FloatingActionButton));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextFormField, '名称'), '  生日  ');
    await _tap(tester, '保存');
    await _pumpUntil(tester, () => find.text('生日').evaluate().isNotEmpty);
    await tester.tap(find.text('生日'));
    await tester.pumpAndSettle();
    await tester.enterText(find.widgetWithText(TextFormField, '名称'), '旅行');
    await _tap(tester, '保存');
    await _pumpUntil(tester, () => find.text('旅行').evaluate().isNotEmpty);
    expect(find.text('生日'), findsNothing);
    expect(tester.takeException(), isNull);
    await server.dispose(tester);
  });

  testWidgets('adding and cancelling a tag closes the dialog safely', (
    tester,
  ) async {
    final server = _TestServer(
      (request) => switch (request.route) {
        'methods' => _methods([_method('email')]),
        'password/login' => _session(),
        'events' => http.Response(': connected\n\n', 200),
        _ => throw StateError('Unexpected route ${request.route}'),
      },
    );
    await _mountApp(
      tester,
      PebbleDemo(defaultAddress: _defaultAddress, openClient: server.open),
    );
    await tester.enterText(_target, 'demo@example.test');
    await tester.enterText(_password, 'fixture');
    await _signIn(tester, server.clients.single, '登录');

    final addTag = find.widgetWithText(ActionChip, '添加标签');
    final name = find.widgetWithText(TextField, '名称');
    await tester.tap(addTag);
    await tester.pumpAndSettle();
    await tester.enterText(name, '   ');
    await _tap(tester, '保存');
    expect(find.text('新建标签'), findsOneWidget);
    await tester.enterText(name, '  工作  ');
    await _tap(tester, '保存');
    expect(tester.takeException(), isNull);
    await _pumpUntil(
      tester,
      () => find.widgetWithText(InputChip, '工作').evaluate().isNotEmpty,
    );
    expect(find.widgetWithText(InputChip, '工作'), findsOneWidget);
    expect(find.text('新建标签'), findsNothing);

    await tester.tap(addTag);
    await tester.pumpAndSettle();
    await tester.enterText(name, '取消的标签');
    await _tap(tester, '取消');
    expect(tester.takeException(), isNull);
    expect(find.text('新建标签'), findsNothing);
    expect(find.widgetWithText(InputChip, '取消的标签'), findsNothing);
    await server.dispose(tester);
  });

  testWidgets(
    'creating, editing and cancelling a todo closes the dialog safely',
    (tester) async {
      final server = _TestServer(
        (request) => switch (request.route) {
          'methods' => _methods([_method('email')]),
          'password/login' => _session(),
          'events' => http.Response(': connected\n\n', 200),
          _ => throw StateError('Unexpected route ${request.route}'),
        },
      );
      await _mountApp(
        tester,
        PebbleDemo(defaultAddress: _defaultAddress, openClient: server.open),
      );
      await tester.enterText(_target, 'demo@example.test');
      await tester.enterText(_password, 'fixture');
      await _signIn(tester, server.clients.single, '登录');

      final tagWritten = server.clients.single.database.execute(
        const DatabaseMutation.create(
          'tags',
          id: 'work',
          values: {'name': '工作', 'color': 'blue'},
        ),
      );
      await _pumpUntil(
        tester,
        () => find.widgetWithText(InputChip, '工作').evaluate().isNotEmpty,
      );
      await tagWritten;

      final title = find.widgetWithText(TextField, '标题');
      final note = find.widgetWithText(TextField, '备注');
      final tag = find.widgetWithText(FilterChip, '工作');
      await tester.tap(find.widgetWithText(ActionChip, '添加待办'));
      await tester.pumpAndSettle();
      await tester.enterText(title, '  测试任务  ');
      await tester.enterText(note, '  任务备注  ');
      await tester.tap(tag);
      await tester.pumpAndSettle();
      await _tap(tester, '保存');
      expect(tester.takeException(), isNull);
      final created = find.widgetWithText(ListTile, '测试任务');
      await _pumpUntil(tester, () => created.evaluate().isNotEmpty);
      expect(
        find.descendant(of: created, matching: find.text('工作')),
        findsOneWidget,
      );

      await tester.tap(created);
      await tester.pumpAndSettle();
      expect(tester.widget<TextField>(title).controller!.text, '测试任务');
      expect(tester.widget<TextField>(note).controller!.text, '任务备注');
      expect(tester.widget<FilterChip>(tag).selected, isTrue);
      await tester.enterText(title, '修改后的任务');
      await tester.enterText(note, '');
      await tester.tap(tag);
      await tester.pumpAndSettle();
      await _tap(tester, '保存');
      expect(tester.takeException(), isNull);
      final edited = find.widgetWithText(ListTile, '修改后的任务');
      await _pumpUntil(tester, () => edited.evaluate().isNotEmpty);
      expect(created, findsNothing);
      expect(
        find.descendant(of: edited, matching: find.text('工作')),
        findsNothing,
      );

      await tester.tap(edited);
      await tester.pumpAndSettle();
      expect(tester.widget<TextField>(note).controller!.text, isEmpty);
      await tester.enterText(title, '未保存的任务');
      await _tap(tester, '取消');
      expect(tester.takeException(), isNull);
      expect(edited, findsOneWidget);
      expect(find.widgetWithText(ListTile, '未保存的任务'), findsNothing);
      await server.dispose(tester);
    },
  );

  testWidgets('a production build requires HTTPS and has no address editor', (
    tester,
  ) async {
    await tester.pumpWidget(
      const PebbleDemo(
        defaultAddress: 'http://example.test',
        environment: PebbleEnvironment.production,
      ),
    );
    await tester.pumpAndSettle();
    expect(find.textContaining('PEBBLE_URL'), findsOneWidget);
    expect(_addressButton, findsNothing);
  });

  test('server address supports origins and path prefixes and rejects extra URI components', () {
    expect(
      parseServerAddress(' https://host.example/base/// ', allowHttp: false),
      Uri.parse('https://host.example/base'),
    );
    expect(
      parseServerAddress('http://[::1]:8090', allowHttp: true),
      Uri.parse('http://[::1]:8090'),
    );
    for (final address in [
      'localhost:8090',
      'https://',
      'https://user@localhost',
      'https://@localhost',
      'https://localhost?',
      'https://localhost#',
      'https://localhost:65536',
      'https://local host',
      'https://localhost/new path',
    ]) {
      expect(
        () => parseServerAddress(address, allowHttp: true),
        throwsFormatException,
        reason: address,
      );
    }
    expect(
      () => parseServerAddress('http://localhost:8090', allowHttp: false),
      throwsFormatException,
    );
  });

  test('test server override survives a new store and can be reset', () async {
    final directory = await Directory.systemTemp.createTemp(
      'pebble-demo-settings-',
    );
    addTearDown(() => directory.delete(recursive: true));
    ServerAddressStore store() =>
        ServerAddressStore(directory: () async => directory);
    expect(await store().read(), isNull);
    await store().save(Uri.parse(_otherAddress));
    expect(await store().read(), _otherAddress);
    await store().save(Uri.parse(_defaultAddress));
    expect(await store().read(), _defaultAddress);
    await store().reset();
    expect(await store().read(), isNull);
  });
}

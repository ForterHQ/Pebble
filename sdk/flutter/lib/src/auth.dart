import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:crypto/crypto.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:http/http.dart' as http;

import 'core.dart';
import 'transport.dart';

abstract interface class SessionStore {
  Future<String?> read(String key);
  Future<void> write(String key, String? value);
}

class SecureSessionStore implements SessionStore {
  const SecureSessionStore();
  static const _storage = FlutterSecureStorage(
    aOptions: AndroidOptions(encryptedSharedPreferences: true),
    iOptions: IOSOptions(
      accessibility: KeychainAccessibility.first_unlock_this_device,
    ),
  );

  @override
  Future<String?> read(String key) => _storage.read(key: key);

  @override
  Future<void> write(String key, String? value) => value == null
      ? _storage.delete(key: key)
      : _storage.write(key: key, value: value);
}

class MemorySessionStore implements SessionStore {
  final _values = <String, String>{};
  @override
  Future<String?> read(String key) async => _values[key];
  @override
  Future<void> write(String key, String? value) async {
    if (value == null) {
      _values.remove(key);
    } else {
      _values[key] = value;
    }
  }
}

class PebbleUser {
  PebbleUser.fromJson(Json data) : data = Map.unmodifiable(data) {
    if (id.isEmpty || collectionId.isEmpty) {
      throw const FormatException('Missing Pebble user identity');
    }
  }
  final Json data;
  String get id => data['id'] as String? ?? '';
  String get collectionId => data['collectionId'] as String? ?? '';
  String get principal => '$collectionId:$id';
  String get name => data['name'] as String? ?? '';
  String? get avatar => data['avatar'] as String?;
  String get accountType => data['account_type'] as String? ?? '';
}

class _Session {
  _Session(this.value) : user = PebbleUser.fromJson(object(value['record']));
  final Json value;
  final PebbleUser user;
  String get refresh => value['refresh_token'] as String;
  String get id => value['session_id'] as String;
  int get expires => value['expires_at'] as int;
  SigningSession get signing => SigningSession(
    value['access_token'] as String,
    value['key_id'] as String,
    value['signing_key'] as String,
  );
  _Session withUser(Json data) => _Session({...value, 'record': data});
}

enum VerificationPurpose { login, register, reset, bind, reverify }

class VerificationChallenge {
  VerificationChallenge(this.channel, this.target, this.purpose, this.data);
  final String channel;
  final String target;
  final VerificationPurpose purpose;
  final Json data;
  String get id => data['challenge_id'] as String;
  int get retryAfter => data['retry_after'] as int;
  int get expiresAt => data['expires_at'] as int;
  String? get locale => data['locale'] as String?;

  Json answer(String code) => {
    'channel': channel,
    'target': target,
    'purpose': purpose.name,
    'challenge_id': id,
    'code': code,
  };
}

class OAuthChallenge {
  OAuthChallenge(
    this.data,
    this.binding,
    this._sessionId,
    this._browserVerifier,
  );
  final Json data;
  final bool binding;
  final String? _sessionId;
  final String? _browserVerifier;
  String get provider => data['provider'] as String;
  String get state => data['state'] as String;
  String get nonce => data['nonce'] as String;
  String get id => data['challenge_id'] as String;
  int get expiresAt => data['expires_at'] as int;
  Uri? get authorizationUrl {
    final url = data['authorization_url'] as String?;
    return url == null || url.isEmpty ? null : Uri.parse(url);
  }
}

class OAuthGrant {
  const OAuthGrant(this.state, {this.code});
  final String state;
  final String? code;
}

typedef OAuthAdapter = Future<OAuthGrant?> Function(OAuthChallenge challenge);

class AuthClient {
  AuthClient(this._transport, this._store, this._deviceId);
  final Transport _transport;
  final SessionStore _store;
  final Future<String> Function() _deviceId;
  final _state = StateStream<PebbleUser?>(null);
  _Session? _session;
  Future<void> _mutations = Future.value();
  Future<_Session>? _refreshing;
  int _generation = 0;
  bool _closed = false;

  String get _key =>
      'pebble.session.${sha256.convert(utf8.encode(_transport.options.namespace))}';
  PebbleUser? get currentUser => _state.value;
  Stream<PebbleUser?> get events => _state.stream;
  int get generation => _generation;

  static const _ended = {
    'SESSION_NOT_FOUND',
    'SESSION_REVOKED',
    'ACCOUNT_INACTIVE',
    'SESSION_EXPIRED',
    'SESSION_INACTIVE',
    'REFRESH_INVALID',
    'REFRESH_REPLAY',
  };

  Future<T> _serial<T>(Future<T> Function() operation) {
    final next = _mutations.then((_) => operation());
    _mutations = next.then<void>((_) {}, onError: (Object _, StackTrace _) {});
    return next;
  }

  void _check(int generation) {
    if (_closed || generation != _generation) {
      throw const PebbleException(
        'SESSION_CHANGED',
        'The active Pebble session changed',
      );
    }
  }

  Future<PebbleUser?> restoreSession() => _serial(() async {
    if (_closed) throw StateError('Pebble is closed');
    if (_session != null) return currentUser;
    final raw = await _store.read(_key);
    if (raw == null) return null;
    final session = _Session(object(jsonDecode(raw)));
    _generation++;
    _session = session;
    _state.set(session.user);
    return session.user;
  });

  Future<void> _replace(
    _Session? next,
    int generation, {
    bool newSession = false,
  }) => _serial(() async {
    _check(generation);
    if (!newSession &&
        next != null &&
        next.user.principal != currentUser?.principal) {
      throw const PebbleException(
        'SESSION_CHANGED',
        'Response belongs to a different account',
      );
    }
    if (newSession || next == null) await _store.write('$_key.oauth', null);
    await _store.write(_key, next == null ? null : jsonEncode(next.value));
    if (newSession || next == null) {
      _generation++;
      _refreshing = null;
    }
    _session = next;
    _state.set(next?.user);
  });

  Future<Json> _device() async => {
    'device_id': await _deviceId(),
    'device_platform': Platform.operatingSystem,
    'device_os_version': String.fromCharCodes(
      Platform.operatingSystemVersion.runes.take(60),
    ),
    ..._transport.options.deviceFields,
  };

  Future<Uint8List> _request(
    String method,
    String path, {
    Json? body,
    Map<String, String>? query,
    _Session? session,
    bool bearer = true,
  }) async => _transport.read(
    await _transport.send(
      method,
      path,
      query: query,
      bytes: body == null ? null : jsonBytes(body),
      session: session?.signing,
      bearer: bearer,
    ),
  );

  Future<Object?> _call(
    String path, {
    Json? body,
    Map<String, String>? query,
    bool signed = false,
    int? generation,
  }) async {
    final method = body == null ? 'GET' : 'POST';
    final route = 'api/auth/v1/$path';
    final bytes = signed
        ? await send(method, route, body: body, generation: generation)
        : await _request(method, route, body: body, query: query);
    return bytes.isEmpty ? null : jsonDecode(utf8.decode(bytes));
  }

  Future<PebbleUser> _start(
    String path,
    Json body, {
    bool signed = false,
    int? scope,
  }) async {
    final generation = scope ?? _generation;
    final fields = {...body, ...await _device()};
    _check(generation);
    final response = object(
      await _call(path, signed: signed, body: fields, generation: generation),
    );
    final next = _Session(response);
    if (signed && next.user.principal != currentUser?.principal) {
      throw const PebbleException(
        'SESSION_CHANGED',
        'Response belongs to a different account',
      );
    }
    await _replace(next, generation, newSession: true);
    return next.user;
  }

  Future<Json> methods({String? locale, String? region}) async => object(
    await _call(
      'methods',
      query: {
        if (Platform.isAndroid) 'platform': 'android',
        if (locale != null) 'locale': locale,
        if (region != null) 'region': region,
      },
    ),
  );

  Future<VerificationChallenge> requestCode({
    String channel = 'email',
    required String target,
    VerificationPurpose purpose = VerificationPurpose.login,
    String? locale,
    String? region,
  }) async {
    final signed =
        purpose == VerificationPurpose.bind ||
        purpose == VerificationPurpose.reverify;
    final result = object(
      await _call(
        signed ? 'me/challenges' : 'challenges',
        signed: signed,
        body: {
          'channel': channel,
          'target': target,
          'purpose': purpose.name,
          if (locale != null) 'locale': locale,
          if (region != null) 'region': region,
        },
      ),
    );
    return VerificationChallenge(channel, target, purpose, result);
  }

  Future<PebbleUser> loginWithPassword(
    String target,
    String password, {
    String channel = 'email',
  }) => _start('password/login', {
    'channel': channel,
    'target': target,
    'password': password,
  });

  Future<PebbleUser> loginAnonymously() => _start('anonymous', {});

  Future<PebbleUser> verifyCode(
    VerificationChallenge challenge,
    String code, {
    String? password,
    String? name,
  }) => _start('verify', {
    ...challenge.answer(code),
    if (password != null) 'password': password,
    if (name != null) 'name': name,
  });

  Future<void> resetPassword(
    VerificationChallenge challenge,
    String code,
    String password,
  ) async {
    await _call(
      'password/reset',
      body: {...challenge.answer(code), 'password': password},
    );
  }

  Future<PebbleUser> changePassword(String password) =>
      _start('me/password', {'password': password}, signed: true);

  Future<Json> reverify({
    String? password,
    VerificationChallenge? challenge,
    String? code,
  }) async => object(
    await _call(
      'me/reverify',
      signed: true,
      body: {
        if (password != null) 'password': password,
        if (challenge != null && code != null) ...challenge.answer(code),
      },
    ),
  );

  Future<PebbleUser> bindIdentity(
    VerificationChallenge challenge,
    String code, {
    String? password,
  }) => _start('me/bind', {
    ...challenge.answer(code),
    if (password != null) 'password': password,
  }, signed: true);

  Future<void> unbindIdentity(String identityId) async {
    final scope = _generation;
    await _call('me/unbind', signed: true, body: {'identity_id': identityId});
    await _replace(null, scope);
  }

  Future<List<Json>> _list(String route) async =>
      (await _call(route, signed: true) as List)
          .map(object)
          .toList(growable: false);
  Future<List<Json>> identities() => _list('me/identities');
  Future<List<Json>> devices() => _list('me/devices');
  Future<List<Json>> sessions() => _list('me/sessions');

  Future<void> revokeSession(String id) async {
    final scope = _generation;
    final current = _session?.id == id;
    await _call('me/sessions/revoke', signed: true, body: {'session_id': id});
    if (current) await _replace(null, scope);
  }

  Future<void> revokeDevice(String id) async {
    final scope = _generation;
    final current = id == await _deviceId();
    _check(scope);
    await _call('me/devices/revoke', signed: true, body: {'device_id': id});
    if (current && scope == _generation) await _replace(null, scope);
  }

  Future<PebbleUser> _profile(String path, {Json? body}) async {
    final scope = _generation;
    return _updateUser(
      object(await _call(path, signed: true, body: body)),
      scope,
    );
  }

  Future<PebbleUser> _updateUser(Json data, int scope) => _serial(() async {
    _check(scope);
    final previous = _session;
    if (previous == null)
      throw const PebbleException('AUTH_REQUIRED', 'Sign in to Pebble');
    final next = previous.withUser(data);
    if (next.user.principal != previous.user.principal) {
      throw const PebbleException(
        'SESSION_CHANGED',
        'Profile belongs to a different account',
      );
    }
    if (jsonEncode(next.user.data) != jsonEncode(previous.user.data)) {
      await _store.write(_key, jsonEncode(next.value));
      _session = next;
      _state.set(next.user);
    }
    return next.user;
  });

  Future<PebbleUser> getProfile() => _profile('me');
  Future<PebbleUser> updateProfile({
    String? name,
    List<int>? avatarJpeg,
    Json? extra,
  }) => _profile(
    'me/profile',
    body: {
      if (name != null) 'name': name,
      if (avatarJpeg != null) 'avatar_jpeg': base64Encode(avatarJpeg),
      if (extra != null) 'extra': extra,
    },
  );
  Future<PebbleUser> updateExtra(Json extra) =>
      _profile('me/extra', body: {'extra': extra});

  Future<OAuthChallenge> prepareOAuth(
    String provider, {
    bool binding = false,
    bool? browser,
  }) async {
    final scope = _generation;
    final sessionId = _session?.id;
    final browserApple = provider == 'apple' && (browser ?? Platform.isAndroid);
    final verifier = browserApple ? randomToken(32) : null;
    final data = object(
      await _call(
        binding ? 'me/oauth/prepare' : 'oauth/prepare',
        signed: binding,
        body: {
          'provider': provider,
          if (verifier != null) 'platform': 'android',
          if (verifier != null)
            'code_challenge': base64UrlEncode(
              sha256.convert(utf8.encode(verifier)).bytes,
            ).replaceAll('=', ''),
        },
      ),
    );
    _check(scope);
    final challenge = OAuthChallenge(data, binding, sessionId, verifier);
    await _serial(() async {
      _check(scope);
      await _store.write(
        '$_key.oauth',
        jsonEncode({
          'challenge': data,
          'binding': binding,
          'session_id': sessionId,
          'verifier': verifier,
        }),
      );
    });
    return challenge;
  }

  Future<OAuthChallenge?> pendingOAuth() => _serial(_readOAuth);

  Future<OAuthChallenge?> _readOAuth() async {
    final raw = await _store.read('$_key.oauth');
    if (raw == null) return null;
    final saved = object(jsonDecode(raw));
    final challenge = OAuthChallenge(
      object(saved['challenge']),
      saved['binding'] as bool,
      saved['session_id'] as String?,
      saved['verifier'] as String?,
    );
    if (challenge.expiresAt <= _unixNow ||
        (challenge.binding && challenge._sessionId != _session?.id)) {
      await _store.write('$_key.oauth', null);
      return null;
    }
    return challenge;
  }

  /// Clear this challenge if it is still the active authorization.
  Future<void> cancelOAuth(OAuthChallenge challenge) => _serial(() async {
    if ((await _readOAuth())?.id == challenge.id) {
      await _store.write('$_key.oauth', null);
    }
  });

  Future<PebbleUser> completeOAuth(
    OAuthChallenge challenge,
    OAuthGrant grant,
  ) async {
    final scope = _generation;
    await _serial(() async {
      _check(scope);
      final pending = await _readOAuth();
      if (pending?.id != challenge.id ||
          grant.state != challenge.state ||
          challenge.expiresAt <= _unixNow ||
          challenge.binding && challenge._sessionId != _session?.id) {
        throw const PebbleException(
          'OAUTH_FAILED',
          'OAuth challenge is invalid or expired',
        );
      }
      await _store.write('$_key.oauth', null);
    });
    return _start(
      challenge.binding ? 'me/oauth/complete' : 'oauth/complete',
      {
        'challenge_id': challenge.id,
        'state': grant.state,
        if (challenge._browserVerifier case final String verifier)
          'code_verifier': verifier
        else
          'code': grant.code ?? '',
      },
      signed: challenge.binding,
      scope: scope,
    );
  }

  Future<PebbleUser?> signInWithProvider(
    String provider,
    OAuthAdapter adapter, {
    bool binding = false,
  }) async {
    final challenge = await prepareOAuth(provider, binding: binding);
    try {
      final grant = await adapter(challenge);
      return grant == null ? null : await completeOAuth(challenge, grant);
    } finally {
      await cancelOAuth(challenge);
    }
  }

  Future<PebbleUser?> bindProvider(String provider, OAuthAdapter adapter) =>
      signInWithProvider(provider, adapter, binding: true);

  /// Resume a browser authorization after a mobile app link or cold launch.
  Future<PebbleUser?> resumeOAuth(Uri callback, {required Uri redirect}) async {
    if (callback.scheme != redirect.scheme ||
        callback.authority != redirect.authority ||
        callback.path != redirect.path ||
        callback.hasFragment) {
      throw const PebbleException('OAUTH_FAILED', 'Unexpected OAuth redirect');
    }
    final challenge = await pendingOAuth();
    final state = callback.queryParametersAll['state'];
    if (challenge == null ||
        state == null ||
        state.length != 1 ||
        state.single != challenge.state) {
      throw const PebbleException(
        'OAUTH_FAILED',
        'No matching OAuth challenge',
      );
    }
    final query = callback.queryParameters;
    if (query['cancelled'] == '1' ||
        {'access_denied', 'cancelled'}.contains(query['error'])) {
      await cancelOAuth(challenge);
      return null;
    }
    if (query.containsKey('error')) {
      await cancelOAuth(challenge);
      throw const PebbleException(
        'OAUTH_FAILED',
        'Provider did not authorize sign-in',
      );
    }
    return completeOAuth(
      challenge,
      OAuthGrant(state.single, code: query['code']),
    );
  }

  int get _unixNow => DateTime.now().millisecondsSinceEpoch ~/ 1000;

  Future<_Session> _credentials(int scope) async {
    _check(scope);
    final session = _session;
    if (session == null)
      throw const PebbleException('AUTH_REQUIRED', 'Sign in to Pebble');
    if (session.expires <= _unixNow + 30) return _refresh(scope, session);
    return session;
  }

  Future<_Session> _refresh(int scope, _Session original) async {
    _check(scope);
    if (!identical(original, _session)) return _session!;
    if (_refreshing case final Future<_Session> pending) return pending;
    final operation = () async {
      try {
        final bytes = await _request(
          'POST',
          'api/auth/v1/refresh',
          session: original,
          bearer: false,
          body: {'refresh_token': original.refresh},
        );
        final next = _Session(decodeObject(bytes));
        await _replace(next, scope);
        return _session!;
      } on PebbleException catch (error) {
        if (_ended.contains(error.code) && scope == _generation)
          await _replace(null, scope);
        rethrow;
      }
    }();
    _refreshing = operation;
    try {
      return await operation;
    } finally {
      if (identical(operation, _refreshing)) _refreshing = null;
    }
  }

  Future<PebbleUser> refresh() async {
    final session = _session;
    if (session == null)
      throw const PebbleException('AUTH_REQUIRED', 'Sign in to Pebble');
    return (await _refresh(_generation, session)).user;
  }

  Future<http.StreamedResponse> open(
    String method,
    String path, {
    List<int>? bytes,
    String? accept,
    String? acceptEncoding,
    Cancellation? stop,
    int? generation,
  }) async {
    final scope = generation ?? _generation;
    final session = await _credentials(scope);
    _check(scope);
    Future<http.StreamedResponse> request(_Session active) => _transport.send(
      method,
      path,
      bytes: bytes,
      session: active.signing,
      accept: accept,
      acceptEncoding: acceptEncoding,
      stop: stop,
    );
    try {
      var response = await request(session);
      if (response.statusCode == 401) {
        try {
          await _transport.read(response);
        } on PebbleException catch (error) {
          if (error.code != 'ACCESS_EXPIRED' && error.code != 'INVALID_TOKEN')
            rethrow;
        }
        response = await request(await _refresh(scope, session));
      }
      if (response.statusCode < 200 || response.statusCode >= 300)
        await _transport.read(response);
      _check(scope);
      return response;
    } on PebbleException catch (error) {
      if (_ended.contains(error.code) && scope == _generation)
        await _replace(null, scope);
      rethrow;
    }
  }

  Future<Uint8List> send(
    String method,
    String path, {
    Json? body,
    int? generation,
    Cancellation? stop,
  }) async {
    final scope = generation ?? _generation;
    final bytes = await _transport.read(
      await open(
        method,
        path,
        bytes: body == null ? null : jsonBytes(body),
        generation: scope,
        stop: stop,
      ),
    );
    _check(scope);
    return bytes;
  }

  Future<void> receiveEvents(Cancellation stop) async {
    final scope = _generation;
    final response = await open(
      'GET',
      'api/auth/v1/events',
      accept: 'text/event-stream',
      stop: stop,
      generation: scope,
    );
    var event = '';
    final data = <String>[];
    var length = 0;
    await for (final line
        in response.stream
            .timeout(const Duration(seconds: 40))
            .transform(utf8.decoder)
            .transform(const LineSplitter())) {
      stop.check();
      _check(scope);
      if (line.isEmpty) {
        if (event == 'user.updated' && data.isNotEmpty) {
          await _updateUser(object(jsonDecode(data.join('\n'))), scope);
        }
        if (event == 'session.ended') {
          await _replace(null, scope);
          return;
        }
        event = '';
        data.clear();
        length = 0;
      } else if (line.startsWith('event:')) {
        event = line.substring(6).trim();
      } else if (line.startsWith('data:')) {
        length += line.length;
        if (length > 2 << 20)
          throw const FormatException('SSE event too large');
        data.add(line.substring(5).replaceFirst(RegExp(r'^ '), ''));
      }
    }
  }

  Future<void> logout() async {
    final previous = _session;
    await _replace(null, _generation);
    if (previous != null) {
      try {
        await _request(
          'POST',
          'api/auth/v1/logout',
          session: previous,
          bearer: false,
          body: {'refresh_token': previous.refresh},
        );
      } on Exception {
        // Local sign-out is complete even if the server is unreachable.
      }
    }
  }

  Future<void> close({bool discardPendingOAuth = false}) async {
    _closed = true;
    _generation++;
    try {
      await _mutations;
      if (discardPendingOAuth) await _store.write('$_key.oauth', null);
    } finally {
      await _state.close();
    }
  }
}

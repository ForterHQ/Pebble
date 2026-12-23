part of 'pebble.dart';

class AuthClient {
  AuthClient(
    Transport transport,
    SessionStore store,
    Future<String> Function() deviceId,
  ) : _direct = AuthEngine(transport, store, deviceId),
      _host = null;

  AuthClient._remote(this._host) : _direct = null;

  final _WorkerHost? _host;
  final AuthEngine? _direct;

  PebbleUser? get currentUser =>
      _direct == null ? _host!.auth.value.$1 : _direct.currentUser;
  Stream<PebbleUser?> get events =>
      _direct?.events ?? _host!.auth.stream.map((state) => state.$1);
  int get generation => _direct?.generation ?? _host!.auth.value.$2;

  Future<R> _invoke<A, R>(
    FutureOr<R> Function(AuthEngine, A) operation,
    A argument,
  ) async {
    if (_direct case final engine?) return operation(engine, argument);
    return _host!.call(_AuthOperation(operation, argument));
  }

  static final _restore = (AuthEngine auth, Null _) => auth.restoreSession();
  static final _methods = (AuthEngine auth, (String?, String?) args) =>
      auth.methods(locale: args.$1, region: args.$2);
  static final _code =
      (
        AuthEngine auth,
        (String, String, VerificationPurpose, String?, String?) args,
      ) => auth.requestCode(
        channel: args.$1,
        target: args.$2,
        purpose: args.$3,
        locale: args.$4,
        region: args.$5,
      );
  static final _password = (AuthEngine auth, (String, String, String) args) =>
      auth.loginWithPassword(args.$1, args.$2, channel: args.$3);
  static final _anonymous = (AuthEngine auth, Null _) =>
      auth.loginAnonymously();
  static final _verify = (
    AuthEngine auth,
    (VerificationChallenge, String, String?, String?) args,
  ) => auth.verifyCode(args.$1, args.$2, password: args.$3, name: args.$4);
  static final _reset = (
    AuthEngine auth,
    (VerificationChallenge, String, String) args,
  ) => auth.resetPassword(args.$1, args.$2, args.$3);
  static final _changePassword = (AuthEngine auth, String value) =>
      auth.changePassword(value);
  static final _reverify = (
    AuthEngine auth,
    (String?, VerificationChallenge?, String?) args,
  ) => auth.reverify(password: args.$1, challenge: args.$2, code: args.$3);
  static final _bindIdentity = (
    AuthEngine auth,
    (VerificationChallenge, String, String?) args,
  ) => auth.bindIdentity(args.$1, args.$2, password: args.$3);
  static final _unbindIdentity = (AuthEngine auth, String id) =>
      auth.unbindIdentity(id);
  static final _identities = (AuthEngine auth, Null _) => auth.identities();
  static final _devices = (AuthEngine auth, Null _) => auth.devices();
  static final _sessions = (AuthEngine auth, Null _) => auth.sessions();
  static final _revokeSession = (AuthEngine auth, String id) =>
      auth.revokeSession(id);
  static final _revokeDevice = (AuthEngine auth, String id) =>
      auth.revokeDevice(id);
  static final _profile = (AuthEngine auth, Null _) => auth.getProfile();
  static final _updateProfile = (
    AuthEngine auth,
    (String?, List<int>?, Json?) args,
  ) => auth.updateProfile(name: args.$1, avatarJpeg: args.$2, extra: args.$3);
  static final _updateExtra = (AuthEngine auth, Json extra) =>
      auth.updateExtra(extra);
  static final _prepare = (AuthEngine auth, (String, bool, bool?) args) =>
      auth.prepareOAuth(args.$1, binding: args.$2, browser: args.$3);
  static final _pending = (AuthEngine auth, Null _) => auth.pendingOAuth();
  static final _cancel = (AuthEngine auth, OAuthChallenge challenge) =>
      auth.cancelOAuth(challenge);
  static final _complete = (
    AuthEngine auth,
    (OAuthChallenge, OAuthGrant) args,
  ) => auth.completeOAuth(args.$1, args.$2);
  static final _resume = (AuthEngine auth, (Uri, Uri) args) =>
      auth.resumeOAuth(args.$1, redirect: args.$2);
  static final _refresh = (AuthEngine auth, Null _) => auth.refresh();
  static final _logout = (AuthEngine auth, Null _) => auth.logout();
  static final _close = (AuthEngine auth, bool discard) =>
      auth.close(discardPendingOAuth: discard);

  Future<PebbleUser?> restoreSession() => _invoke(_restore, null);
  Future<Json> methods({String? locale, String? region}) =>
      _invoke(_methods, (locale, region));

  Future<VerificationChallenge> requestCode({
    String channel = 'email',
    required String target,
    VerificationPurpose purpose = VerificationPurpose.login,
    String? locale,
    String? region,
  }) => _invoke(_code, (channel, target, purpose, locale, region));

  Future<PebbleUser> loginWithPassword(
    String target,
    String password, {
    String channel = 'email',
  }) => _invoke(_password, (target, password, channel));
  Future<PebbleUser> loginAnonymously() => _invoke(_anonymous, null);
  Future<PebbleUser> verifyCode(
    VerificationChallenge challenge,
    String code, {
    String? password,
    String? name,
  }) => _invoke(_verify, (challenge, code, password, name));
  Future<void> resetPassword(
    VerificationChallenge challenge,
    String code,
    String password,
  ) => _invoke(_reset, (challenge, code, password));
  Future<PebbleUser> changePassword(String password) =>
      _invoke(_changePassword, password);
  Future<Json> reverify({
    String? password,
    VerificationChallenge? challenge,
    String? code,
  }) => _invoke(_reverify, (password, challenge, code));
  Future<PebbleUser> bindIdentity(
    VerificationChallenge challenge,
    String code, {
    String? password,
  }) => _invoke(_bindIdentity, (challenge, code, password));
  Future<void> unbindIdentity(String identityId) =>
      _invoke(_unbindIdentity, identityId);
  Future<List<Json>> identities() => _invoke(_identities, null);
  Future<List<Json>> devices() => _invoke(_devices, null);
  Future<List<Json>> sessions() => _invoke(_sessions, null);
  Future<void> revokeSession(String id) => _invoke(_revokeSession, id);
  Future<void> revokeDevice(String id) => _invoke(_revokeDevice, id);
  Future<PebbleUser> getProfile() => _invoke(_profile, null);
  Future<PebbleUser> updateProfile({
    String? name,
    List<int>? avatarJpeg,
    Json? extra,
  }) => _invoke(_updateProfile, (name, avatarJpeg, extra));
  Future<PebbleUser> updateExtra(Json extra) => _invoke(_updateExtra, extra);

  Future<OAuthChallenge> prepareOAuth(
    String provider, {
    bool binding = false,
    bool? browser,
  }) => _invoke(_prepare, (provider, binding, browser));
  Future<OAuthChallenge?> pendingOAuth() => _invoke(_pending, null);
  Future<void> cancelOAuth(OAuthChallenge challenge) =>
      _invoke(_cancel, challenge);
  Future<PebbleUser> completeOAuth(
    OAuthChallenge challenge,
    OAuthGrant grant,
  ) => _invoke(_complete, (challenge, grant));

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
  Future<PebbleUser?> resumeOAuth(Uri callback, {required Uri redirect}) =>
      _invoke(_resume, (callback, redirect));
  Future<PebbleUser> refresh() => _invoke(_refresh, null);
  Future<void> logout() => _invoke(_logout, null);
  Future<void> close({bool discardPendingOAuth = false}) =>
      _invoke(_close, discardPendingOAuth);
  static Stream<Object> _openStream(AuthEngine auth, _OpenOptions options) {
    final stop = Cancellation();
    final controller = StreamController<Object>();
    StreamSubscription<List<int>>? content;
    controller.onListen = () async {
      try {
        final response = await auth.open(
          options.method,
          options.path,
          bytes: options.bytes,
          accept: options.accept,
          acceptEncoding: options.encoding,
          generation: options.generation,
          stop: stop,
        );
        stop.check();
        controller.add((
          status: response.statusCode,
          length: response.contentLength,
          headers: response.headers,
          redirect: response.isRedirect,
          persistent: response.persistentConnection,
          reason: response.reasonPhrase,
        ));
        content = response.stream.listen(
          controller.add,
          onError: controller.addError,
          onDone: controller.close,
        );
        if (controller.isPaused) content!.pause();
      } catch (error, stack) {
        if (!stop.cancelled) controller.addError(error, stack);
        unawaited(controller.close());
      }
    };
    controller.onPause = () => content?.pause();
    controller.onResume = () => content?.resume();
    controller.onCancel = () async {
      stop.cancel();
      await content?.cancel();
    };
    return controller.stream;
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
    if (_direct case final auth?) {
      return auth.open(
        method,
        path,
        bytes: bytes,
        accept: accept,
        acceptEncoding: acceptEncoding,
        stop: stop,
        generation: generation,
      );
    }
    stop?.check();
    final iterator = StreamIterator(
      _host!.watchOnce<Object>(
        _AuthOperation(_openStream, (
          method: method,
          path: path,
          bytes: bytes,
          accept: accept,
          encoding: acceptEncoding,
          generation: generation,
        ), accountBound: true),
      ),
    );
    if (stop != null) unawaited(stop.signal.then((_) => iterator.cancel()));
    late final _ResponseInfo info;
    try {
      final hasHeaders = await iterator.moveNext();
      stop?.check();
      if (!hasHeaders) {
        throw const PebbleException(
          'SESSION_CHANGED',
          'The active Pebble session changed',
        );
      }
      info = iterator.current as _ResponseInfo;
    } catch (_) {
      await iterator.cancel();
      rethrow;
    }
    Stream<List<int>> body() async* {
      try {
        while (await iterator.moveNext()) {
          stop?.check();
          yield iterator.current as List<int>;
        }
        stop?.check();
      } finally {
        await iterator.cancel();
      }
    }

    return http.StreamedResponse(
      body(),
      info.status,
      contentLength: info.length,
      headers: info.headers,
      isRedirect: info.redirect,
      persistentConnection: info.persistent,
      reasonPhrase: info.reason,
    );
  }

  static Stream<Uint8List> _sendTask(
    AuthEngine auth,
    (String, String, Json?, int?) args,
  ) => _authTask(
    (stop) => auth.send(
      args.$1,
      args.$2,
      body: args.$3,
      generation: args.$4,
      stop: stop,
    ),
  );

  Future<Uint8List> send(
    String method,
    String path, {
    Json? body,
    int? generation,
    Cancellation? stop,
  }) async {
    if (_direct case final auth?) {
      return auth.send(
        method,
        path,
        body: body,
        generation: generation,
        stop: stop,
      );
    }
    stop?.check();
    final iterator = StreamIterator(
      _host!.watchOnce<Uint8List>(
        _AuthOperation(_sendTask, (
          method,
          path,
          body,
          generation,
        ), accountBound: true),
      ),
    );
    if (stop != null) unawaited(stop.signal.then((_) => iterator.cancel()));
    try {
      final received = await iterator.moveNext();
      stop?.check();
      if (!received) {
        throw const PebbleException(
          'SESSION_CHANGED',
          'The active Pebble session changed',
        );
      }
      return iterator.current;
    } finally {
      await iterator.cancel();
    }
  }

  static Stream<void> _eventTask(AuthEngine auth, Null _) =>
      _authTask(auth.receiveEvents);

  Future<void> receiveEvents(Cancellation stop) async {
    if (_direct case final auth?) return auth.receiveEvents(stop);
    stop.check();
    final iterator = StreamIterator(
      _host!.watchOnce<void>(
        _AuthOperation(_eventTask, null, accountBound: true),
      ),
    );
    unawaited(stop.signal.then((_) => iterator.cancel()));
    try {
      await iterator.moveNext();
      stop.check();
    } finally {
      await iterator.cancel();
    }
  }
}

typedef _ResponseInfo = ({
  int status,
  int? length,
  Map<String, String> headers,
  bool redirect,
  bool persistent,
  String? reason,
});

typedef _OpenOptions = ({
  String method,
  String path,
  List<int>? bytes,
  String? accept,
  String? encoding,
  int? generation,
});

Stream<T> _authTask<T>(Future<T> Function(Cancellation) run) {
  final stop = Cancellation();
  final controller = StreamController<T>(onCancel: stop.cancel);
  controller.onListen = () async {
    try {
      final result = await run(stop);
      if (!stop.cancelled) controller.add(result);
    } catch (error, stack) {
      if (!stop.cancelled) controller.addError(error, stack);
    } finally {
      unawaited(controller.close());
    }
  };
  return controller.stream;
}

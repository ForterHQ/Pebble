part of 'pebble.dart';

enum UserFetchPolicy { localOnly, remoteOnly, remoteAndStore, cacheFirst }

/// The display fields available to the signed-in account.
class UserProfile {
  const UserProfile._(
    this.id,
    this.name,
    this.version,
    this.avatarPath,
    this.avatarVersion,
  );

  factory UserProfile._decode(Json value) => UserProfile._(
    value['id'] as String,
    value['name'] as String,
    value['version'] as String,
    value['avatarPath'] as String?,
    value['avatarVersion'] as String?,
  );

  final String id;
  final String name;
  final String version;
  final String? avatarPath;
  final String? avatarVersion;

  Json get _json => {
    'id': id,
    'name': name,
    'version': version,
    'avatarPath': avatarPath,
    'avatarVersion': avatarVersion,
  };
}

class UsersClient {
  UsersClient._(this._host);
  final _WorkerHost _host;

  static final _get = (
    _PebbleRuntime runtime,
    (List<String>, UserFetchPolicy) input,
  ) => runtime.users.get(input.$1, input.$2);
  static final _watch = (_PebbleRuntime runtime, List<String> ids) =>
      runtime.users.watch(ids);
  static final _avatar = (
    _PebbleRuntime runtime,
    (UserProfile, UserFetchPolicy) input,
  ) => runtime.users.avatar(input.$1, input.$2);

  Future<UserProfile?> get(
    String id, {
    UserFetchPolicy policy = UserFetchPolicy.cacheFirst,
  }) async => (await getMany([id], policy: policy))[id];

  /// Returns visible records keyed by ID. Up to 50 distinct IDs per call.
  Future<Map<String, UserProfile>> getMany(
    Iterable<String> ids, {
    UserFetchPolicy policy = UserFetchPolicy.cacheFirst,
  }) => _host.call(
    _Operation(_get, (_profileIds(ids), policy), accountBound: true),
  );

  /// Observes local snapshots. Use get() to request a refresh.
  Stream<UserProfile?> watch(String id) =>
      watchMany([id]).map((profiles) => profiles[id]);

  Stream<Map<String, UserProfile>> watchMany(Iterable<String> ids) {
    final list = _profileIds(ids);
    return Stream.multi((listener) {
      final principal = _host.auth.value.$1?.principal;
      var ended = false;
      final profiles = _host
          .watch<Map<String, UserProfile>>(
            _Operation(_watch, list, accountBound: true),
          )
          .listen(
            (value) {
              if (!ended && _host.auth.value.$1?.principal == principal) {
                listener.add(value);
              }
            },
            onError: listener.addError,
            onDone: listener.close,
          );
      final session = _host.auth.stream.listen((state) {
        if (!ended && state.$1?.principal != principal) {
          ended = true;
          listener.add(const {});
          unawaited(profiles.cancel());
          listener.close();
        }
      });
      listener.onCancel = () async {
        ended = true;
        await profiles.cancel();
        await session.cancel();
      };
    });
  }

  /// Returns the versioned avatar using the signed transport.
  Future<Uint8List?> avatar(
    UserProfile profile, {
    UserFetchPolicy policy = UserFetchPolicy.cacheFirst,
  }) => _host.call(_Operation(_avatar, (profile, policy), accountBound: true));
}

final _profileId = RegExp(r'^[a-z0-9]{1,64}$');
final _profileVersion = RegExp(r'^[a-f0-9]{64}$');

List<String> _profileIds(Iterable<String> ids) {
  final result = ids.toSet().toList();
  if (result.length > 50 || result.any((id) => !_profileId.hasMatch(id))) {
    throw ArgumentError('Provide up to 50 valid user IDs');
  }
  return result;
}

const _profileFresh = Duration(minutes: 5);
const _profileOffline = Duration(hours: 24);
int _profileNow() => DateTime.now().millisecondsSinceEpoch;
typedef _CachedProfile = ({UserProfile profile, int checked});

class _RuntimeUsers {
  _RuntimeUsers(this._runtime);
  final _PebbleRuntime _runtime;
  final changes = StateStream(0);
  Future<void> _requests = Future.value();

  Future<Map<String, _CachedProfile>> _read(
    AccountDatabase db,
    List<String> ids,
  ) async => {
    for (final row in await db.command<List<Json>>('userProfiles', ids))
      row['id'] as String: (
        profile: UserProfile._decode(row),
        checked: row['checked'] as int,
      ),
  };

  Map<String, UserProfile> _available(
    Map<String, _CachedProfile> values,
    Duration maxAge,
  ) {
    final cutoff = _profileNow() - maxAge.inMilliseconds;
    return Map.unmodifiable({
      for (final item in values.entries)
        if (item.value.checked > cutoff) item.key: item.value.profile,
    });
  }

  Future<Map<String, UserProfile>> get(
    List<String> ids,
    UserFetchPolicy policy,
  ) {
    final generation = _runtime.auth.generation;
    if (policy == UserFetchPolicy.localOnly)
      return _get(ids, policy, generation);
    final result = _requests.then((_) => _get(ids, policy, generation));
    _requests = result.then<void>((_) {}, onError: (Object _, StackTrace _) {});
    return result;
  }

  Future<Map<String, UserProfile>> _get(
    List<String> ids,
    UserFetchPolicy policy,
    int generation,
  ) async {
    if (ids.isEmpty) return const {};
    _runtime._requireGeneration(generation);
    final store = policy != UserFetchPolicy.remoteOnly;
    final db = store ? (await _runtime._account()).db : null;
    final cached = db == null
        ? <String, _CachedProfile>{}
        : await _read(db, ids);
    _runtime._requireGeneration(generation);
    if (policy == UserFetchPolicy.localOnly)
      return _available(cached, _profileOffline);
    final fresh = policy == UserFetchPolicy.cacheFirst
        ? _available(cached, _profileFresh)
        : const <String, UserProfile>{};
    final fetch = ids.where((id) => !fresh.containsKey(id)).toSet();
    if (fetch.isEmpty) return fresh;

    final Json reply;
    try {
      reply = decodeObject(
        await _runtime.auth.send(
          'POST',
          'api/auth/v1/users/lookup',
          generation: generation,
          body: {
            'users': [
              for (final id in fetch)
                {
                  'id': id,
                  if (store && cached[id] != null)
                    'version': cached[id]!.profile.version,
                },
            ],
          },
        ),
      );
    } on Exception catch (error) {
      _runtime._requireGeneration(generation);
      final transient =
          error is SocketException ||
          error is http.ClientException ||
          error is TimeoutException ||
          (error is PebbleException &&
              ((error.status ?? 0) >= 500 || error.status == 429));
      final usable = _available(cached, _profileOffline);
      if (policy == UserFetchPolicy.cacheFirst &&
          transient &&
          usable.isNotEmpty)
        return usable;
      rethrow;
    }

    final updated = <String, UserProfile>{};
    final removed = <String>[];
    for (final raw in reply['users'] as List) {
      final item = object(raw);
      final id = item['id'] as String;
      if (!fetch.remove(id))
        throw const FormatException('Unexpected user lookup result');
      switch (item['status']) {
        case 'updated':
          final profile = UserProfile._decode(object(item['profile']));
          if (profile.id != id)
            throw const FormatException('Mismatched user profile');
          updated[id] = profile;
        case 'unchanged' when store && cached[id] != null:
          updated[id] = cached[id]!.profile;
        case 'unavailable':
          removed.add(id);
        default:
          throw const FormatException('Invalid user lookup result');
      }
    }
    if (fetch.isNotEmpty)
      throw const FormatException('Missing user lookup result');
    _runtime._requireGeneration(generation);
    if (store || removed.isNotEmpty) {
      final target = db ?? (await _runtime._account()).db;
      _runtime._requireGeneration(generation);
      await target.command<void>('storeProfiles', (
        removed,
        [
          if (store)
            for (final profile in updated.values) profile._json,
        ],
        _profileNow(),
      ));
      _runtime._requireGeneration(generation);
      changes.set(changes.value + 1);
    }
    return Map.unmodifiable({...fresh, ...updated});
  }

  Stream<Map<String, UserProfile>> watch(List<String> ids) =>
      Stream.multi((listener) {
        final generation = _runtime.auth.generation;
        Timer? expiry;
        var refresh = 0;
        Map<String, UserProfile>? previous;
        Future<void> snapshot() async {
          final ticket = ++refresh;
          expiry?.cancel();
          try {
            final db = (await _runtime._account()).db;
            final cached = await _read(db, ids);
            if (ticket != refresh) return;
            _runtime._requireGeneration(generation);
            final visible = _available(cached, _profileOffline);
            if (previous == null ||
                previous!.length != visible.length ||
                visible.entries.any(
                  (entry) =>
                      previous![entry.key]?.version != entry.value.version,
                )) {
              previous = visible;
              listener.add(visible);
            }
            if (visible.isNotEmpty) {
              final oldest = visible.keys
                  .map((id) => cached[id]!.checked)
                  .reduce((a, b) => a < b ? a : b);
              expiry = Timer(
                Duration(
                  milliseconds:
                      oldest + _profileOffline.inMilliseconds - _profileNow(),
                ),
                snapshot,
              );
            }
          } catch (error, stack) {
            if (ticket == refresh) listener.addError(error, stack);
          }
        }

        final subscription = changes.stream.listen(
          (_) => unawaited(snapshot()),
          onDone: listener.close,
        );
        listener.onCancel = () {
          refresh++;
          expiry?.cancel();
          return subscription.cancel();
        };
      });

  Future<Uint8List?> avatar(UserProfile profile, UserFetchPolicy policy) async {
    final version = profile.avatarVersion;
    if (version == null) return null;
    if (!_profileVersion.hasMatch(version) ||
        !_profileId.hasMatch(profile.id)) {
      throw ArgumentError('Invalid user avatar');
    }
    final generation = _runtime.auth.generation;
    final db = policy == UserFetchPolicy.remoteOnly
        ? null
        : (await _runtime._account()).db;
    if (policy == UserFetchPolicy.localOnly ||
        policy == UserFetchPolicy.cacheFirst) {
      final cached = await db!.command<Uint8List?>('userAvatar', (
        profile.id,
        version,
        _profileNow() - _profileOffline.inMilliseconds,
      ));
      _runtime._requireGeneration(generation);
      if (cached != null || policy == UserFetchPolicy.localOnly) return cached;
    }
    try {
      final bytes = await _runtime.auth.send(
        'GET',
        'api/auth/v1/users/${profile.id}/avatar/$version',
        generation: generation,
      );
      if (db != null && bytes.length <= 1 << 20) {
        await db.command<void>('storeUserAvatar', (profile.id, version, bytes));
      }
      _runtime._requireGeneration(generation);
      return bytes;
    } on PebbleException catch (error) {
      if (error.code == 'AVATAR_NOT_FOUND') return null;
      rethrow;
    }
  }
}

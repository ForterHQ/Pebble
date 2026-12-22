import 'dart:async';
import 'dart:convert';
import 'dart:math';

typedef Json = Map<String, Object?>;

enum PebbleEnvironment { development, production }

class PebbleException implements Exception {
  const PebbleException(
    this.code,
    this.message, {
    this.status,
    this.details,
    this.retryAfter,
  });

  final String code;
  final String message;
  final int? status;
  final Json? details;
  final Duration? retryAfter;

  @override
  String toString() => 'PebbleException($code): $message';
}

class PebbleOptions {
  PebbleOptions({
    required this.baseUrl,
    required this.environment,
    this.allowInsecureDevelopment = false,
    this.persistSession = true,
    this.includeDefaultStreams = true,
    this.connectionParameters = const {},
    this.appMetadata = const {},
    this.languages = const [],
    this.deviceFields = const {},
    this.onDiagnostic,
  }) {
    final secure = baseUrl.scheme == 'https';
    final local =
        baseUrl.scheme == 'http' &&
        environment == PebbleEnvironment.development &&
        allowInsecureDevelopment;
    if ((!secure && !local) ||
        baseUrl.host.isEmpty ||
        baseUrl.hasQuery ||
        baseUrl.hasFragment ||
        baseUrl.userInfo.isNotEmpty) {
      throw ArgumentError.value(
        baseUrl,
        'baseUrl',
        'Expected a Pebble HTTPS endpoint.',
      );
    }
  }

  final Uri baseUrl;
  final PebbleEnvironment environment;
  final bool allowInsecureDevelopment;
  final bool persistSession;
  final bool includeDefaultStreams;
  final Json connectionParameters;
  final Map<String, String> appMetadata;
  final List<String> languages;
  final Json deviceFields;
  final void Function(Json event)? onDiagnostic;

  void report(Json event) {
    try {
      onDiagnostic?.call(Map.unmodifiable(event));
    } catch (_) {
      // A diagnostic consumer cannot change an operation's outcome.
    }
  }

  String get namespace =>
      '${baseUrl.toString().replaceFirst(RegExp(r'/+$'), '')}|${environment.name}';

  Uri endpoint(String path, [Map<String, String>? params]) {
    final root = baseUrl.toString().replaceFirst(RegExp(r'/+$'), '');
    return Uri.parse('$root/$path').replace(queryParameters: params);
  }
}

Json object(Object? value) {
  if (value is Map<String, Object?>) return value;
  throw const FormatException('Expected a JSON object');
}

Json decodeObject(List<int> bytes) => object(jsonDecode(utf8.decode(bytes)));

final _random = Random.secure();

final installationIdPattern = RegExp(
  r'^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$',
);

String newInstallationId() {
  final bytes = List.generate(16, (_) => _random.nextInt(256));
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  final hex = bytes
      .map((value) => value.toRadixString(16).padLeft(2, '0'))
      .join();
  return '${hex.substring(0, 8)}-${hex.substring(8, 12)}-'
      '${hex.substring(12, 16)}-${hex.substring(16, 20)}-${hex.substring(20)}';
}

String randomToken([int bytes = 24]) =>
    base64UrlEncode(List.generate(bytes, (_) => _random.nextInt(256)))
        .replaceAll('=', '');

String newRecordId() {
  const alphabet = 'abcdefghijklmnopqrstuvwxyz0123456789';
  return List.generate(
    15,
    (_) => alphabet[_random.nextInt(alphabet.length)],
  ).join();
}

/// Delivers the current value and then every change to each listener.
class StateStream<T> {
  StateStream(this.value);
  T value;
  final _events = StreamController<T>.broadcast(sync: true);

  Stream<T> get stream => Stream.multi((listener) {
    final subscription = _events.stream.listen(
      listener.addSync,
      onError: listener.addErrorSync,
      onDone: listener.closeSync,
    );
    listener.addSync(value);
    listener.onCancel = subscription.cancel;
  });

  void set(T next) {
    value = next;
    if (!_events.isClosed) _events.add(next);
  }

  Future<void> close() => _events.close();
}

class Cancellation {
  final _done = Completer<void>();
  Future<void> get signal => _done.future;
  bool get cancelled => _done.isCompleted;
  void cancel() {
    if (!cancelled) _done.complete();
  }

  void check() {
    if (cancelled)
      throw const PebbleException('CANCELLED', 'Operation cancelled');
  }
}

Future<void> delayUntilCancelled(Duration duration, Cancellation stop) async {
  final done = Completer<void>();
  final timer = Timer(duration, done.complete);
  try {
    await Future.any([done.future, stop.signal]);
  } finally {
    timer.cancel();
  }
}

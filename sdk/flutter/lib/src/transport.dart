import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:crypto/crypto.dart';
import 'package:http/http.dart' as http;

import 'core.dart';

class RequestSigner {
  static Map<String, String> headers({
    required String method,
    required Uri uri,
    required List<int> body,
    required String key,
    required String keyId,
    required int created,
    required String nonce,
    String? authorization,
    String? contentType,
  }) {
    final keyBytes = base64Url.decode(base64Url.normalize(key));
    if (keyBytes.length != 32 || !RegExp(r'^[A-Za-z0-9_-]+$').hasMatch(keyId)) {
      throw const FormatException('Invalid Pebble signing credentials');
    }
    final rendered = uri.toString();
    final authorityEnd = rendered.indexOf('/', uri.scheme.length + 3);
    final encodedPath = authorityEnd == -1
        ? '/'
        : rendered.substring(authorityEnd).split('?').first;
    final digest = 'sha-256=:${base64Encode(sha256.convert(body).bytes)}:';
    final components = <String, String>{
      '@method': method.toUpperCase(),
      '@authority': uri.authority.toLowerCase(),
      '@path': encodedPath,
      '@query': '?${uri.query}',
      'content-digest': digest,
      if (authorization != null) 'authorization': authorization,
      if (contentType != null) 'content-type': contentType,
    };
    final fields = components.keys.map((name) => '"$name"').join(' ');
    final params =
        '($fields);created=$created;nonce="$nonce";keyid="$keyId"'
        ';alg="hmac-sha256";tag="sync-auth-v1"';
    final message = [
      for (final field in components.entries) '"${field.key}": ${field.value}',
      '"@signature-params": $params',
    ].join('\n');
    final signature = Hmac(sha256, keyBytes).convert(utf8.encode(message));
    return {
      'Content-Digest': digest,
      'Signature-Input': 'sig1=$params',
      'Signature': 'sig1=:${base64Encode(signature.bytes)}:',
    };
  }
}

class SigningSession {
  const SigningSession(this.token, this.keyId, this.key);
  final String token;
  final String keyId;
  final String key;
}

class Transport {
  Transport(this.options, this.client);

  final PebbleOptions options;
  final http.Client client;

  Future<http.StreamedResponse> send(
    String method,
    String path, {
    Map<String, String>? query,
    List<int>? bytes,
    SigningSession? session,
    bool bearer = true,
    String? accept,
    String? acceptEncoding,
    Cancellation? stop,
  }) async {
    stop?.check();
    final elapsed = Stopwatch()..start();
    final local = Cancellation();
    final uri = options.endpoint(path, query);
    final body = bytes ?? const [];
    final type = bytes == null ? null : 'application/json';
    final authorization = session == null || !bearer
        ? null
        : 'Bearer ${session.token}';
    final request =
        http.AbortableRequest(
            method,
            uri,
            abortTrigger: Future.any([
              local.signal,
              if (stop != null) stop.signal,
            ]),
          )
          ..followRedirects = false
          ..bodyBytes = body
          ..headers.addAll({
            'X-Sync-Environment': options.environment.name,
            if (options.languages.isNotEmpty)
              'Accept-Language': options.languages
                  .take(10)
                  .indexed
                  .map((part) {
                    final (index, language) = part;
                    return index == 0
                        ? language
                        : '$language;q=0.${10 - index}';
                  })
                  .join(', '),
            if (type != null) 'Content-Type': type,
            if (accept != null) 'Accept': accept,
            'Accept-Encoding': acceptEncoding ?? 'identity',
            if (authorization != null) 'Authorization': authorization,
            if (session != null)
              ...RequestSigner.headers(
                method: method,
                uri: uri,
                body: body,
                key: session.key,
                keyId: session.keyId,
                created: DateTime.now().millisecondsSinceEpoch ~/ 1000,
                nonce: randomToken(),
                contentType: type,
                authorization: authorization,
              ),
          });
    try {
      final response = await client
          .send(request)
          .timeout(const Duration(seconds: 30));
      options.report({
        'event': 'http.response',
        'method': method,
        'route': path,
        'status': response.statusCode,
        'duration_ms': elapsed.elapsedMilliseconds,
      });
      return response;
    } catch (_) {
      local.cancel();
      options.report({
        'event': 'http.error',
        'method': method,
        'route': path,
        'duration_ms': elapsed.elapsedMilliseconds,
      });
      rethrow;
    }
  }

  Future<Uint8List> read(
    http.StreamedResponse response, {
    int limit = 2 << 20,
  }) async {
    final successful = response.statusCode >= 200 && response.statusCode < 300;
    final cap = successful ? limit : 64 << 10;
    final bytes = BytesBuilder(copy: false);
    final stream =
        response.headers['content-encoding']?.toLowerCase().trim() == 'gzip'
        ? gzip.decoder.bind(response.stream)
        : response.stream;
    await for (final chunk in stream.timeout(const Duration(seconds: 30))) {
      if (bytes.length + chunk.length > cap) {
        if (!successful) break;
        throw const PebbleException(
          'RESPONSE_TOO_LARGE',
          'Server response exceeded the size limit',
        );
      }
      bytes.add(chunk);
    }
    final data = bytes.takeBytes();
    if (successful) return data;
    Json? details;
    try {
      details = decodeObject(data);
    } on FormatException {
      // HTTP failures may be generated by a reverse proxy.
    }
    final retry = response.headers['retry-after'];
    Duration? retryAfter;
    if (retry != null) {
      final seconds = int.tryParse(retry);
      if (seconds != null) {
        retryAfter = Duration(seconds: seconds.clamp(0, 3600));
      } else {
        try {
          final delay = HttpDate.parse(retry).difference(DateTime.now());
          if (!delay.isNegative) retryAfter = delay;
        } on FormatException {
          // Retryable failures use their normal backoff when the header is malformed.
        }
      }
    }
    throw PebbleException(
      details?['code'] as String? ?? 'HTTP_ERROR',
      details?['message'] as String? ?? 'HTTP ${response.statusCode}',
      status: response.statusCode,
      details: details,
      retryAfter: retryAfter,
    );
  }
}

List<int> jsonBytes(Object? value) => utf8.encode(jsonEncode(value));

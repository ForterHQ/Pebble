import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:pebble_flutter/src/core.dart';
import 'package:pebble_flutter/src/transport.dart';

void main() {
  test(
    'matches the existing Go, Swift, and Kotlin request signature fixture',
    () {
      final fixture = object(
        jsonDecode(
          File('../../testdata/request-signature-v1.json').readAsStringSync(),
        ),
      );
      final headers = RequestSigner.headers(
        method: fixture['method'] as String,
        uri: Uri.parse(fixture['url'] as String),
        body: utf8.encode(fixture['body'] as String),
        key: fixture['key'] as String,
        keyId: fixture['key_id'] as String,
        created: fixture['created'] as int,
        nonce: fixture['nonce'] as String,
        authorization: fixture['authorization'] as String,
        contentType: fixture['content_type'] as String,
      );
      expect(headers['Content-Digest'], fixture['content_digest']);
      expect(headers['Signature-Input'], fixture['signature_input']);
      expect(headers['Signature'], fixture['signature']);
    },
  );
}

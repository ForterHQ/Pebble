import 'dart:convert';
import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:integration_test/integration_test.dart';
import 'package:pebble_flutter/pebble_flutter.dart';

void main() {
  IntegrationTestWidgetsFlutterBinding.ensureInitialized();

  testWidgets('reuses the platform device ID in login requests', (_) async {
    const expected = String.fromEnvironment('PEBBLE_EXPECTED_DEVICE_ID');
    const report = bool.fromEnvironment('PEBBLE_PRINT_DEVICE_TEST_ID');
    final deviceIds = <String>[];
    final transport = MockClient((request) async {
      expect(request.url.path, endsWith('/password/login'));
      final fields = jsonDecode(request.body) as Json;
      deviceIds.add(fields['device_id'] as String);
      return http.Response('{"code":"LOGIN_FAILED","message":"Fixture"}', 401);
    });
    try {
      for (final server in ['first.example.test', 'second.example.test']) {
        final pebble = Pebble(
          PebbleOptions(
            baseUrl: Uri.https(server),
            environment: PebbleEnvironment.development,
            persistSession: false,
          ),
          httpClient: transport,
        );
        try {
          await expectLater(
            pebble.auth.loginWithPassword('device@example.test', 'fixture'),
            throwsA(
              isA<PebbleException>().having(
                (error) => error.code,
                'code',
                'LOGIN_FAILED',
              ),
            ),
          );
        } finally {
          await pebble.close();
        }
      }
      expect(deviceIds, hasLength(2));
      expect(deviceIds.last, deviceIds.first);
      final version = Platform.isAndroid ? 3 : 4;
      expect(
        deviceIds.first,
        matches(
          '^[0-9a-f]{8}-[0-9a-f]{4}-$version[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\$',
        ),
      );
      if (expected.isNotEmpty) expect(deviceIds.first, expected);
      if (report) debugPrint('Pebble test device ID: ${deviceIds.first}');
    } finally {
      transport.close();
    }
  });
}

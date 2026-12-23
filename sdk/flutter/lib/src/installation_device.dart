import 'dart:io';

import 'package:flutter/services.dart';

import 'auth.dart';
import 'core.dart';

const _channel = MethodChannel('pebble_flutter/device');
const _keychainKey = 'pebble.device.v1.id';
const _unavailable = PebbleException(
  'DEVICE_ID_UNAVAILABLE',
  'Could not read this app’s Pebble device ID',
);

Future<String>? _resolved;

Future<String> platformDeviceId() =>
    _resolved ??= Future.sync(_load).whenComplete(() {
      _resolved = null;
    });

Future<String> _load() async {
  try {
    if (Platform.isAndroid) {
      final id = await _channel.invokeMethod<String>('getDeviceId');
      if (id == null) throw _unavailable;
      return id;
    }
    if (Platform.isIOS) {
      const keychain = SecureSessionStore();
      final existing = await keychain.read(_keychainKey);
      if (existing != null) {
        if (!installationIdPattern.hasMatch(existing)) throw _unavailable;
        return existing;
      }
      final id = newInstallationId();
      await keychain.write(_keychainKey, id);
      return id;
    }
    throw const PebbleException(
      'DEVICE_ID_UNAVAILABLE',
      'Provide a Pebble device ID for this platform',
    );
  } on PlatformException {
    throw _unavailable;
  } on MissingPluginException {
    throw _unavailable;
  }
}

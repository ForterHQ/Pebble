package com.pebble.flutter;

import android.content.Context;
import android.provider.Settings;

import java.nio.charset.StandardCharsets;
import java.util.UUID;

import io.flutter.embedding.engine.plugins.FlutterPlugin;
import io.flutter.plugin.common.MethodChannel;

public final class PebbleDevicePlugin implements FlutterPlugin {
    private MethodChannel channel;

    @Override
    public void onAttachedToEngine(FlutterPluginBinding binding) {
        Context context = binding.getApplicationContext();
        channel = new MethodChannel(binding.getBinaryMessenger(), "pebble_flutter/device");
        channel.setMethodCallHandler((call, result) -> {
            if (!call.method.equals("getDeviceId")) {
                result.notImplemented();
                return;
            }

            String androidId = Settings.Secure.getString(
                    context.getContentResolver(), Settings.Secure.ANDROID_ID);
            if (androidId == null || androidId.isEmpty()) {
                result.error("DEVICE_ID_UNAVAILABLE", "Android ID is unavailable", null);
                return;
            }

            // Use the same application scope as the native Android SDK.
            String scope = "com.pebble.sdk:" + context.getPackageName() + ":" + androidId;
            result.success(UUID.nameUUIDFromBytes(scope.getBytes(StandardCharsets.UTF_8)).toString());
        });
    }

    @Override
    public void onDetachedFromEngine(FlutterPluginBinding binding) {
        channel.setMethodCallHandler(null);
        channel = null;
    }
}

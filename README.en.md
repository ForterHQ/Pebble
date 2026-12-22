# Pebble

English · [简体中文](README.md)

**An offline-first backend in a single executable.**

Pebble is a self-hosted, open-source Go backend with embedded Turso, bidirectional sync, user authentication, JavaScript cloud methods, and a built-in admin dashboard. Run one command to start the backend, with no separate database server or dashboard to deploy.

Use the Swift, Kotlin, or Flutter SDK to let users read and write to local SQLite while offline. When a device reconnects, the SDK uploads queued writes and downloads changes the user is authorized to see.

## Features

- **Bidirectional sync.** Mobile clients keep application data and a transaction queue in SQLite. The server captures changes from Turso and sends updates and checkpoints over an NDJSON stream. The iOS and Android SDKs share a Go sync engine.
- **Collections and permissions.** Define schemas and CRUD permissions in the admin console. Publish Pebble Sync Streams to control which rows and columns reach devices. Clients can subscribe with application-specific parameters.
- **Authentication and sessions.** Pebble supports email and password, email verification codes, and Sign in with Apple. The SDKs restore and refresh sessions. A foreground SSE connection can receive account events.
- **Development and production.** One instance hosts independent Development and Production environments with shared admin identities. Verify collection schemas in Development before deploying them to Production.
- **Application logic.** Write, test, and publish JavaScript cloud methods in the admin console. Grant each method access to the collections it needs. Writes in a single invocation share a transaction. Write methods can use `requestId` to support retries. Go extensions can also register lifecycle hooks.

## Start the server

If you have the `pebble` executable, run `./pebble serve` and open the [admin dashboard](http://127.0.0.1:8090/_/). The server stores runtime data in `./_db` by default.

To build from source, install Go 1.26, Make, and a C compiler for CGO.

```sh
git clone https://github.com/ForterHQ/Pebble.git
cd Pebble
make build
./bin/pebble serve
```

1. Open the [admin console](http://127.0.0.1:8090/_/) and create the first superuser when prompted.
2. In the Development environment, create your collections and configure their API rules.
3. Open **Collections → Edit collection → API rules → Sync rules** in the Chinese-language admin console. Enable and publish the streams your clients need. Sync starts disabled for new collections.
4. Run a mobile demo, sign in with a test account, and enable sync. Try editing offline and reconnecting to see queued writes synchronize.

| Setting | Purpose |
| --- | --- |
| `--http` / `PEBBLE_HTTP_ADDR` | Sets the listen address. The flag takes precedence. The default is `127.0.0.1:8090`. For testing on a physical device over a LAN, listen on `0.0.0.0:8090` and point the app to the development machine’s LAN address. |
| `PEBBLE_DATA_DIR` | Sets the data directory. The default is `./_db`. Start with an empty directory for a new deployment. |
| `PEBBLE_SYNC_STREAMS` | Loads sync rules from a YAML file. File-managed rules are read-only in the admin console. |

## Run the mobile demos

**iOS** requires macOS, Xcode, and Swift 6.1 or later. The demo targets iOS 17 or later. From the repository root, run `make build-sync-apple` to generate the XCFramework. Open `dome/ios/SyncDemo.xcodeproj` in Xcode. Select your own signing team when running on a physical device. The Swift SDK uses GRDB to query, observe, and write local SQLite data. See the [Swift SDK guide](sdk/ios/README.md).

**Android** runs from `dome/android/` in Android Studio. Building requires JDK 17, Go 1.26, Android SDK 36, and NDK `28.2.13676358`. The app supports API 26 and later. The debug demo defaults to `http://10.0.2.2:8090` in the emulator. See the [Android SDK guide](sdk/android/README.md).

**Flutter** runs from `dome/flutter/`. The Dart SDK connects directly to Pebble HTTP and exposes SQLite query snapshots as streams after commits. See the [Flutter SDK guide](sdk/flutter/README.md) and [demo setup](dome/flutter/README.md).

The to-do demos use the `todos` and `tags` collections and their corresponding streams. Configure those collections and streams as described in the SDK guides to connect all three apps to the same Development environment.

## Repository layout

| Path | Purpose |
| --- | --- |
| [`server/cmd/pebble`](server/cmd/pebble) | Go server entry point and routing for the environments and shared admin domain. |
| [`server/sync`](server/sync) | Sync service, protocol, rules, and the shared mobile sync engine. |
| [`server/pebble`](server/pebble) | Server application core and bundled admin console. |
| [`sdk/`](sdk) · [`dome/`](dome) | Swift, Kotlin, and Flutter SDKs and their demo apps. |
| [`business/`](business) | JavaScript cloud method examples, type declarations, and Go extension guidance. |

## Documentation and tests

- [Project architecture](docs/Pebble项目总体方案.md) · [Admin console guide](docs/管理后台使用手册.md)
- [Implementation and sync protocol](docs/当前实现与协议.md) · [Cloud method development guide](docs/云方法开发手册.md)

The linked technical guides are in Chinese.

```sh
make test        # Run Go tests
make test-swift  # Build the XCFramework and run Swift tests; requires Xcode
make test-e2e    # Test Swift, HTTP, Turso, and local SQLite with temporary data; requires Xcode and Python 3
make test-flutter
make test-flutter-e2e
```

## License

Pebble’s original code is released under the [MIT License](LICENSE). Bundled third-party code and assets retain their own licenses and attributions. See [Third-party notices](THIRD_PARTY_NOTICES.md).

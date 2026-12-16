# Pebble Server

Pebble is a Go platform server for applications that need authentication, configurable data collections, realtime delivery, and an embedded Chinese management console. The server is built from the source in this repository as a single executable and uses the Turso Go database engine through the Pebble storage adapter.

## Run the platform

From the repository root:

```sh
go run -tags no_default_driver ./server/cmd/pebble serve --http=127.0.0.1:8090
```

Use `serve --http=HOST:PORT` to set the listen address. Without `--http`, Pebble uses `PEBBLE_HTTP_ADDR` or defaults to `127.0.0.1:8090`. Set `PEBBLE_DATA_DIR` to change the data directory. One process hosts the shared system environment, Development, and Production. Administrator accounts are shared, while user accounts and application data are isolated between Development and Production.

Build a standalone executable with:

```sh
go build -o bin/pebble ./server/cmd/pebble
```

## Extend the platform

Create JavaScript cloud methods in the Pebble console. Configure the input and collection permissions, test as a Development user, publish, and promote the same version to Production. Application calls run as the authenticated user. Writes within an invocation share one transaction. See [Cloud methods](../../business/README.md) for the database API and an example.

Platform lifecycle integrations use `modules.Platform.On` and can pass that registry to `platform.Options.Extensions`.

## Database schema deployment

Create and edit collections in Development. The Chinese management console provides a per-module schema deployment flow that compares custom collections and non-system fields added to the shared `users` collection, then applies allowed additive changes to Production. Production data and records are not copied. Deleting or changing a structure already deployed to Production is blocked in Development; system tables and system fields are owned by server migrations.

## Development checks

Run the Go test suite from the repository root:

```sh
go test ./server/...
```

The Swift client SDK and embedded management console have their own package-level checks in `sdk/ios/` and `server/pebble/ui/`.

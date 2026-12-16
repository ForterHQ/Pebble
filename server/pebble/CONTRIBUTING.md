# Contributing to Pebble

Pebble is maintained in this repository as a platform server, an embedded Chinese management console, and a Swift client SDK. Keep platform infrastructure under `server/`, optional business extensions under `business/`, and iOS code under `ios/`.

## Local development

Start the server from the repository root:

```sh
go run ./server/cmd/pebble
```

Run the backend checks with:

```sh
go test ./server/...
```

Build the embedded management console from `server/pebble/ui/` with:

```sh
npm install
npm run build
```

Run the Swift SDK checks from `sdk/ios/` with:

```sh
swift test
```

## Extension design

Do not add application-specific business behavior to the platform defaults. Implement opt-in extensions under `business/` and register them explicitly in the server entry point. Use the typed lifecycle event enum through `Platform.On` and expose client-callable server operations through `Platform.Method`.

Changes to shared users, environment isolation, authentication, schema deployment, storage, or the management console should include focused tests for the affected behavior. Schema deployment must preserve Production records and must reject destructive changes to structures already deployed there.

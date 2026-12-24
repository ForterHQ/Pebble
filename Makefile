.PHONY: build test test-swift test-e2e test-rust build-sync-apple

build:
	go build -tags no_default_driver -o bin/pebble ./server/cmd/pebble
	mkdir -p bin/server/pebble
	cp LICENSE THIRD_PARTY_NOTICES.md bin/
	cp server/pebble/LICENSE.md server/pebble/SYNC_PLATFORM_FORK.md bin/server/pebble/

test:
	go test -tags no_default_driver ./...

build-sync-apple:
	./sdk/rust/build-native.sh apple sdk/ios

test-swift: build-sync-apple
	swift test --package-path sdk/ios

test-e2e:
	python3 scripts/e2e.py

test-rust:
	python3 sdk/rust/check-harmony-models.py
	cargo test --locked --manifest-path sdk/rust/Cargo.toml --workspace --all-features

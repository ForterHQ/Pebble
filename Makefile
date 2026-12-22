.PHONY: build test test-swift test-e2e test-flutter test-flutter-e2e build-sync-apple

build:
	go build -tags no_default_driver -o bin/pebble ./server/cmd/pebble
	mkdir -p bin/server/pebble
	cp LICENSE THIRD_PARTY_NOTICES.md bin/
	cp server/pebble/LICENSE.md server/pebble/SYNC_PLATFORM_FORK.md bin/server/pebble/

test:
	go test -tags no_default_driver ./...

build-sync-apple:
	./sdk/ios/build-native.sh

test-swift: build-sync-apple
	swift test --package-path sdk/ios

test-e2e:
	python3 scripts/e2e.py

test-flutter:
	cd sdk/flutter && flutter test
	cd sdk/flutter_wechat && flutter test
	cd dome/flutter && flutter test

test-flutter-e2e:
	python3 scripts/e2e.py --flutter

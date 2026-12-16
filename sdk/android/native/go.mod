module pebble/sdk/android/native

go 1.26.0

require (
	golang.org/x/mobile v0.0.0-20261210021432-8278c22f72ca
	pebble v0.0.0
)

require (
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/mattn/go-sqlite3 v1.14.42 // indirect
	go.mongodb.org/mongo-driver/v2 v2.4.1 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
)

replace pebble => ../../..

replace github.com/pebble/pebble => ../../../server/pebble

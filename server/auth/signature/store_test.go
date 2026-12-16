package signature

import (
	"testing"
	"time"

	"github.com/pebble/pebble"
	"pebble/server/storage/tursodb"
)

func TestPersistentNonceStore(t *testing.T) {
	dir := t.TempDir()
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: dir, DBConnect: tursodb.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.ResetBootstrapState() }()
	store := PersistentStore{App: app}
	if err := store.Init(); err != nil {
		t.Fatal(err)
	}
	expiry := time.Unix(1700000300, 0)
	if ok, err := store.ConsumeNonce("key", "nonce", expiry); err != nil || !ok {
		t.Fatalf("first use: %v %v", ok, err)
	}
	if ok, err := store.ConsumeNonce("key", "nonce", expiry); err != nil || ok {
		t.Fatalf("replay: %v %v", ok, err)
	}
	if err := app.ResetBootstrapState(); err != nil {
		t.Fatal(err)
	}
	app = pebble.NewWithConfig(pebble.Config{DefaultDataDir: dir, DBConnect: tursodb.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	store.App = app
	if ok, err := store.ConsumeNonce("key", "nonce", expiry); err != nil || ok {
		t.Fatalf("replay after restart: %v %v", ok, err)
	}
	if err := store.PurgeExpired(expiry); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.ConsumeNonce("key", "nonce", expiry); err != nil || ok {
		t.Fatalf("boundary: %v %v", ok, err)
	}
	if err := store.PurgeExpired(expiry.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.ConsumeNonce("key", "nonce", expiry); err != nil || !ok {
		t.Fatalf("after expiration: %v %v", ok, err)
	}
}

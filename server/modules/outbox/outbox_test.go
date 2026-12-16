package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/pebble/pebble"
	"pebble/server/modules"
	"pebble/server/storage/tursodb"
)

func testApp(t *testing.T) *pebble.Pebble {
	t.Helper()
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: filepath.Join(t.TempDir(), "system"), DBConnect: tursodb.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := Initialize(app); err != nil {
		t.Fatal(err)
	}
	return app
}

func TestDrainRemovesSuccessfullyDeliveredEvent(t *testing.T) {
	app := testApp(t)
	registry := modules.NewPlatform()
	calls := 0
	if err := registry.On(modules.EventUserRegistered,
		func(_ context.Context, event modules.Event) error {
			calls++
			if event.User.ID != "user-1" || event.User.Environment != "development" {
				t.Fatalf("unexpected event user: %#v", event.User)
			}
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(app, registry, modules.Event{
		Name: "auth.user.registered", User: modules.User{ID: "user-1", Environment: "development"}, Payload: json.RawMessage(`{"id":"user-1"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := Drain(app, registry, 10); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := app.DB().NewQuery(`SELECT COUNT(*) FROM _pebble_event_outbox`).Row(&remaining); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || remaining != 0 {
		t.Fatalf("expected one delivery and empty queue, calls=%d remaining=%d", calls, remaining)
	}
}

func TestDrainKeepsFailedEventForRetry(t *testing.T) {
	app := testApp(t)
	registry := modules.NewPlatform()
	if err := registry.On(modules.EventUserRegistered, func(context.Context, modules.Event) error { return errors.New("temporarily unavailable") }); err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(app, registry, modules.Event{
		Name: "auth.user.registered", User: modules.User{ID: "user-2", Environment: "production"}, Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := Drain(app, registry, 10); err == nil {
		t.Fatal("expected failed handler to be reported")
	}
	var remaining, attempts int
	if err := app.DB().NewQuery(`SELECT COUNT(*),COALESCE(MAX(attempts),0) FROM _pebble_event_outbox`).Row(&remaining, &attempts); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 || attempts != 1 {
		t.Fatalf("failed event was not retained for retry: remaining=%d attempts=%d", remaining, attempts)
	}
}

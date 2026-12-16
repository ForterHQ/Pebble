package auth

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/pebble/pebble"
	"pebble/server/modules"
	"pebble/server/modules/outbox"
	"pebble/server/storage/tursodb"
)

func TestUserRegistrationHandlersUseEnumAndDurableAfterPhase(t *testing.T) {
	registry := modules.NewPlatform()
	beforeCalled, afterCalled := false, false
	if err := registry.On(modules.EventUserRegistering, func(_ context.Context, event modules.Event) error {
		beforeCalled = true
		if event.User.Environment != "development" || !json.Valid(event.Payload) {
			t.Fatalf("unexpected before event: %#v", event)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := registry.On(modules.EventUserRegistered, func(_ context.Context, event modules.Event) error {
		afterCalled = true
		if event.User.ID == "" || event.User.Environment != "development" {
			t.Fatalf("unexpected after event: %#v", event)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: filepath.Join(t.TempDir(), "data"), DBConnect: tursodb.Connect})
	service, err := InstallWithExtensions(app, "development", registry)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ResetBootstrapState()

	created, err := service.newUser(app, "registered", "Ada")
	if err != nil {
		t.Fatal(err)
	}
	if !beforeCalled || afterCalled {
		t.Fatalf("expected before hook inline and after hook queued, before=%v after=%v", beforeCalled, afterCalled)
	}
	var queued int
	if err := app.DB().NewQuery(`SELECT COUNT(*) FROM _pebble_event_outbox WHERE event_name='auth.user.registered'`).Row(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("expected registered event in durable outbox, found %d", queued)
	}
	if err := outbox.Drain(app, registry, 10); err != nil {
		t.Fatal(err)
	}
	if !afterCalled {
		t.Fatal("after registration hook was not delivered")
	}
	_ = created
}

func TestUserRegistrationBeforeHookCanRejectCreation(t *testing.T) {
	registry := modules.NewPlatform()
	if err := registry.On(modules.EventUserRegistering, func(context.Context, modules.Event) error { return errors.New("registration denied") }); err != nil {
		t.Fatal(err)
	}
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: filepath.Join(t.TempDir(), "data"), DBConnect: tursodb.Connect})
	service, err := InstallWithExtensions(app, "development", registry)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ResetBootstrapState()
	if _, err := service.newUser(app, "registered", "Denied"); err == nil {
		t.Fatal("before hook should reject the user creation")
	}
	count, err := app.CountRecords("users")
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rejected registration created %d users", count)
	}
}

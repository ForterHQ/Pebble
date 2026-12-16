package store

import (
	"encoding/json"
	"testing"

	"github.com/pebble/pebble"
	"pebble/server/storage/tursodb"
)

func TestInitializeOnTurso(t *testing.T) {
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ResetBootstrapState()
	if err := Initialize(app); err != nil {
		t.Fatal(err)
	}
	if err := Initialize(app); err != nil {
		t.Fatalf("second initialization: %v", err)
	}
	var count int
	if err := app.DB().NewQuery(`SELECT count(*) FROM _auth_providers WHERE enabled = 1 AND key = 'email'`).Row(&count); err != nil || count != 1 {
		t.Fatalf("default email: %d %v", count, err)
	}
	if err := app.DB().NewQuery(`SELECT count(*) FROM _auth_providers WHERE enabled = 1 AND key != 'email'`).Row(&count); err != nil || count != 0 {
		t.Fatalf("unexpected providers: %d %v", count, err)
	}
	if _, err := app.DB().NewQuery(`INSERT INTO _auth_identities(id,user_id,provider,namespace,subject_normalized,created_at) VALUES ('i1','u1','email','email','a@example.com',1)`).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().NewQuery(`INSERT INTO _auth_identities(id,user_id,provider,namespace,subject_normalized,created_at) VALUES ('i2','u2','email','email','a@example.com',1)`).Execute(); err == nil {
		t.Fatal("same identity assigned to two users")
	}
	if _, err := app.DB().NewQuery(`INSERT INTO _auth_identities(id,user_id,provider,namespace,subject_normalized,created_at) VALUES ('i3','u1','email','email','other@example.com',1)`).Execute(); err == nil {
		t.Fatal("multiple email identities assigned to same user")
	}
	if _, err := app.DB().NewQuery(`INSERT INTO _auth_refresh_tokens(token_hash,session_id,issued_at) VALUES (x'01','s1',1)`).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().NewQuery(`INSERT INTO _auth_refresh_tokens(token_hash,session_id,issued_at) VALUES (x'02','s1',1)`).Execute(); err == nil {
		t.Fatal("multiple current refresh tokens allowed")
	}
}

func TestInitializeCreatesCurrentDeviceSchema(t *testing.T) {
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ResetBootstrapState()
	if err := Initialize(app); err != nil {
		t.Fatal(err)
	}
	deviceColumns := []struct {
		Name string `db:"name"`
	}{}
	if err := app.DB().NewQuery(`PRAGMA table_info('_auth_devices')`).All(&deviceColumns); err != nil {
		t.Fatal(err)
	}
	for _, column := range deviceColumns {
		if column.Name == "custom_name" || column.Name == "name" {
			t.Fatalf("device display name column %q must not exist", column.Name)
		}
	}
}

func TestInitializeCutsOverLegacySessionTablesAndPreservesAccounts(t *testing.T) {
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ResetBootstrapState()
	if err := Initialize(app); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().NewQuery(`UPDATE _auth_settings SET policy=json_set(policy,'$.access_seconds',600,'$.idle_seconds',2592000,'$.absolute_seconds',7776000) WHERE id='default'`).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().NewQuery(`ALTER TABLE _auth_sessions ADD COLUMN absolute_expires_at INTEGER`).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := Initialize(app); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := app.DB().NewQuery(`SELECT policy FROM _auth_settings WHERE id='default'`).Row(&raw); err != nil {
		t.Fatal(err)
	}
	var policy map[string]any
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		t.Fatal(err)
	}
	if policy["access_seconds"] != float64(3600) || policy["idle_seconds"] != float64(0) || policy["absolute_seconds"] != float64(0) {
		t.Fatalf("session policy after cutover: %s", raw)
	}
	var legacyColumns int
	if err := app.DB().NewQuery(`SELECT count(*) FROM pragma_table_info('_auth_sessions') WHERE name='absolute_expires_at'`).Row(&legacyColumns); err != nil {
		t.Fatal(err)
	}
	if legacyColumns != 0 {
		t.Fatal("legacy session column remains after cutover")
	}
	var providers int
	if err := app.DB().NewQuery(`SELECT count(*) FROM _auth_providers WHERE key='email'`).Row(&providers); err != nil || providers != 1 {
		t.Fatalf("authentication configuration was not preserved: count=%d err=%v", providers, err)
	}
}

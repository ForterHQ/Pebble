package platform

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/pocketbase/dbx"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"pebble/server/auth/credentials"
	"pebble/server/auth/signature"
	"sync"
	"testing"
	"time"

	"github.com/pebble/pebble"
	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
	"pebble/server/storage/tursodb"
)

func testApp(t *testing.T, mode string, production ...core.App) (core.App, http.Handler) {
	t.Helper()
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	options := Options{Mode: mode}
	if len(production) > 0 {
		options.CloudProduction = production[0]
	}
	if err := Install(app, options); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = app.OnTerminate().Trigger(&core.TerminateEvent{App: app}, func(e *core.TerminateEvent) error { return nil })
		_ = app.ResetBootstrapState()
	})
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	e := &core.ServeEvent{App: app, Router: r, Server: &http.Server{}}
	if err := app.OnServe().Trigger(e); err != nil {
		t.Fatal(err)
	}
	mux, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return app, mux
}
func createTestCollection(t *testing.T, app core.App, name string, fields ...core.Field) {
	t.Helper()
	collection := core.NewBaseCollection(name)
	collection.Fields.Add(fields...)
	ensureCreatedByField(collection)
	signedIn := "@request.auth.id != '' && @request.auth.collectionName = 'users'"
	owned := signedIn + " && _created_by = @request.auth.id"
	update := owned + " && @request.body._created_by:changed = false"
	collection.ListRule = &signedIn
	collection.ViewRule = &signedIn
	collection.CreateRule = &signedIn
	collection.UpdateRule = &update
	collection.DeleteRule = &owned
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
}

func createTestNotes(t *testing.T, app core.App) {
	t.Helper()
	createTestCollection(t, app, "notes", &core.TextField{Name: "title"}, &core.BoolField{Name: "done"})
}

func user(t *testing.T, app core.App, col string) *core.Record {
	t.Helper()
	c, err := app.FindCollectionByNameOrId(col)
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(c)
	r.Set("email", fmt.Sprintf("%x@example.com", func() []byte {
		b := make([]byte, 12)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		return b
	}()))
	if col == "_superusers" {
		r.SetPassword("test-password-12345")
	} else {
		r.Set("account_type", "registered")
		r.Set("status", "active")
	}
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	return r
}
func request(t *testing.T, h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "https://example.com"+path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", token)
	}
	if fixture, ok := fixtureTokens.Load(token); ok {
		f := fixture.(testCredential)
		r.Header.Set("Authorization", "Bearer "+token)
		if err := signature.Sign(r, f.id, f.key, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestRetiredEndpointsAreUnavailable(t *testing.T) {
	app, handler := testApp(t, "development")
	token, err := user(t, app, "_superusers").NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []struct{ method, path string }{
		{"GET", "/api/sync/v1/schema"},
		{"GET", "/api/sync/v1/admin/history"},
		{"POST", "/api/sync/v1/admin/preview"},
		{"POST", "/api/sync/v1/admin/deploy"},
		{"POST", "/api/sync/v1/development/schema"},
		{"GET", "/api/realtime"},
		{"POST", "/api/realtime"},
		{"GET", "/api/oauth2-redirect"},
		{"POST", "/api/oauth2-redirect"},
	} {
		response := request(t, handler, endpoint.method, endpoint.path, token, nil)
		if response.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d %s", endpoint.method, endpoint.path, response.Code, response.Body)
		}
	}
}

func TestCreatedBySystemFieldCannotBeAltered(t *testing.T) {
	app, _ := testApp(t, "development")
	createTestNotes(t, app)
	collection, err := app.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(collection)
	if err != nil {
		t.Fatal(err)
	}
	incoming := new(core.Collection)
	if err := json.Unmarshal(data, incoming); err != nil {
		t.Fatal(err)
	}
	incoming.Fields.GetByName(CreatedByField).SetHidden(false)
	if err := validateCreatedByFieldUpdate(app, incoming); err == nil {
		t.Fatal("system creator field visibility change was accepted")
	}

	if err := json.Unmarshal(data, incoming); err != nil {
		t.Fatal(err)
	}
	name := createdByIndexName(collection.Name)
	incoming.AddIndex(name, false, "title", "")
	if err := validateCreatedByFieldUpdate(app, incoming); err == nil {
		t.Fatal("system creator index was allowed to index the wrong field")
	}

	if _, err := app.DB().NewQuery("DROP INDEX " + app.DB().QuoteSimpleColumnName(name)).Execute(); err != nil {
		t.Fatal(err)
	}
	if err := ensureExistingCreatedByFields(app); err != nil {
		t.Fatal(err)
	}
	indexes, err := app.TableIndexes(collection.Name)
	if err != nil || !isCreatedByIndex(indexes[name]) {
		t.Fatalf("system creator index not restored: %v, %v", indexes, err)
	}
}

func TestUsersBuiltInFieldsAllowOnlyExtensionSchema(t *testing.T) {
	app, h := testApp(t, "development")
	admin := user(t, app, "_superusers")
	token, err := admin.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.Fields.Add(&core.TextField{Name: "department", Max: 120})
	w := request(t, h, http.MethodPatch, "/api/collections/"+users.Id, token, users)
	if w.Code != http.StatusOK {
		t.Fatalf("adding user extension field: %d %s", w.Code, w.Body.String())
	}
	updated, err := app.FindCollectionByNameOrId("users")
	if err != nil || updated.Fields.GetByName("department") == nil {
		t.Fatalf("extension field was not saved: %v", err)
	}
	name, ok := updated.Fields.GetByName("name").(*core.TextField)
	if !ok {
		t.Fatal("missing built-in name field")
	}
	name.Max = 120
	w = request(t, h, http.MethodPatch, "/api/collections/"+updated.Id, token, updated)
	if w.Code != http.StatusForbidden {
		t.Fatalf("editing built-in user field status: %d %s", w.Code, w.Body.String())
	}
}

func TestProductionSchemaGates(t *testing.T) {
	app, h := testApp(t, "production")
	token, err := user(t, app, "_superusers").NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	w := request(t, h, "POST", "/api/collections", token, map[string]any{"name": "bypass", "type": "base"})
	if w.Code != 403 {
		t.Fatalf("collection bypass %d %s", w.Code, w.Body.String())
	}
	w = request(t, h, "PUT", "/api/collections/import", token, map[string]any{"collections": []any{}})
	if w.Code != 403 {
		t.Fatalf("import bypass %d %s", w.Code, w.Body.String())
	}
	w = request(t, h, "GET", "/admin", "", nil)
	if w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != "/_/#/settings/sync-platform" {
		t.Fatal("admin must redirect to the Pebble settings page")
	}
}

type testCredential struct {
	id  string
	key []byte
}

var fixtureTokens sync.Map

func testToken(t *testing.T, app core.App, u *core.Record) (string, error) {
	t.Helper()
	key := make([]byte, 32)
	_, err := rand.Read(key)
	if err != nil {
		return "", err
	}
	id := fmt.Sprintf("%x", key[:16])
	token := id + id
	master, err := os.ReadFile(filepath.Join(app.DataDir(), "auth-master.key"))
	if err != nil {
		return "", err
	}
	ring := credentials.KeyRing{Current: 1, Keys: map[byte][]byte{1: master}}
	encrypted, err := ring.Encrypt(key, []byte("session:"+id))
	if err != nil {
		return "", err
	}
	now := time.Now().Unix()
	deviceID := "device-" + id
	_, err = app.DB().NewQuery(`INSERT INTO _auth_devices(id,user_id,device_key_hash,platform,model,os_version,app_version,app_build,first_seen_at,last_seen_at) VALUES({:id},{:u},{:hash},'test','Fixture','1','1','1',{:now},{:now})`).Bind(dbx.Params{"id": deviceID, "u": u.Id, "hash": func() []byte { h := sha256.Sum256([]byte(deviceID)); return h[:] }(), "now": now}).Execute()
	if err != nil {
		return "", err
	}
	_, err = app.DB().NewQuery(`INSERT INTO _auth_sessions(id,user_id,keyid,signing_key_encrypted,device_id,created_at,last_seen_at,refreshed_at) VALUES({:id},{:u},{:id},{:key},{:device},{:now},{:now},{:now})`).Bind(dbx.Params{"id": id, "u": u.Id, "key": encrypted, "device": deviceID, "now": now}).Execute()
	if err != nil {
		return "", err
	}
	_, err = app.DB().NewQuery(`INSERT INTO _auth_access_tokens(token_hash,session_id,issued_at,expires_at) VALUES({:hash},{:s},{:now},{:expiry})`).Bind(dbx.Params{"hash": func() []byte { h := sha256.Sum256([]byte(token)); return h[:] }(), "s": id, "now": now, "expiry": now + 3600}).Execute()
	fixtureTokens.Store(token, testCredential{id, key})
	return token, err
}

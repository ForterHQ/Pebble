package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"

	"pebble/server/sync/protocol"
)

func TestCreateCollectionWithSyncRules(t *testing.T) {
	app, handler := testApp(t, "development")
	admin, err := user(t, app, "_superusers").NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}

	res := request(t, handler, http.MethodGet, "/api/collections/meta/scaffolds", admin, nil)
	var scaffolds map[string]*core.Collection
	if err := json.Unmarshal(res.Body.Bytes(), &scaffolds); res.Code != http.StatusOK || err != nil {
		t.Fatalf("scaffolds %d: %s (%v)", res.Code, res.Body, err)
	}
	if f := scaffolds[core.CollectionTypeBase].Fields.GetByName(CreatedByField); f == nil || !f.GetSystem() {
		t.Fatal("base scaffold is missing its managed creation field")
	}
	if f := scaffolds[core.CollectionTypeAuth].Fields.GetByName(CreatedByField); f != nil {
		t.Fatal("auth scaffold contains the managed creation field")
	}

	const name = "draft_notes"
	rule := map[string]any{
		"enabled": true, "query": "SELECT id, draft_notes.missing FROM draft_notes", "auto_subscribe": false, "priority": 1,
	}
	payload := map[string]any{"name": name, "type": "base", "fields": scaffolds[core.CollectionTypeBase].Fields, "syncRules": rule}
	res = request(t, handler, http.MethodPost, "/api/collections", admin, payload)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "validation_sync_rules") {
		t.Fatalf("invalid create %d: %s", res.Code, res.Body)
	}
	res = request(t, handler, http.MethodGet, "/api/collections/"+name, admin, nil)
	if res.Code != http.StatusNotFound {
		t.Fatalf("rejected collection is visible: %d %s", res.Code, res.Body)
	}
	var count int
	if err := app.DB().NewQuery("SELECT count(*) FROM sqlite_schema WHERE tbl_name={:table}").Bind(dbx.Params{"table": name}).Row(&count); err != nil || count != 0 {
		t.Fatalf("rejected create left table or indexes: %d (%v)", count, err)
	}
	if err := app.DB().NewQuery("SELECT count(*) FROM _pebble_sync_sync_configs").Row(&count); err != nil || count != 0 {
		t.Fatalf("rejected create left sync config: %d (%v)", count, err)
	}

	const query = "SELECT id FROM draft_notes WHERE _created_by = auth.user_id()"
	rule["query"] = query
	res = request(t, handler, http.MethodPost, "/api/collections", admin, payload)
	var created core.Collection
	if err := json.Unmarshal(res.Body.Bytes(), &created); res.Code != http.StatusOK || err != nil || created.Id == "" {
		t.Fatalf("create %d: %s (%v)", res.Code, res.Body, err)
	}
	indexes, err := app.TableIndexes(name)
	if err != nil || !isCreatedByIndex(indexes[createdByIndexName(name)]) {
		t.Fatalf("missing managed index: %v (%v)", indexes, err)
	}

	rulePath := "/api/sync-rules/v1/collections/" + created.Id
	deadline := time.Now().Add(5 * time.Second)
	for {
		res := request(t, handler, http.MethodGet, rulePath, admin, nil)
		var status struct {
			Enabled       bool
			Active        bool
			Pending       bool
			Query         string
			AutoSubscribe bool `json:"auto_subscribe"`
			Priority      int
		}
		if err := json.Unmarshal(res.Body.Bytes(), &status); res.Code != http.StatusOK || err != nil {
			t.Fatalf("read sync rule %d: %s (%v)", res.Code, res.Body, err)
		}
		if !status.Enabled || status.Query != query || status.AutoSubscribe || status.Priority != 1 {
			t.Fatalf("sync draft was not saved: %+v", status)
		}
		if status.Active && !status.Pending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sync rule did not become active: %s", res.Body)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCollectionSyncRulesAreOptInAndPublishThroughSyncStreams(t *testing.T) {
	app, handler := testApp(t, "development")
	createTestNotes(t, app)
	createTestCollection(t, app, "tasks", &core.TextField{Name: "title"})
	admin, err := user(t, app, "_superusers").NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/sync-rules/v1/collections/notes"
	if response := request(t, handler, http.MethodGet, path, "", nil); response.Code != http.StatusForbidden {
		t.Fatalf("guest response %d: %s", response.Code, response.Body)
	}

	type rule struct {
		Enabled bool
		Active  bool
		Pending bool
		Query   string
	}
	load := func(path string) rule {
		t.Helper()
		res := request(t, handler, http.MethodGet, path, admin, nil)
		var result rule
		if err := json.Unmarshal(res.Body.Bytes(), &result); res.Code != http.StatusOK || err != nil {
			t.Fatalf("get %d: %s (%v)", res.Code, res.Body, err)
		}
		return result
	}
	waitFor := func(path string, enabled bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got := load(path)
			if got.Enabled == enabled && got.Active == enabled && !got.Pending {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected enabled=%v, got %+v", enabled, got)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	change := func(path, query string, enabled bool, status int) {
		t.Helper()
		res := request(t, handler, http.MethodPut, path, admin, map[string]any{
			"enabled": enabled, "query": query, "auto_subscribe": true, "priority": 3,
		})
		if res.Code != status {
			t.Fatalf("put %d: %s", res.Code, res.Body)
		}
	}

	owner := user(t, app, "users")
	token, err := testToken(t, app, owner)
	if err != nil {
		t.Fatal(err)
	}
	credential, _ := fixtureTokens.Load(token)
	server := httptest.NewServer(handler)
	defer server.Close()
	transport := &syncTransport{url: server.URL, token: token, credential: credential.(testCredential)}
	upload := func(tx int64, op string, status int) {
		t.Helper()
		batch := syncproto.Upload{ClientID: "collection-sync-test", TxID: tx, Entries: []syncproto.Entry{{
			Table: "notes", ID: "syncnote0000001", Op: op,
			Data: map[string]json.RawMessage{"title": json.RawMessage(`"updated"`)},
		}}}
		res, err := transport.Do(context.Background(), "/sync/upload", batch)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("upload %s: %d, expected %d", op, res.StatusCode, status)
		}
	}

	waitFor(path, false)
	upload(1, "PUT", http.StatusUnprocessableEntity)
	change(path, "SELECT id FROM tasks", true, http.StatusBadRequest)
	change(path, "SELECT id, notes.unavailable FROM notes", true, http.StatusBadRequest)
	change(path, "SELECT id, title FROM notes WHERE _created_by = auth.user_id()", true, http.StatusOK)
	taskPath := "/api/sync-rules/v1/collections/tasks"
	change(taskPath, "SELECT id, title FROM tasks WHERE _created_by = auth.user_id()", true, http.StatusOK)
	waitFor(path, true)
	waitFor(taskPath, true)
	upload(1, "PUT", http.StatusNoContent)
	notes, err := app.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	row, err := app.FindRecordById(notes, "syncnote0000001")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Delete(row); err != nil {
		t.Fatal(err)
	}
	upload(2, "PATCH", http.StatusNoContent)
	if _, err := app.FindRecordById(notes, "syncnote0000001"); err == nil {
		t.Fatal("PATCH recreated a deleted record")
	}
	change(path, "", false, http.StatusOK)
	waitFor(path, false)
	upload(3, "PUT", http.StatusUnprocessableEntity)
	waitFor(taskPath, true)
	current := request(t, handler, http.MethodGet, "/api/sync-rules/v1/current", admin, nil)
	if current.Code != http.StatusOK || !strings.Contains(current.Body.String(), "FROM tasks") || strings.Contains(current.Body.String(), "FROM notes") {
		t.Fatalf("active sync streams %d: %s", current.Code, current.Body)
	}
}

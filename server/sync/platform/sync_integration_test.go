package platform

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pebble/server/auth/signature"
	"pebble/server/storage/tursodb"
	local "pebble/server/sync/client/sync"
	"pebble/server/sync/protocol"

	"github.com/pebble/pebble"
	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
)

type syncTransport struct {
	url, token string
	credential testCredential
	dropUpload bool
	accept     string
	encoding   string
}

func (c *syncTransport) Do(ctx context.Context, path string, value any) (*http.Response, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	if path == "/sync/stream" && c.accept != "" {
		req.Header.Set("Accept", c.accept)
	}
	if path == "/sync/stream" && c.encoding != "" {
		req.Header.Set("Accept-Encoding", c.encoding)
	}
	if err := signature.Sign(req, c.credential.id, c.credential.key, time.Now()); err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(req)
	if err == nil && path == "/sync/stream" && response.StatusCode == http.StatusOK &&
		c.accept != "" && response.Header.Get("Content-Type") != c.accept {
		response.Body.Close()
		return nil, errors.New("server did not negotiate the requested sync encoding")
	}
	if err == nil && path == "/sync/stream" && response.StatusCode == http.StatusOK &&
		c.encoding != "" && response.Header.Get("Content-Encoding") != c.encoding {
		response.Body.Close()
		return nil, errors.New("server did not negotiate the requested stream compression")
	}
	if err == nil && c.dropUpload && path == "/sync/upload" {
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		c.dropUpload = false
		return nil, errors.New("lost upload response")
	}
	return response, err
}

func TestSyncTwoClientsOnTurso(t *testing.T) {
	path := t.TempDir()
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: path, DBConnect: tursodb.Connect})
	if err := Install(app, Options{Mode: "development", SyncConfig: []byte(`version: 1
with:
  owners_i_can_read: SELECT owner_id FROM note_access WHERE reader_id = auth.user_id()
streams:
  notes:
    query: SELECT id, title, done, created_at FROM notes WHERE _created_by = auth.user_id()
  shared_notes:
    query: SELECT id, title FROM notes WHERE _created_by IN owners_i_can_read
  notes_schema:
    query: SELECT * FROM notes WHERE _created_by = auth.user_id()
`)}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = app.OnTerminate().Trigger(&core.TerminateEvent{App: app}, func(*core.TerminateEvent) error { return nil })
		_ = app.ResetBootstrapState()
	})
	createTestCollection(t, app, "notes", &core.TextField{Name: "title"}, &core.BoolField{Name: "done"}, &core.DateField{Name: "created_at"})
	createTestCollection(t, app, "note_access", &core.TextField{Name: "owner_id"}, &core.TextField{Name: "reader_id"})
	owner := user(t, app, "users")
	token, err := testToken(t, app, owner)
	if err != nil {
		t.Fatal(err)
	}
	fixture, _ := fixtureTokens.Load(token)

	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: router}); err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(mux)
	defer server.Close()

	transport := &syncTransport{url: server.URL, token: token, credential: fixture.(testCredential), encoding: "gzip"}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	aPath := filepath.Join(t.TempDir(), "a.sqlite")
	a, err := local.Open(aPath, owner.Id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { a.Close() }()
	b, err := local.Open(filepath.Join(t.TempDir(), "b.sqlite"), owner.Id)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	requested := local.SyncOptions{Streams: syncproto.Streams{Subscriptions: []syncproto.Subscription{{Stream: "notes"}}}}
	id := "syncnote0000001"
	const offlineTime = `"2026-04-12 02:11:59.123Z"`
	entry := syncproto.Entry{Table: "notes", Op: "PUT", ID: id, Data: map[string]json.RawMessage{
		"title": json.RawMessage(`"offline"`), "created_at": json.RawMessage(offlineTime),
	}}
	oversized, err := transport.Do(ctx, "/sync/upload", syncproto.Upload{ClientID: "oversized-test-client", TxID: 1, Entries: []syncproto.Entry{{
		Table: "notes", Op: "PUT", ID: id,
		Data: map[string]json.RawMessage{"title": json.RawMessage(`"` + strings.Repeat("x", syncproto.MaxUploadBytes) + `"`)},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	oversized.Body.Close()
	if oversized.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized signed request returned %d", oversized.StatusCode)
	}
	if _, err := a.Write(ctx, []syncproto.Entry{entry}); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	a, err = local.Open(aPath, owner.Id)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := a.Rows(ctx, "notes", "")
	if err != nil || len(rows) != 1 || string(rows[0]["title"]) != `"offline"` || string(rows[0]["created_at"]) != offlineTime {
		t.Fatalf("offline row %+v %v", rows, err)
	}
	transport.dropUpload = true
	if err := a.Upload(ctx, transport); err == nil {
		t.Fatal("expected upload response loss")
	}
	state, err := a.Status(ctx)
	if err != nil || state.Queued != 1 {
		t.Fatalf("lost queue: %+v %v", state, err)
	}
	if err := a.Upload(ctx, transport); err != nil {
		t.Fatal(err)
	}
	state, err = a.Status(ctx)
	if err != nil || state.Queued != 0 || state.Target <= 0 || state.Applied != 0 {
		t.Fatalf("upload is not checkpoint application: %+v %v", state, err)
	}
	if err := a.Receive(ctx, transport, requested, func(s local.Status) bool {
		return s.Target > 0 && s.Applied >= s.Target
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.Receive(ctx, transport, requested, func(local.Status) bool { return true }); err != nil {
		t.Fatal(err)
	}
	rows, err = b.Rows(ctx, "notes", "")
	if err != nil || len(rows) != 1 || string(rows[0]["title"]) != `"offline"` || string(rows[0]["created_at"]) != offlineTime {
		t.Fatalf("remote row %+v %v", rows, err)
	}
	if _, exists := rows[0][CreatedByField]; exists {
		t.Fatalf("system field %s reached the client: %+v", CreatedByField, rows[0])
	}
	record, err := app.FindRecordById("notes", id)
	if err != nil || record.GetString(CreatedByField) != owner.Id {
		t.Fatalf("source row %v %v", record, err)
	}
	record.Set("title", "admin edit")
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	if err := b.Receive(ctx, transport, requested, func(local.Status) bool {
		rows, err := b.Rows(ctx, "notes", "")
		return err == nil && len(rows) == 1 && string(rows[0]["title"]) == `"admin edit"`
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = b.Rows(ctx, "notes", "")
	if err != nil || len(rows) != 1 || string(rows[0]["title"]) != `"admin edit"` {
		t.Fatalf("CDC update %+v %v", rows, err)
	}
	patch := func(db *local.DB, data map[string]json.RawMessage) {
		t.Helper()
		if _, err := db.Write(ctx, []syncproto.Entry{{Table: "notes", Op: "PATCH", ID: id, Data: data}}); err != nil {
			t.Fatal(err)
		}
	}
	patch(a, map[string]json.RawMessage{"title": json.RawMessage(`"edited by a"`), "done": json.RawMessage(`true`)})
	patch(b, map[string]json.RawMessage{"title": json.RawMessage(`"edited by b"`)})
	for _, db := range []*local.DB{a, b} {
		if err := db.Upload(ctx, transport); err != nil {
			t.Fatal(err)
		}
	}
	record, err = app.FindRecordById("notes", id)
	if err != nil || record.GetString("title") != "edited by b" || !record.GetBool("done") {
		t.Fatalf("concurrent field changes did not merge in server application order: %v %v", record, err)
	}
	patch(a, map[string]json.RawMessage{"title": json.RawMessage(`"late patch"`)})
	if _, err := b.Write(ctx, []syncproto.Entry{{Table: "notes", Op: "DELETE", ID: id}}); err != nil {
		t.Fatal(err)
	}
	if err := b.Upload(ctx, transport); err != nil {
		t.Fatal(err)
	}
	if err := a.Upload(ctx, transport); err != nil {
		t.Fatal(err)
	}
	if err := a.Receive(ctx, transport, requested, func(local.Status) bool {
		rows, err := a.Rows(ctx, "notes", "")
		return err == nil && len(rows) == 0
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = a.Rows(ctx, "notes", "")
	if err != nil || len(rows) != 0 {
		t.Fatalf("replicated delete %+v %v", rows, err)
	}
	for _, retired := range []struct{ method, path string }{
		{http.MethodPost, "/api/sync/v1/exchange"},
		{http.MethodGet, "/api/sync/v1/events"},
	} {
		if response := request(t, mux, retired.method, retired.path, token, nil); response.Code != http.StatusNotFound {
			t.Fatalf("retired route %s returned %d", retired.path, response.Code)
		}
	}

	other := user(t, app, "users")
	otherToken, err := testToken(t, app, other)
	if err != nil {
		t.Fatal(err)
	}
	otherFixture, _ := fixtureTokens.Load(otherToken)
	otherTransport := &syncTransport{url: server.URL, token: otherToken, credential: otherFixture.(testCredential),
		accept: syncproto.BSONContentType, encoding: "zstd"}
	c, err := local.Open(filepath.Join(t.TempDir(), "c.sqlite"), other.Id)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := a.Write(ctx, []syncproto.Entry{entry}); err != nil {
		t.Fatal(err)
	}
	if err := a.Upload(ctx, transport); err != nil {
		t.Fatal(err)
	}
	if err := c.Receive(ctx, otherTransport, requested, func(local.Status) bool { return true }); err != nil {
		t.Fatal(err)
	}
	rows, err = c.Rows(ctx, "notes", "")
	if err != nil || len(rows) != 0 {
		t.Fatalf("cross-account row: %+v %v", rows, err)
	}
	forbidden := syncproto.Entry{Table: "notes", Op: "PATCH", ID: id, Data: map[string]json.RawMessage{"title": json.RawMessage(`"unauthorized"`)}}
	attempt, err := otherTransport.Do(ctx, "/sync/upload", syncproto.Upload{ClientID: "unauthorized-test-client", TxID: 1, Entries: []syncproto.Entry{forbidden}})
	if err != nil {
		t.Fatal(err)
	}
	attempt.Body.Close()
	if attempt.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("unauthorized source change got %d", attempt.StatusCode)
	}
	batch := syncproto.Upload{ClientID: "rollback-test-client", TxID: 1, Entries: []syncproto.Entry{
		{Table: "notes", Op: "PUT", ID: "syncrollback001", Data: entry.Data},
		{Table: "notes", Op: "PUT", ID: "syncrollback002",
			Data: map[string]json.RawMessage{CreatedByField: json.RawMessage(`"forged"`)}},
	}}
	attempt, err = transport.Do(ctx, "/sync/upload", batch)
	if err != nil {
		t.Fatal(err)
	}
	attempt.Body.Close()
	if attempt.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid transaction got %d", attempt.StatusCode)
	}
	if _, err := app.FindRecordById("notes", batch.Entries[0].ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed upload partially committed: %v", err)
	}

	accessTable, err := app.FindCollectionByNameOrId("note_access")
	if err != nil {
		t.Fatal(err)
	}
	grant := core.NewRecord(accessTable)
	grant.Set("reader_id", other.Id)
	grant.Set("owner_id", owner.Id)
	if err := app.Save(grant); err != nil {
		t.Fatal(err)
	}
	shared := local.SyncOptions{Streams: syncproto.Streams{Subscriptions: []syncproto.Subscription{{Stream: "shared_notes"}}}}
	seenGrant := false
	if err := c.Receive(ctx, otherTransport, shared, func(local.Status) bool {
		rows, err := c.Rows(ctx, "notes", "")
		if err != nil {
			t.Error(err)
			return true
		}
		if !seenGrant && len(rows) == 1 {
			seenGrant = true
			if err := app.Delete(grant); err != nil {
				t.Error(err)
				return true
			}
			return false
		}
		return seenGrant && len(rows) == 0
	}); err != nil {
		t.Fatal(err)
	}
	if !seenGrant {
		t.Fatal("never observed the granted bucket")
	}
	unknown := local.SyncOptions{Streams: syncproto.Streams{Subscriptions: []syncproto.Subscription{{Stream: "missing"}}}}
	if err := c.Receive(ctx, otherTransport, unknown, func(status local.Status) bool {
		if status.SubscriptionErrors[0] == "" {
			t.Errorf("missing rejected subscription: %+v", status)
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}

	// The SDK exposes a complete local transaction to the uploader,
	// including transactions larger than the old 256-operation limit.
	const batchSize = 257
	bulk := make([]syncproto.Entry, batchSize)
	for i := range bulk {
		bulk[i] = syncproto.Entry{Table: "notes", Op: "PUT", ID: fmt.Sprintf("bulk%011d", i), Data: entry.Data}
	}
	if _, err := a.Write(ctx, bulk); err != nil {
		t.Fatal(err)
	}
	if err := a.Upload(ctx, transport); err != nil {
		t.Fatal(err)
	}
	if err := b.Receive(ctx, transport, requested, func(local.Status) bool {
		rows, err := b.Rows(ctx, "notes", "")
		return err == nil && len(rows) == batchSize+1
	}); err != nil {
		t.Fatal(err)
	}

	schemaStream := local.SyncOptions{Streams: syncproto.Streams{Subscriptions: []syncproto.Subscription{{Stream: "notes_schema"}}}}
	awaitField := func(column string, want json.RawMessage, title string) {
		t.Helper()
		for _, db := range []*local.DB{a, b} {
			// A published schema change ends an existing stream. Reconnect once
			// with the persisted offsets, as the mobile sync driver does.
			receive := func() error {
				return db.Receive(ctx, transport, schemaStream, func(local.Status) bool {
					rows, err := db.Rows(ctx, "notes", "")
					if err != nil {
						return false
					}
					for _, row := range rows {
						if string(row["id"]) == `"`+id+`"` {
							return string(row[column]) == string(want) && string(row["title"]) == `"`+title+`"`
						}
					}
					return false
				})
			}
			err := receive()
			if errors.Is(err, io.EOF) {
				err = receive()
			}
			if err != nil {
				t.Fatalf("wait for %s=%s at title %s: %v", column, want, title, err)
			}
		}
	}
	awaitField("label", nil, "offline")
	notes, err := app.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	notes.Fields.Add(&core.TextField{Name: "label"})
	if err := app.Save(notes); err != nil {
		t.Fatal(err)
	}
	record, err = app.FindRecordById("notes", id)
	if err != nil {
		t.Fatal(err)
	}
	record.Set("label", "new column")
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	awaitField("label", json.RawMessage(`"new column"`), "offline")
	notes.Fields.RemoveByName("label")
	if err := app.Save(notes); err != nil {
		t.Fatal(err)
	}
	record, err = app.FindRecordById("notes", id)
	if err != nil {
		t.Fatal(err)
	}
	record.Set("title", "after column removal")
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	awaitField("label", nil, "after column removal")
}

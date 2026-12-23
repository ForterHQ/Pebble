package development_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pebble/pebble"
	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
	"pebble/server/auth"
	"pebble/server/auth/credentials"
	"pebble/server/auth/signature"
	"pebble/server/storage/tursodb"
	local "pebble/server/sync/client/sync"
	"pebble/server/sync/platform"
	protocol "pebble/server/sync/protocol"
)

type device struct {
	url string
	auth.Credentials
	key    []byte
	client *http.Client
}

func (d device) Do(ctx context.Context, path string, value any) (*http.Response, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+d.Access)
	req.Header.Set("X-Sync-Environment", "development")
	if err := signature.Sign(req, d.KeyID, d.key, time.Now()); err != nil {
		return nil, err
	}
	return d.client.Do(req)
}

func TestSharedTasksSyncAndRevoke(t *testing.T) {
	config, err := os.ReadFile("../sync-streams.yaml")
	if err != nil {
		t.Fatal(err)
	}
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	if err := platform.Install(app, platform.Options{Mode: "development", SyncConfig: config}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = app.OnTerminate().Trigger(&core.TerminateEvent{App: app}, func(*core.TerminateEvent) error { return nil })
		_ = app.ResetBootstrapState()
	})
	installWithDayCollections(t, app)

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
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	login := func(name string) device {
		t.Helper()
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			t.Fatal(err)
		}
		u := core.NewRecord(users)
		u.Set("account_type", "registered")
		u.Set("status", "active")
		u.Set("name", name)
		if err := app.Save(u); err != nil {
			t.Fatal(err)
		}
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			t.Fatal(err)
		}
		sessionID := hex.EncodeToString(key[:16])
		access := base64.RawURLEncoding.EncodeToString(key)
		tokenHash := sha256.Sum256([]byte(access))
		master, err := os.ReadFile(filepath.Join(app.DataDir(), "auth-master.key"))
		if err != nil {
			t.Fatal(err)
		}
		ring := credentials.KeyRing{Current: 1, Keys: map[byte][]byte{1: master}}
		encrypted, err := ring.Encrypt(key, []byte("session:"+sessionID))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().Unix()
		deviceID := "device-" + sessionID
		deviceHash := sha256.Sum256([]byte(deviceID))
		clauses := []struct {
			query  string
			params dbx.Params
		}{
			{"INSERT INTO _auth_devices(id,user_id,device_key_hash,platform,model,os_version,app_version,app_build,first_seen_at,last_seen_at) VALUES({:id},{:user},{:hash},'test','Fixture','1','1','1',{:now},{:now})", dbx.Params{"id": deviceID, "user": u.Id, "hash": deviceHash[:], "now": now}},
			{"INSERT INTO _auth_sessions(id,user_id,keyid,signing_key_encrypted,device_id,created_at,last_seen_at,refreshed_at) VALUES({:id},{:user},{:id},{:key},{:device},{:now},{:now},{:now})", dbx.Params{"id": sessionID, "user": u.Id, "device": deviceID, "key": encrypted, "now": now}},
			{"INSERT INTO _auth_access_tokens(token_hash,session_id,issued_at,expires_at) VALUES({:hash},{:id},{:now},{:expiry})", dbx.Params{"hash": tokenHash[:], "id": sessionID, "now": now, "expiry": now + 3600}},
		}
		for _, q := range clauses {
			if _, err := app.DB().NewQuery(q.query).Bind(q.params).Execute(); err != nil {
				t.Fatal(err)
			}
		}
		return device{server.URL, auth.Credentials{Access: access, KeyID: sessionID, Record: auth.UserFromRecord(u)}, key, server.Client()}
	}
	owner, member, outsider := login("Owner"), login("Member"), login("Outsider")
	makeLocal := func(d device) *local.DB {
		t.Helper()
		db, err := local.Open(filepath.Join(t.TempDir(), "day.sqlite"), d.Record.ID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}

	const g = "withdaygroup001"
	const m = "withdayinvite01"
	const declined = "withdaydecline1"
	const p = "withdayprivate1"
	const task = "withdaytask0001"
	const countdown = "withdayevent001"
	makeEntry := func(table, id, op string, values map[string]string) protocol.Entry {
		fields := map[string]json.RawMessage{}
		for key, value := range values {
			raw, _ := json.Marshal(value)
			fields[key] = raw
		}
		return protocol.Entry{Table: table, ID: id, Op: op, Data: fields}
	}
	a, b, c := makeLocal(owner), makeLocal(member), makeLocal(outsider)
	upload := func(db *local.DB, d device, entries ...protocol.Entry) {
		t.Helper()
		if _, err := db.Write(ctx, entries); err != nil {
			t.Fatal(err)
		}
		if err := db.Upload(ctx, d); err != nil {
			t.Fatal(err)
		}
		state, err := db.Status(ctx)
		if err != nil || state.Failed != 0 || state.Queued != 0 {
			t.Fatalf("upload state %+v: %v", state, err)
		}
	}
	// Wait for the initial automatic subscriptions to publish before enqueuing writes.
	for {
		err := a.Receive(ctx, owner, local.SyncOptions{}, func(local.Status) bool { return true })
		if err == nil {
			break
		}
		if ctx.Err() != nil || !strings.Contains(err.Error(), "SYNC_CONFIG_UNAVAILABLE") {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	upload(a, owner,
		makeEntry("withday_groups", g, "PUT", map[string]string{"name": "Planning"}),
		makeEntry("withday_invites", m, "PUT", map[string]string{"group_id": g, "group_name": "Planning", "invited_user_id": member.Record.ID, "status": "pending"}),
		makeEntry("withday_invites", declined, "PUT", map[string]string{"group_id": g, "group_name": "Planning", "invited_user_id": outsider.Record.ID, "status": "pending"}),
		makeEntry("todos", p, "PUT", map[string]string{"title": "Personal"}),
		makeEntry("todos", task, "PUT", map[string]string{"title": "Shared", "group_id": g, "status": "in_progress"}),
		makeEntry("countdowns", countdown, "PUT", map[string]string{"title": "Birthday", "group_id": g, "target_date": "2027-02-06", "repeat_rule": "yearly", "calendar_type": "lunar"}),
	)
	read := func(db *local.DB, table string) []map[string]json.RawMessage {
		rows, err := db.Rows(ctx, table, "")
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	pull := func(db *local.DB, d device, ready func() bool) {
		t.Helper()
		if err := db.Receive(ctx, d, local.SyncOptions{}, func(local.Status) bool { return ready() }); err != nil {
			t.Fatal(err)
		}
	}
	pull(a, owner, func() bool { return len(read(a, "todos")) == 2 })
	// B stays connected for the whole flow. Both granting and revoking access
	// must change B's existing subscription; no explicit resubscribe or refresh.
	type memberView struct{ groups, tasks, events, invites int }
	views := make(chan memberView, 1)
	received := make(chan error, 1)
	var phase atomic.Int32
	memberContext, stopMember := context.WithCancel(ctx)
	defer func() {
		stopMember()
		<-received
	}()
	go func() {
		received <- b.Receive(memberContext, member, local.SyncOptions{}, func(local.Status) bool {
			var view memberView
			for table, count := range map[string]*int{"withday_groups": &view.groups, "todos": &view.tasks, "countdowns": &view.events, "withday_invites": &view.invites} {
				rows, err := b.Rows(memberContext, table, "")
				if err != nil {
					return false
				}
				*count = len(rows)
			}
			stage := phase.Load()
			ready := view.invites == 1 && (stage == 0 ||
				stage == 1 && view.groups == 1 && view.tasks == 1 && view.events == 1 ||
				stage == 2 && view.groups == 0 && view.tasks == 0 && view.events == 0)
			if ready && phase.CompareAndSwap(stage, -1) {
				views <- view
			}
			return false
		})
	}()
	waitForView := func(want memberView) {
		t.Helper()
		select {
		case got := <-views:
			if got != want {
				t.Fatalf("member downloaded %+v, want %+v", got, want)
			}
		case err := <-received:
			received <- err // consumed by cleanup
			t.Fatalf("member stream closed before expected update: %v", err)
		case <-ctx.Done():
			t.Fatalf("member stream did not publish %+v: %v", want, ctx.Err())
		}
	}
	waitForView(memberView{invites: 1})
	pull(c, outsider, func() bool { return len(read(c, "withday_invites")) == 1 })
	upload(c, outsider, makeEntry("withday_invites", declined, "PATCH", map[string]string{"status": "declined"}))
	phase.Store(1)
	upload(b, member, makeEntry("withday_invites", m, "PATCH", map[string]string{"status": "accepted"}))
	waitForView(memberView{groups: 1, tasks: 1, events: 1, invites: 1})
	pull(c, outsider, func() bool { return true })
	if len(read(c, "todos")) != 0 || len(read(c, "countdowns")) != 0 || len(read(c, "withday_groups")) != 0 {
		t.Fatal("outsider received private or shared rows")
	}
	rows := read(b, "todos")
	if string(rows[0]["title"]) != `"Shared"` || string(rows[0]["owner_id"]) != `"`+owner.Record.ID+`"` {
		t.Fatalf("unexpected member view %+v", rows)
	}
	upload(b, member, makeEntry("todos", task, "PATCH", map[string]string{"status": "completed"}))
	pull(a, owner, func() bool {
		for _, row := range read(a, "todos") {
			if string(row["status"]) == `"completed"` {
				return true
			}
		}
		return false
	})
	phase.Store(2)
	upload(a, owner, makeEntry("withday_invites", m, "PATCH", map[string]string{"status": "revoked"}))
	waitForView(memberView{invites: 1})
}

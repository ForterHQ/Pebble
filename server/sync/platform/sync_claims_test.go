package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"pebble/server/auth/signature"
	"pebble/server/sync/protocol"
)

type firstCheckpointRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (r firstCheckpointRecorder) Flush() {
	r.ResponseRecorder.Flush()
	r.cancel()
}

func TestSyncUsesOnlyServerAssignedAuthClaims(t *testing.T) {
	app, handler := testApp(t, "development")
	createTestNotes(t, app)
	owner := user(t, app, "users")
	userToken, err := testToken(t, app, owner)
	if err != nil {
		t.Fatal(err)
	}
	credential, _ := fixtureTokens.Load(userToken)
	adminToken, err := user(t, app, "_superusers").NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/auth/v1/admin/users/" + owner.Id + "/sync-claims"
	body := map[string]any{"claims": map[string]any{"roles": []string{"reader"}}}
	if response := request(t, handler, http.MethodPut, path, userToken, body); response.Code != http.StatusUnauthorized {
		t.Fatalf("client changed claims: %d %s", response.Code, response.Body)
	}
	if _, err := app.DB().NewQuery("INSERT INTO notes(id,title,done,_created_by) VALUES ('claimnote000001','members only',0,'')").Execute(); err != nil {
		t.Fatal(err)
	}
	const rules = "version: 1\nstreams:\n  restricted:\n    auto_subscribe: true\n    query: SELECT * FROM notes WHERE 'reader' IN auth.parameter('roles')\n"
	result := request(t, handler, http.MethodPost, "/api/sync-rules/v1/deploy", adminToken, map[string]string{"content": rules})
	if result.Code != http.StatusOK {
		t.Fatalf("deploy: %d %s", result.Code, result.Body)
	}
	read := func() syncproto.Checkpoint {
		t.Helper()
		attemptUntil := time.Now().Add(5 * time.Second)
		for {
			res := func() *httptest.ResponseRecorder {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				payload := []byte(`{"parameters":{"roles":["reader"]},"streams":{"subscriptions":[{"stream":"restricted","parameters":{"roles":["reader"]}}]}}`)
				req := httptest.NewRequest(http.MethodPost, "https://example.com/sync/stream", bytes.NewReader(payload)).WithContext(ctx)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+userToken)
				f := credential.(testCredential)
				if err := signature.Sign(req, f.id, f.key, time.Now()); err != nil {
					t.Fatal(err)
				}
				w := firstCheckpointRecorder{httptest.NewRecorder(), cancel}
				handler.ServeHTTP(w, req)
				return w.ResponseRecorder
			}()
			if res.Code == http.StatusOK {
				var line syncproto.Line
				if err := json.NewDecoder(res.Body).Decode(&line); err != nil || line.Checkpoint == nil {
					t.Fatalf("first stream response: %+v %v", line, err)
				}
				return *line.Checkpoint
			}
			if res.Code != http.StatusInternalServerError || time.Now().After(attemptUntil) {
				t.Fatalf("sync stream: %d %s", res.Code, res.Body)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if before := read(); len(before.Buckets) != 0 {
		t.Fatalf("request parameters were trusted as auth claims: %+v", before)
	}
	if response := request(t, handler, http.MethodPut, path, adminToken, body); response.Code != http.StatusNoContent {
		t.Fatalf("admin claims: %d %s", response.Code, response.Body)
	}
	allowed := read()
	if len(allowed.Buckets) != 1 || allowed.Buckets[0].Count != 1 {
		t.Fatalf("assigned roles did not reach Sync Streams: %+v", allowed)
	}
	if response := request(t, handler, http.MethodPut, path, adminToken, map[string]any{"claims": map[string]string{}}); response.Code != http.StatusNoContent {
		t.Fatalf("revoke claims: %d %s", response.Code, response.Body)
	}
	if after := read(); len(after.Buckets) != 0 || after.LastOp != allowed.LastOp {
		t.Fatalf("claims revocation did not take effect: %+v", after)
	}
}

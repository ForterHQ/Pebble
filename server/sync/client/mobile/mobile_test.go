package mobile

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	local "pebble/server/sync/client/sync"
)

type syncObservation struct {
	applied   bool
	direction SyncDirection
	status    int
	message   string
	retryable bool
}

type testListener chan syncObservation

func (l testListener) OnApplied([]byte)       { l <- syncObservation{applied: true} }
func (l testListener) OnDataChanged()         {}
func (l testListener) OnCredentialsExpiring() {}
func (l testListener) OnStatusChanged()       {}
func (l testListener) OnUploadChanged(bool)   {}
func (l testListener) OnSyncError(direction SyncDirection, status int, message string, retryable bool) {
	l <- syncObservation{direction: direction, status: status, message: message, retryable: retryable}
}

func TestStopCancelsManualCheckpoint(t *testing.T) {
	client, err := Open(filepath.Join(t.TempDir(), "sync.sqlite"), "alice", "https://example.test", "development")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	key := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if err := client.SetCredentials("token", "key", key); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	client.transport.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		_ = req.Body.Close()
		if req.URL.Path == "/sync/checkpoint-request" {
			started <- struct{}{}
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	if err := client.Start([]byte("{}"), nil, 1); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := client.RequestCheckpoint(1)
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("checkpoint request did not reach the transport")
	}
	client.Stop()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("checkpoint error = %v, want canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("checkpoint request did not finish after stopping")
	}
	if err := client.Start([]byte("{}"), nil, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := client.RequestCheckpoint(1); !errors.Is(err, context.Canceled) {
		t.Fatalf("stale checkpoint error = %v, want canceled", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestCheckpointFailureKeepsLocalRowsAndRetries(t *testing.T) {
	var offline atomic.Bool
	offline.Store(true)
	var uploads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sync/stream":
			if offline.Load() {
				http.Error(w, "unreachable", http.StatusServiceUnavailable)
				return
			}
			// Keep the stream active while the uploader obtains its checkpoint.
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "/sync/upload":
			uploads.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "/sync/checkpoint-request":
			if offline.Load() {
				http.Error(w, "unreachable", http.StatusServiceUnavailable)
				return
			}
			var request struct {
				ID string `json:"request_number"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode checkpoint request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"request_number": request.ID}})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client, err := Open(filepath.Join(t.TempDir(), "sync.sqlite"), "alice", server.URL, "development")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	key := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if err := client.SetCredentials("token", "key", key); err != nil {
		t.Fatal(err)
	}
	if err := client.ReplaceSchema([]byte(`{"tables":[{"name":"notes","columns":[{"name":"title","type":"TEXT"}]}]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := client.db.WriteSQL(t.Context(), []local.Statement{{SQL: "INSERT INTO notes(id,title) VALUES('a','offline')"}}); err != nil {
		t.Fatal(err)
	}
	observations := make(testListener, 64)
	if err := client.Start([]byte("{}"), observations, 0); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	waitForUpload := func(wantRetry bool) {
		t.Helper()
		for {
			select {
			case event := <-observations:
				if event.direction == Upload {
					if event.retryable != wantRetry {
						t.Fatalf("upload status %+v, want retryable %t", event, wantRetry)
					}
					return
				}
			case <-deadline.C:
				t.Fatal("timed out waiting for upload status")
			}
		}
	}
	waitForUpload(true)
	rows, err := client.db.QuerySQL(t.Context(), local.Statement{SQL: "SELECT title FROM notes"})
	if err != nil || len(rows) != 1 || rows[0]["title"] != "offline" {
		t.Fatalf("local data unavailable during checkpoint outage: %v, %v", rows, err)
	}
	offline.Store(false)
	// Refreshed credentials wake both loops without waiting for their backoff.
	if err := client.SetCredentials("replacement", "key", key); err != nil {
		t.Fatal(err)
	}
	waitForUpload(false)
	state, err := client.db.Status(t.Context())
	if err != nil || state.Target <= 0 || state.Queued != 0 || uploads.Load() != 1 {
		t.Fatalf("resume state %+v, uploads %d, %v", state, uploads.Load(), err)
	}
}

func TestUnreachableNetworkIsRetryable(t *testing.T) {
	err := &url.Error{Op: "Post", URL: "http://offline.test/sync/checkpoint-request",
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ENETUNREACH}}
	if status, _, retryable := classifySyncError(err); status != 0 || !retryable {
		t.Fatalf("network unavailable: status %d, retryable %t", status, retryable)
	}
}

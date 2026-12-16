package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"pebble/server/sync/protocol"
)

type checkpointTransport struct {
	requests []int64
	failNext bool
	accepted int64
	onPost   func(int64)
}

type keepaliveTransport struct {
	checkpointTransport
	lines string
}

type syncTransportFunc func(context.Context, string, any) (*http.Response, error)

func (f syncTransportFunc) Do(ctx context.Context, path string, body any) (*http.Response, error) {
	return f(ctx, path, body)
}

func (t *keepaliveTransport) Do(ctx context.Context, path string, body any) (*http.Response, error) {
	if path == "/sync/stream" {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(t.lines))}, nil
	}
	return t.checkpointTransport.Do(ctx, path, body)
}

func TestKeepalivesExtendActiveSubscriptionsAndRequestCredentials(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	active, err := db.Subscribe(ctx, syncproto.Subscription{Stream: "active"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	inactive, err := db.Subscribe(ctx, syncproto.Subscription{Stream: "inactive"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	expire := func(id int64) {
		t.Helper()
		if _, err := db.sql.ExecContext(ctx, "UPDATE pebble_sync_stream_subscriptions SET expires_at=0 WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
	}
	var warnings int
	options := SyncOptions{
		ActiveSubscriptions: []int64{active},
		OnCredentialsExpiring: func() {
			warnings++
			expire(active)
			expire(inactive)
		},
	}
	err = db.Receive(ctx, &keepaliveTransport{lines: "{\"type\":\"session\",\"body\":{\"seconds\":20}}\n{\"type\":\"session\",\"body\":{\"seconds\":60}}\n"}, options, nil)
	if !errors.Is(err, ErrSubscriptionsChanged) || warnings != 1 {
		t.Fatalf("subscriber expired with %d credential warnings: %v", warnings, err)
	}
	var stillActive int
	if err := db.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM pebble_sync_stream_subscriptions WHERE id=? AND expires_at>0", active).Scan(&stillActive); err != nil || stillActive != 1 {
		t.Fatalf("active TTL not extended: %d %v", stillActive, err)
	}
	err = db.Receive(ctx, &keepaliveTransport{lines: "{\"type\":\"session\",\"body\":{\"seconds\":0}}\n"}, options, nil)
	var expired *HTTPError
	if !errors.As(err, &expired) || expired.Status != http.StatusUnauthorized || warnings != 1 {
		t.Fatalf("unexpected expiry result: %v, %d credential warnings", err, warnings)
	}
}

func (t *checkpointTransport) Do(_ context.Context, path string, body any) (*http.Response, error) {
	if path != "/sync/checkpoint-request" {
		return nil, fmt.Errorf("unexpected path %s", path)
	}
	request := body.(syncproto.CheckpointRequest)
	t.requests = append(t.requests, request.ID)
	if t.onPost != nil {
		t.onPost(request.ID)
	}
	if t.failNext {
		t.failNext = false
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
		fmt.Sprintf(`{"data":{"request_number":"%d"}}`, max(request.ID, t.accepted))))}, nil
}

func TestReceiveReaffirmsCheckpointOnReconnect(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for attempt := 0; attempt < 2; attempt++ {
		ctx, cancel := context.WithCancel(context.Background())
		reaffirmed := make(chan int64, 1)
		stream := make(chan struct{})
		transport := syncTransportFunc(func(ctx context.Context, path string, body any) (*http.Response, error) {
			switch path {
			case "/sync/checkpoint-request":
				select {
				case <-stream:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				request := body.(syncproto.CheckpointRequest)
				reaffirmed <- request.ID
				return (&checkpointTransport{}).Do(ctx, path, body)
			case "/sync/stream":
				close(stream)
				select {
				case id := <-reaffirmed:
					if id != 1 {
						t.Errorf("reconnect request id: %d", id)
					}
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
			default:
				return nil, fmt.Errorf("unexpected path %s", path)
			}
		})
		err := db.Receive(ctx, transport, SyncOptions{}, nil)
		cancel()
		if err != io.EOF {
			t.Fatalf("expected the stream to end after reaffirmation, got %v", err)
		}
	}
}

func TestExplicitCheckpointSurvivesLostResponseWithoutChangingUploadGate(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	transport := &checkpointTransport{}
	if err := db.seedCheckpoint(ctx, transport, "client", false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write(ctx, []syncproto.Entry{{Op: "PUT", Table: "notes", ID: "a"}}); err != nil {
		t.Fatal(err)
	}
	transport.failNext = true
	if _, err := db.RequestCheckpoint(ctx, transport); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected lost checkpoint response, got %v", err)
	}
	if err := db.RetryCheckpoint(ctx, transport, 1); err != nil {
		t.Fatal(err)
	}
	if err := db.RetryCheckpoint(ctx, transport, 2); err != nil {
		t.Fatal(err)
	}
	status, err := db.Status(ctx)
	if err != nil || status.Target != -1 || status.Queued != 1 {
		t.Fatalf("explicit marker changed the upload gate: %+v %v", status, err)
	}
	if !slices.Equal(transport.requests, []int64{1, 2, 2}) {
		t.Fatalf("checkpoint calls: %v", transport.requests)
	}
}

func TestUploadDrainsCRUDWhenInitialCheckpointRequestFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	txID, err := db.Write(ctx, []syncproto.Entry{{Op: "PUT", Table: "notes", ID: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	transport := syncTransportFunc(func(_ context.Context, path string, body any) (*http.Response, error) {
		paths = append(paths, path)
		if path == "/sync/upload" {
			upload := body.(syncproto.Upload)
			if upload.TxID != txID || len(upload.Entries) != 1 || upload.Entries[0].ID != "a" {
				t.Fatalf("unexpected upload: %+v", upload)
			}
			return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
		}
		return nil, io.ErrUnexpectedEOF
	})
	if err := db.Upload(ctx, transport); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected failed checkpoint seed, got %v", err)
	}
	if !slices.Equal(paths, []string{"/sync/upload", "/sync/checkpoint-request"}) {
		t.Fatalf("unexpected request sequence: %v", paths)
	}
	status, err := db.Status(ctx)
	if err != nil || status.Queued != 0 || status.Target != -1 {
		t.Fatalf("expected pending write checkpoint after upload: %+v %v", status, err)
	}
}

func TestUploadRetriesUnconfirmedTransactionsAndRecordsTerminalRejection(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first, err := db.Write(ctx, []syncproto.Entry{{Op: "PUT", Table: "notes", ID: "rejected", Data: map[string]json.RawMessage{}}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.Write(ctx, []syncproto.Entry{{Op: "PUT", Table: "notes", ID: "accepted", Data: map[string]json.RawMessage{}}})
	if err != nil {
		t.Fatal(err)
	}
	var attempts []int64
	checkpoint := &checkpointTransport{}
	transport := syncTransportFunc(func(ctx context.Context, path string, body any) (*http.Response, error) {
		if path != "/sync/upload" {
			return checkpoint.Do(ctx, path, body)
		}
		attempts = append(attempts, body.(syncproto.Upload).TxID)
		status, response := http.StatusNoContent, ""
		switch len(attempts) {
		case 1:
			return nil, io.ErrUnexpectedEOF
		case 2:
			status = http.StatusUnprocessableEntity // An intermediary returned no application receipt.
		case 3:
			status, response = http.StatusUnprocessableEntity, `{"code":"NOT_ALLOWED","message":"Cannot write this row"}`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(response))}, nil
	})
	for range 2 {
		if err := db.Upload(ctx, transport); err == nil {
			t.Fatal("an unconfirmed transaction was acknowledged")
		}
		status, err := db.Status(ctx)
		if err != nil || status.Queued != 2 || status.Failed != 0 {
			t.Fatalf("unconfirmed queue: %+v, %v", status, err)
		}
	}
	if err := db.Upload(ctx, transport); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(attempts, []int64{first, first, first, second}) {
		t.Fatalf("upload order: %v", attempts)
	}
	status, err := db.Status(ctx)
	if err != nil || status.Queued != 0 || status.Failed != 1 || status.Target <= 0 {
		t.Fatalf("completed queue: %+v, %v", status, err)
	}
	failures, err := db.Failures(ctx)
	if err != nil || len(failures) != 1 || !strings.Contains(string(failures[0]), "NOT_ALLOWED") {
		t.Fatalf("rejection receipt: %s, %v", failures, err)
	}
}

func TestOversizedUploadRollsBackLocalWritesAndArchivesHTTPRejection(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	put := func(id, value string) syncproto.Entry {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return syncproto.Entry{Op: "PUT", Table: "notes", ID: id, Data: map[string]json.RawMessage{"title": raw}}
	}
	oversized := strings.Repeat("a", syncproto.MaxUploadBytes)
	if _, err := db.Write(ctx, []syncproto.Entry{put("also-rolled-back", "small"), put("large", oversized)}); !errors.Is(err, syncproto.ErrUploadTooLarge) {
		t.Fatalf("oversized transaction: %v", err)
	}
	rows, err := db.Rows(ctx, "notes", "")
	if err != nil || len(rows) != 0 {
		t.Fatalf("oversized write changed the local database: %v %v", rows, err)
	}
	gateway, err := db.Write(ctx, []syncproto.Entry{put("proxy-limit", "small")})
	if err != nil {
		t.Fatal(err)
	}
	last, err := db.Write(ctx, []syncproto.Entry{put("valid", "small")})
	if err != nil {
		t.Fatal(err)
	}
	var sent []int64
	checkpoint := &checkpointTransport{}
	if err := db.Upload(ctx, syncTransportFunc(func(ctx context.Context, path string, body any) (*http.Response, error) {
		if path != "/sync/upload" {
			return checkpoint.Do(ctx, path, body)
		}
		id := body.(syncproto.Upload).TxID
		sent = append(sent, id)
		status := http.StatusNoContent
		if id == gateway {
			status = http.StatusRequestEntityTooLarge
		}
		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	})); err != nil {
		t.Fatal(err)
	}
	failures, err := db.Failures(ctx)
	if err != nil || len(failures) != 1 || !strings.Contains(string(failures[0]), "TRANSACTION_TOO_LARGE") {
		t.Fatalf("oversized queue was not archived: %d failures, %v", len(failures), err)
	}
	status, err := db.Status(ctx)
	if err != nil || status.Queued != 0 || status.Target <= 0 || !slices.Equal(sent, []int64{gateway, last}) {
		t.Fatalf("later writes did not advance: %+v, sent %v, %v", status, sent, err)
	}
}

func TestPatchRetainsNullAndReplacesNestedField(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	put := syncproto.Entry{Op: "PUT", Table: "notes", ID: "note", Data: map[string]json.RawMessage{
		"obj": json.RawMessage(`{"old":1,"changed":1}`), "keep": json.RawMessage(`true`),
	}}
	patch := syncproto.Entry{Op: "PATCH", Table: "notes", ID: "note", Data: map[string]json.RawMessage{
		"obj": json.RawMessage(`{"changed":2}`), "null": json.RawMessage(`null`),
	}}
	if _, err := db.Write(ctx, []syncproto.Entry{put, patch}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Rows(ctx, "notes", "")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %+v %v", rows, err)
	}
	got := rows[0]
	if string(got["obj"]) != `{"changed":2}` || string(got["keep"]) != "true" || string(got["null"]) != "null" {
		t.Fatalf("unexpected PATCH row: %+v", got)
	}

	// A priority-zero checkpoint can apply after upload and before the
	// covering write checkpoint. Replaying the edits must preserve the row.
	generation, err := db.Write(ctx, []syncproto.Entry{patch})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.completeUpload(ctx, syncproto.Upload{TxID: generation - 1}, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.completeUpload(ctx, syncproto.Upload{TxID: generation}, ""); err != nil {
		t.Fatal(err)
	}
	priority := 0
	if ok, err := db.publish(ctx, syncproto.Checkpoint{}, &priority); !ok || err != nil {
		t.Fatalf("priority-zero checkpoint: %v %v", ok, err)
	}
	rows, err = db.Rows(ctx, "notes", "")
	if err != nil || len(rows) != 1 || string(rows[0]["obj"]) != `{"changed":2}` || string(rows[0]["null"]) != "null" {
		t.Fatalf("unexpected replayed PATCH row: %+v %v", rows, err)
	}
}

func TestUploadCheckpointAllocatesAfterFailedResponseAndUsesAcceptedID(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	transport := &checkpointTransport{}
	if err := db.seedCheckpoint(ctx, transport, "client", false); err != nil {
		t.Fatal(err)
	}
	generation, err := db.Write(ctx, []syncproto.Entry{{Op: "PUT", Table: "notes", ID: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.completeUpload(ctx, syncproto.Upload{TxID: generation}, ""); err != nil {
		t.Fatal(err)
	}
	transport.failNext = true
	if err := db.Upload(ctx, transport); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("write checkpoint request: %v", err)
	}
	transport.accepted = 7
	if err := db.Upload(ctx, transport); err != nil {
		t.Fatal(err)
	}
	var requested, target int64
	err = db.sql.QueryRowContext(ctx, "SELECT requested,target FROM pebble_sync_state").Scan(&requested, &target)
	if err != nil || requested != 3 || target != 7 || !slices.Equal(transport.requests, []int64{1, 2, 3}) {
		t.Fatalf("counter=%d target=%d requests=%v err=%v", requested, target, transport.requests, err)
	}
}

func TestUploadCheckpointRejectsBarrierWhenNewCRUDWasAlreadyDrained(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	writeAndComplete := func(id string) {
		t.Helper()
		generation, err := db.Write(ctx, []syncproto.Entry{{Op: "PUT", Table: "notes", ID: id}})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.completeUpload(ctx, syncproto.Upload{TxID: generation}, ""); err != nil {
			t.Fatal(err)
		}
	}
	writeAndComplete("1")
	transport := &checkpointTransport{onPost: func(id int64) {
		if id == 2 {
			writeAndComplete("2")
		}
	}}
	if err := db.Upload(ctx, transport); err != nil {
		t.Fatal(err)
	}
	status, err := db.Status(ctx)
	if err != nil || status.Target != -1 || status.Queued != 0 {
		t.Fatalf("unexpected status after racing write: %+v %v", status, err)
	}
	if err := db.Upload(ctx, transport); err != nil {
		t.Fatal(err)
	}
	status, err = db.Status(ctx)
	if err != nil || status.Target != 3 || !slices.Equal(transport.requests, []int64{1, 2, 3}) {
		t.Fatalf("status=%+v requests=%v err=%v", status, transport.requests, err)
	}
}

func TestCompleteCheckpointKeepsRowsFromRemainingBucket(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	makeBucket := func(name string, id int64) syncproto.Bucket {
		t.Helper()
		op := syncproto.Operation{ID: id, Kind: "PUT", Table: "notes", RowID: "1", Data: `{"title":"old"}`, Checksum: 1}
		if err := db.acceptPage(ctx, &syncproto.Data{Bucket: name, Operations: []syncproto.Operation{op}, Next: id}); err != nil {
			t.Fatal(err)
		}
		return syncproto.Bucket{Name: name, Checksum: 1, Priority: 3}
	}
	a, b := makeBucket("a", 1), makeBucket("b", 2)
	checkpoint := syncproto.Checkpoint{Target: syncproto.Target{LastOp: 2}, Buckets: []syncproto.Bucket{a, b}}
	if ok, err := db.publish(ctx, checkpoint, nil); !ok || err != nil {
		t.Fatalf("publish %v %v", ok, err)
	}
	if err := db.deleteBuckets(ctx, []string{b.Name}); err != nil {
		t.Fatal(err)
	}
	checkpoint.Buckets = []syncproto.Bucket{a}
	if ok, err := db.publish(ctx, checkpoint, nil); !ok || err != nil {
		t.Fatalf("publish after unsubscribe %v %v", ok, err)
	}
	rows, err := db.Rows(ctx, "notes", "")
	if err != nil || len(rows) != 1 {
		t.Fatalf("lost overlapping row: %+v %v", rows, err)
	}

	entry := syncproto.Entry{Op: "PATCH", Table: "notes", ID: "1", Data: map[string]json.RawMessage{"title": json.RawMessage(`"offline"`)}}
	if _, err := db.Write(ctx, []syncproto.Entry{entry}); err != nil {
		t.Fatal(err)
	}
	checkpoint.LastOp++
	if ok, err := db.publish(ctx, checkpoint, nil); ok || err != nil {
		t.Fatalf("unexpected publication before write checkpoint: %v %v", ok, err)
	}
	rows, err = db.Rows(ctx, "notes", "")
	if err != nil || len(rows) != 1 || string(rows[0]["title"]) != `"offline"` {
		t.Fatalf("lost offline patch: %+v %v", rows, err)
	}
}

func TestCheckpointRequestReceiptTracksTheCurrentConnection(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "data.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stream := &keepaliveTransport{lines: strings.Join([]string{
		`{"type":"snapshot","body":{"revision":"1","accepted_write":"5","partitions":[]}}`,
		`{"type":"publish_priority","body":{"revision":"1","priority":1}}`,
		`{"type":"session","body":{"seconds":20}}`,
		`{"type":"publish","body":{"revision":"1"}}`,
		`{"type":"delta","body":{"revision":"2","set_partitions":[],"drop_partitions":[]}}`,
		`{"type":"publish","body":{"revision":"2"}}`,
	}, "\n")}

	options := SyncOptions{OnCredentialsExpiring: func() {
		status, err := db.Status(ctx)
		if err != nil || status.AppliedCheckpointRequestID != nil {
			t.Errorf("partial checkpoint reported a write receipt: %+v, %v", status, err)
		}
	}}
	var publications int
	err = db.Receive(ctx, stream, options, func(status Status) bool {
		publications++
		if publications == 1 {
			if status.AppliedCheckpointRequestID == nil || *status.AppliedCheckpointRequestID != 5 {
				t.Errorf("first checkpoint receipt: %+v", status)
			}
		} else if status.AppliedCheckpointRequestID != nil || status.Applied != 5 {
			t.Errorf("checkpoint with no write receipt: %+v", status)
		}
		return false
	})
	if err != io.EOF || publications != 2 {
		t.Fatalf("stream received %d complete checkpoints: %v", publications, err)
	}

	stream.lines = "{\"type\":\"snapshot\",\"body\":{\"revision\":\"3\",\"accepted_write\":\"6\",\"partitions\":[]}}\n{\"type\":\"publish\",\"body\":{\"revision\":\"3\"}}\n"
	if err := db.Receive(ctx, stream, SyncOptions{}, func(status Status) bool {
		if status.AppliedCheckpointRequestID == nil || *status.AppliedCheckpointRequestID != 6 {
			t.Errorf("reconnected checkpoint receipt: %+v", status)
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	status, err := db.Status(ctx)
	if err != nil || status.AppliedCheckpointRequestID != nil || status.Applied != 6 {
		t.Fatalf("disconnect state: %+v, %v", status, err)
	}
}

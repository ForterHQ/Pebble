package sync

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"pebble/server/sync/protocol"
)

func TestSoftClearRetainsDownloadCursorAndReplaysCheckpoint(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "sync.db"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	schema := Schema{Tables: []Table{
		{Name: "items", Direct: true},
		{Name: "private", TableOptions: TableOptions{LocalOnly: true}},
	}}
	if err := db.ReplaceSchema(ctx, schema); err != nil {
		t.Fatal(err)
	}
	client, err := db.ClientID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	publish := func() {
		t.Helper()
		ok, err := db.publish(ctx, syncproto.Checkpoint{
			Target:  syncproto.Target{LastOp: 1},
			Buckets: []syncproto.Bucket{{Name: "a", Count: 1, Checksum: 1}},
		}, nil)
		if !ok || err != nil {
			t.Fatalf("publish %v %v", ok, err)
		}
	}
	if err := db.acceptPage(ctx, &syncproto.Data{Bucket: "a", Next: 1, Operations: []syncproto.Operation{
		{ID: 1, Kind: "PUT", Table: "items", RowID: "remote", Data: "{}", Checksum: 1},
	}}); err != nil {
		t.Fatal(err)
	}
	publish()
	if _, err := db.WriteSQL(ctx, []Statement{{SQL: "INSERT INTO items VALUES('unsent')"}, {SQL: "INSERT INTO private VALUES('device')"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Clear(ctx, ClearOptions{Soft: true, DiscardPending: true}); err != nil {
		t.Fatal(err)
	}
	checkCount := func(table string, count int) {
		t.Helper()
		rows, err := db.QuerySQL(ctx, Statement{SQL: "SELECT id FROM " + sqlIdentifier(table)})
		if err != nil || len(rows) != count {
			t.Fatalf("table %s: %v %v", table, rows, err)
		}
	}
	checkCount("items", 0)
	checkCount("private", 1)
	status, err := db.Status(ctx)
	if err != nil || status.Queued != 0 || len(status.PriorityStatus) != 0 {
		t.Fatalf("soft clear status: %+v %v", status, err)
	}
	var cursor int64
	if err := db.sql.QueryRowContext(ctx, "SELECT last_op FROM pebble_sync_buckets WHERE name='a'").Scan(&cursor); err != nil || cursor != 1 {
		t.Fatalf("resume cursor: %d %v", cursor, err)
	}
	publish()
	checkCount("items", 1)
	if err := db.TriggerResync(ctx, true); err != nil {
		t.Fatal(err)
	}
	status, err = db.Status(ctx)
	if err != nil || len(status.PriorityStatus) != 0 {
		t.Fatalf("trigger resync status: %+v %v", status, err)
	}
	if err := db.Clear(ctx, ClearOptions{Local: true}); err != nil {
		t.Fatal(err)
	}
	checkCount("items", 0)
	checkCount("private", 0)
	if after, err := db.ClientID(ctx); err != nil || after != client {
		t.Fatalf("client id: %q, %v", after, err)
	}
}

func TestRedownloadPreservesPendingWritesAndReconcilesOldRows(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "sync.db"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	page := &syncproto.Data{Bucket: "a", Next: 1, Operations: []syncproto.Operation{
		{ID: 1, Kind: "PUT", Table: "items", RowID: "remote", Data: "{}", Checksum: 1},
	}}
	if err := db.acceptPage(ctx, page); err != nil {
		t.Fatal(err)
	}
	cp := syncproto.Checkpoint{Target: syncproto.Target{LastOp: 1}, Buckets: []syncproto.Bucket{{Name: "a", Checksum: 1}}}
	if ok, err := db.publish(ctx, cp, nil); !ok || err != nil {
		t.Fatalf("initial checkpoint: %v %v", ok, err)
	}
	if _, err := db.Write(ctx, []syncproto.Entry{{Op: "PUT", Table: "items", ID: "local"}}); err != nil {
		t.Fatal(err)
	}
	if err := db.ClearCache(ctx); err == nil {
		t.Fatal("clear unexpectedly discarded queued changes")
	}
	if err := db.Redownload(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Rows(ctx, "items", "")
	if err != nil || len(rows) != 2 {
		t.Fatalf("visible rows while offline: %v %v", rows, err)
	}
	status, err := db.Status(ctx)
	if err != nil || status.Queued != 1 {
		t.Fatalf("queued write was lost: %+v %v", status, err)
	}
	if err := db.Upload(ctx, syncTransportFunc(func(ctx context.Context, path string, value any) (*http.Response, error) {
		if path == "/sync/upload" {
			return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
		}
		return (&checkpointTransport{}).Do(ctx, path, value)
	})); err != nil {
		t.Fatal(err)
	}
	status, err = db.Status(ctx)
	if err != nil || status.Target <= 0 {
		t.Fatalf("write checkpoint after upload: %+v %v", status, err)
	}
	cp = syncproto.Checkpoint{Target: syncproto.Target{LastOp: 2, Write: &status.Target}}
	if ok, err := db.publish(ctx, cp, nil); !ok || err != nil {
		t.Fatalf("redownload checkpoint: %v %v", ok, err)
	}
	rows, err = db.Rows(ctx, "items", "")
	if err != nil || len(rows) != 0 {
		t.Fatalf("stale visible rows: %v %v", rows, err)
	}
}

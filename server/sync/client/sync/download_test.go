package sync

import (
	"context"
	"path/filepath"
	"testing"

	"pebble/server/sync/protocol"
)

func TestDownloadProgressPersistsUntilCompleteCheckpoint(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "download.sqlite")
	db, err := Open(path, "account")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	buckets := []syncproto.Bucket{{Name: "a", Count: 2, Priority: 0}, {Name: "b", Count: 2, Priority: 3}}
	start := func() {
		t.Helper()
		db.download.connection(true, false)
		if err := db.trackCheckpointProgress(ctx, buckets); err != nil {
			t.Fatal(err)
		}
	}
	progress := func(priority string, sinceLast, count int64) {
		t.Helper()
		status, err := db.Status(ctx)
		if err != nil || !status.Connected || status.Downloading == nil {
			t.Fatalf("progress status %+v %v", status, err)
		}
		got := status.Downloading.Buckets[priority]
		if got.SinceLast != sinceLast || got.TargetCount != count {
			t.Fatalf("progress %+v, want %d/%d", got, sinceLast, count)
		}
	}
	page := func(name string, id int64) {
		t.Helper()
		data := &syncproto.Data{Bucket: name, Next: id, Operations: []syncproto.Operation{{ID: id, Kind: "MOVE"}}}
		if err := db.acceptPage(ctx, data); err != nil {
			t.Fatal(err)
		}
		db.download.page(data)
	}
	start()
	progress("prio_0", 0, 2)
	page("a", 1)
	page("b", 2)
	progress("prio_0", 1, 2)
	db.Close()

	db, err = Open(path, "account")
	if err != nil {
		t.Fatal(err)
	}
	start()
	progress("prio_0", 1, 2)
	progress("prio_3", 1, 2)
	// Compaction reduced the first bucket's operation count.
	buckets[0].Count = 0
	start()
	progress("prio_0", 0, 0)
	progress("prio_3", 1, 2)
	cp := syncproto.Checkpoint{Target: syncproto.Target{LastOp: 2}, Buckets: buckets}
	if ok, err := db.publish(ctx, cp, nil); err != nil || !ok {
		t.Fatalf("full checkpoint %v %v", ok, err)
	}
	buckets[1].Count++
	start()
	progress("prio_3", 0, 1)
}

func TestFullPriorityZeroCheckpointPublishesWhileUploadIsPending(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "sync.db"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Write(ctx, []syncproto.Entry{{Op: "PUT", Table: "items", ID: "local"}}); err != nil {
		t.Fatal(err)
	}
	page := syncproto.Data{Bucket: "fast", Next: 1, Operations: []syncproto.Operation{
		{ID: 1, Kind: "PUT", Table: "items", RowID: "remote", Data: "{}", Checksum: 1},
	}}
	if err := db.acceptPage(ctx, &page); err != nil {
		t.Fatal(err)
	}
	cp := syncproto.Checkpoint{Target: syncproto.Target{LastOp: 1},
		Buckets: []syncproto.Bucket{{Name: "fast", Priority: 0, Count: 1, Checksum: 1}}}
	if done, err := db.publish(ctx, cp, nil); done || err != nil {
		t.Fatalf("full checkpoint: %v %v", done, err)
	}
	rows, err := db.Rows(ctx, "items", "")
	if err != nil || len(rows) != 2 {
		t.Fatalf("priority zero should publish without removing the queued row: %+v %v", rows, err)
	}
	status, err := db.Status(ctx)
	if err != nil || status.LastOp != 0 || len(status.PriorityStatus) != 1 ||
		status.PriorityStatus[0].Priority != 0 || status.PriorityStatus[0].PublishedAt <= 0 {
		t.Fatalf("checkpoint status: %+v %v", status, err)
	}
}

func TestNewLocalWriteClearsPreviouslySeenAndAppliedCheckpoints(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "sync.db"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	old := int64(10)
	cp := syncproto.Checkpoint{Target: syncproto.Target{LastOp: 1, Write: &old}}
	if ok, err := db.publish(ctx, cp, nil); err != nil || !ok {
		t.Fatalf("initial publish: %v %v", ok, err)
	}
	if _, err := db.Write(ctx, []syncproto.Entry{{Op: "PUT", Table: "items", ID: "local"}}); err != nil {
		t.Fatal(err)
	}
	var seen, applied int64
	if err := db.sql.QueryRowContext(ctx, "SELECT seen_write,applied FROM pebble_sync_state").Scan(&seen, &applied); err != nil {
		t.Fatal(err)
	}
	if seen != 0 || applied != 0 {
		t.Fatalf("new write retained prior checkpoint IDs: seen=%d applied=%d", seen, applied)
	}
	if _, err := db.sql.ExecContext(ctx, "DELETE FROM pebble_sync_crud"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.ExecContext(ctx, "UPDATE pebble_sync_state SET target=2"); err != nil {
		t.Fatal(err)
	}
	cp.LastOp++
	cp.Write = nil
	if ok, err := db.publish(ctx, cp, nil); err != nil || ok {
		t.Fatalf("publish without new write checkpoint: %v %v", ok, err)
	}
	next := int64(2)
	cp.Write = &next
	if ok, err := db.publish(ctx, cp, nil); err != nil || !ok {
		t.Fatalf("publish at new write checkpoint: %v %v", ok, err)
	}
}

func TestCheckpointCountsPublishedRowChanges(t *testing.T) {
	ctx := t.Context()
	db, err := Open(filepath.Join(t.TempDir(), "sync.db"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	data := &syncproto.Data{Bucket: "notes", Next: 2, Operations: []syncproto.Operation{
		{ID: 1, Kind: "PUT", Table: "notes", RowID: "1", Data: "{}", Checksum: 1},
		{ID: 2, Kind: "PUT", Table: "notes", RowID: "2", Data: "{}", Checksum: 1},
	}}
	if err := db.acceptPage(ctx, data); err != nil {
		t.Fatal(err)
	}
	checkpoint := syncproto.Checkpoint{
		Target:  syncproto.Target{LastOp: 2},
		Buckets: []syncproto.Bucket{{Name: "notes", Count: 2, Checksum: 2, Priority: 3}},
	}
	publish := func(want CheckpointRows) {
		t.Helper()
		if ok, err := db.publish(ctx, checkpoint, nil); err != nil || !ok {
			t.Fatalf("publish: %t %v", ok, err)
		}
		status, err := db.Status(ctx)
		if err != nil || status.CheckpointRows != want {
			t.Fatalf("checkpoint rows: %+v, want %+v (%v)", status.CheckpointRows, want, err)
		}
	}
	publish(CheckpointRows{Upserts: 2})
	publish(CheckpointRows{Upserts: 2})

	if err := db.deleteBuckets(ctx, []string{"notes"}); err != nil {
		t.Fatal(err)
	}
	checkpoint.Buckets = nil
	publish(CheckpointRows{Upserts: 2, Deletes: 2})
	publish(CheckpointRows{Upserts: 2, Deletes: 2})
}

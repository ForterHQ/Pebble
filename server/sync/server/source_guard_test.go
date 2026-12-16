package syncserver

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"pebble/server/storage/tursodb"
	"pebble/server/sync/protocol"
)

func TestSourceGuardsRecoverDirectWritesAcrossRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "source.db")
	writer, err := tursodb.Connect(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.NewQuery("CREATE TABLE docs(id TEXT PRIMARY KEY, title TEXT)").Execute(); err != nil {
		t.Fatal(err)
	}
	db, err := tursodb.OpenInternal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	direct, err := sql.Open("turso", path)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close()
	store := &Store{DB: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	replicate := func(status configStatus) {
		t.Helper()
		if _, err := (Replicator{store: store, status: status}).replicateConfig(ctx); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := direct.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	request := syncproto.Request{ClientID: "external-client-test"}
	read := func() (syncproto.Checkpoint, int64) {
		t.Helper()
		cp, version, err := store.checkpoint(ctx, "user", request, nil, nil)
		if err != nil || len(cp.Buckets) != 1 {
			t.Fatalf("checkpoint %+v: %v", cp, err)
		}
		return cp, version
	}
	if _, err := store.stageConfig(ctx, []byte("version: 1\nstreams:\n  docs:\n    auto_subscribe: true\n    query: SELECT * FROM docs\n"), false); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO docs VALUES ('deleted','old'),('updated','before')")
	replicate(processing)
	initial, version := read()

	exec("BEGIN")
	exec("INSERT INTO docs VALUES ('rolled-back','never published')")
	exec("ROLLBACK")
	replicate(active)
	if cp, gen := read(); gen != version || cp.LastOp != initial.LastOp {
		t.Fatalf("rolled-back write changed checkpoint: %+v (%d)", cp, gen)
	}
	exec("BEGIN")
	exec("DELETE FROM docs WHERE id='deleted'")
	exec("UPDATE docs SET title='after' WHERE id='updated'")
	exec("INSERT INTO docs VALUES ('inserted','direct')")
	exec("COMMIT")
	if _, err := store.RequestCheckpoint(ctx, "user", request.ClientID, 1); err != nil {
		t.Fatal(err)
	}
	if cp, gen := read(); gen != version || cp.Write != nil || cp.LastOp != initial.LastOp {
		t.Fatalf("checkpoint acknowledged uncaptured writes: %+v (%d)", cp, gen)
	}
	store = &Store{DB: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	replicate(active)
	next, gen := read()
	if gen != version+1 || next.Write == nil || *next.Write != 1 {
		t.Fatalf("checkpoint after repair: %+v (%d)", next, gen)
	}
	page, err := store.Page(ctx, next.Buckets[0].Name, 0, next.LastOp)
	if err != nil || len(page.Operations) != 2 || page.Operations[0].RowID != "inserted" ||
		page.Operations[1].Data != `{"id":"updated","title":"after"}` {
		t.Fatalf("recovered rows: %+v, %v", page, err)
	}
	if _, err := writer.NewQuery("UPDATE docs SET title='captured' WHERE id='updated'").Execute(); err != nil {
		t.Fatal(err)
	}

	replicate(active)
	captured, gen := read()
	if gen != version+1 || captured.LastOp != next.LastOp+1 {
		t.Fatalf("CDC write caused another replacement: %+v (%d)", captured, gen)
	}
	exec("DROP TABLE docs")
	exec("CREATE TABLE docs(id TEXT PRIMARY KEY, title TEXT)")
	exec("INSERT INTO docs VALUES ('rebuilt','new table')")
	replicate(active)
	rebuilt, gen := read()
	page, err = store.Page(ctx, rebuilt.Buckets[0].Name, 0, rebuilt.LastOp)
	if gen != version+2 || err != nil || len(page.Operations) != 1 || page.Operations[0].RowID != "rebuilt" {
		t.Fatalf("recreated table: %+v (%d), %v", page, gen, err)
	}
	exec("DELETE FROM docs WHERE id='rebuilt'")
	replicate(active)
	empty, gen := read()
	if gen != version+3 || empty.Buckets[0].Count != 0 {
		t.Fatalf("recreated table's trigger did not detect delete: %+v (%d)", empty, gen)
	}
}

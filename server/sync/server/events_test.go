package syncserver

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"pebble/server/storage/tursodb"
	"pebble/server/sync/streams"
)

func TestReplicationEventsUseCommittedTursoImages(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "events.db")
	writer, err := tursodb.Connect(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	db, err := tursodb.OpenInternal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	exec := func(query string) {
		t.Helper()
		if _, err := writer.NewQuery(query).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE checkpoints(id TEXT PRIMARY KEY, active INTEGER, checkpoint INTEGER)")
	exec("INSERT INTO checkpoints VALUES('a',1,42)")
	exec("CREATE TABLE _pebble_sync_event_test (operation TEXT, before_value TEXT, after_value TEXT)")
	var fail bool
	store := &Store{DB: db, HandleReplicationEvent: func(ctx context.Context, tx *sql.Tx, e ReplicationEvent) error {
		if e.Name != "write_checkpoints" || e.Table != "checkpoints" || len(e.BeforePayloads) > 1 || len(e.AfterPayloads) > 1 {
			t.Fatalf("unexpected event %+v", e)
		}
		before, after := "", ""
		if len(e.BeforePayloads) != 0 {
			before = string(e.BeforePayloads[0])
		}
		if len(e.AfterPayloads) != 0 {
			after = string(e.AfterPayloads[0])
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO _pebble_sync_event_test VALUES(?,?,?)", e.Operation, before, after); err != nil {
			return err
		}
		if fail {
			return errors.New("abort event transaction")
		}
		return nil
	}}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	plan, err := streams.Compile([]byte(`version: 1
event_definitions:
  write_checkpoints:
    payloads:
      - SELECT checkpoint FROM checkpoints WHERE active = true OR checkpoint > 40 AND active = true
`))
	if err != nil {
		t.Fatal(err)
	}
	replica := Replicator{store: store, plan: plan}
	assertEvent := func(index int64, wantOp, wantBefore, wantAfter string) {
		t.Helper()
		var op, before, after string
		err := db.QueryRow("SELECT operation,before_value,after_value FROM _pebble_sync_event_test WHERE rowid=?", index).Scan(&op, &before, &after)
		if err != nil || op != wantOp || before != wantBefore || after != wantAfter {
			t.Fatalf("event %d: %q %q %q (%v)", index, op, before, after, err)
		}
	}
	if _, err := replica.replicate(ctx); err != nil {
		t.Fatal(err)
	}
	assertEvent(1, "INSERT", "", `{"checkpoint":42}`)
	exec("UPDATE checkpoints SET active=0, checkpoint=50 WHERE id='a'")
	fail = true
	if _, err := replica.replicate(ctx); err == nil {
		t.Fatal("failed event write advanced checkpoint")
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM _pebble_sync_event_test").Scan(&count); err != nil || count != 1 {
		t.Fatalf("rolled-back event persisted: %d %v", count, err)
	}
	fail = false
	if _, err := replica.replicate(ctx); err != nil {
		t.Fatal(err)
	}
	assertEvent(2, "UPDATE", `{"checkpoint":42}`, "")
	exec("DELETE FROM checkpoints WHERE id='a'")
	if _, err := replica.replicate(ctx); err != nil {
		t.Fatal(err)
	}
	assertEvent(3, "DELETE", "", "")
}

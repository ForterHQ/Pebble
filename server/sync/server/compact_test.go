package syncserver

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"pebble/server/storage/tursodb"
	"pebble/server/sync/protocol"
)

func TestCompactionAcrossStorageBatches(t *testing.T) {
	ctx := context.Background()
	store, _, _ := streamFixture(t, ctx)
	const bucket = "feed[]"
	const last = 3*compactWriteBatch + 3
	const checksum = 4294967295
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO _pebble_sync_sync_configs(status,digest,content) VALUES ('ACTIVE','','')`)
	exec(`UPDATE _pebble_sync_replica SET version=1`)
	exec(`UPDATE _pebble_sync_state SET last_op=?`, last)
	exec(`INSERT INTO _pebble_sync_buckets(name,source_head,checksum,count) VALUES (?,?,?,?)`, bucket, 1, ^uint32(last), last+1)
	exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<=?)
		INSERT INTO _pebble_sync_operations SELECT ?,n,'PUT','docs','same','docs/1','{}',?,0 FROM seq`, last, bucket, checksum)
	// Keep a PUT at the start of another bucket to inspect the exact MOVE
	// targets. All earlier writes in this scan point to the same latest PUT.
	exec(`INSERT INTO _pebble_sync_buckets(name,source_head,checksum,count) VALUES ('moves[]',1,15,5)`)
	exec(`INSERT INTO _pebble_sync_operations VALUES
		('moves[]',1,'PUT','docs','anchor','docs/2','{}',1,0),
		('moves[]',2,'PUT','docs','same','docs/1','{}',2,0),
		('moves[]',3,'REMOVE','docs','same','docs/1','',3,0),
		('moves[]',4,'PUT','docs','same','docs/1','{}',4,0),
		('moves[]',5,'PUT','docs','same','docs/3','{}',5,0)`)
	exec(`INSERT INTO _pebble_sync_write_checkpoints(principal,client_id,request_id,source_head,requested_at) VALUES ('old','client',1,0,1),('current','client',1,0,9223372036854775807)`)
	if err := store.Compact(ctx, []string{"moves[]"}); err != nil {
		t.Fatal(err)
	}
	assertInt := func(want int64, query string, args ...any) {
		t.Helper()
		var got int64
		if err := store.DB.QueryRowContext(ctx, query, args...).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %d, want %d, error %v", query, got, want, err)
		}
	}
	assertInt(2, `SELECT COUNT(*) FROM _pebble_sync_operations WHERE bucket='moves[]' AND kind='MOVE' AND target_op=4`)
	assertInt(1, `SELECT COUNT(*) FROM _pebble_sync_write_checkpoints`)
	assertInt(last+1, `SELECT count FROM _pebble_sync_buckets WHERE name=?`, bucket)
	assertInt(0, `SELECT compacted_through FROM _pebble_sync_maintenance WHERE id=1`)
	if err := store.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	reopened := &Store{DB: store.DB}
	if err := reopened.Init(ctx); err != nil {
		t.Fatal(err)
	}
	assertInt(last, `SELECT compacted_through FROM _pebble_sync_maintenance WHERE id=1`)
	assertInt(3, `SELECT count FROM _pebble_sync_buckets WHERE name=?`, bucket)
	assertInt(1, `SELECT COUNT(*) FROM _pebble_sync_operations WHERE bucket=? AND kind='CLEAR' AND op_id=? AND target_op=? AND checksum=?`,
		bucket, last-1, last, ^uint32(last-2))
	assertInt(2, `SELECT COUNT(*) FROM _pebble_sync_operations WHERE bucket=? AND kind='PUT' AND op_id>=?`, bucket, last)
	assertInt(last, `SELECT last_op FROM _pebble_sync_state`)
	if err := store.Compact(ctx, nil); err != nil {
		t.Fatal(err)
	}
	assertInt(3, `SELECT count FROM _pebble_sync_buckets WHERE name=?`, bucket)
	stale := compactor{store: store, configID: 1, version: 1, maxOp: last}
	exec(`UPDATE _pebble_sync_replica SET version=2`)
	if _, err := stale.markSuperseded(ctx, bucket, 0); !errors.Is(err, errCompactionGenerationChanged) {
		t.Fatalf("stale generation was allowed to compact: %v", err)
	}
	assertInt(2, `SELECT COUNT(*) FROM _pebble_sync_operations WHERE bucket=? AND kind='PUT'`, bucket)
}

func TestCompactionPreservesChecksumAndInvalidatesEarlierCheckpoint(t *testing.T) {
	db, err := tursodb.OpenInternal(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	s := Store{DB: db}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	bucket := syncproto.Bucket{Name: "bucket"}
	var state replicaState
	earlier := Store{DB: db}
	put := func(head int64, value string) {
		t.Helper()
		row := Row{Table: "notes", ID: "1", Data: value}
		next := replicaState{head: head, version: 1}
		batch := replicaBatch{replicaChanges: replicaChanges{buckets: map[string]map[rowKey]Row{bucket.Name: {{row.Table, row.ID, row.Subkey}: row}}}}
		if err := s.publishReplica(ctx, state, next, false, batch); err != nil {
			t.Fatal(err)
		}
		state = next
	}
	currentCheckpoint := func(store *Store, head int64) (syncproto.Checkpoint, error) {
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return syncproto.Checkpoint{}, err
		}
		defer tx.Rollback()
		target, err := loadCheckpointTarget(ctx, tx, "user", "client", head)
		if err != nil {
			return syncproto.Checkpoint{}, err
		}
		buckets := []syncproto.Bucket{bucket}
		err = store.checksums.load(ctx, tx, state.version, target.LastOp, buckets)
		return syncproto.Checkpoint{Target: target, Buckets: buckets}, err
	}

	put(1, `{"title":"a"}`)
	first, err := currentCheckpoint(&s, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := currentCheckpoint(&earlier, 1); err != nil {
		t.Fatal(err)
	}
	put(2, `{"title":"b"}`)
	page, err := s.Page(ctx, bucket.Name, 0, 2)
	if err != nil || len(page.Operations) != 2 || page.Operations[0].Kind != "PUT" {
		t.Fatalf("publication compacted its history: %+v, %v", page, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO _pebble_sync_sync_configs(status,digest,content) VALUES ('ACTIVE','','')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Compact(ctx, []string{bucket.Name}); err != nil {
		t.Fatal(err)
	}
	chunks, _, valid, err := s.operationBatch(ctx, first.LastOp, state.version, []syncproto.Bucket{bucket}, nil, 0)
	if err != nil || !valid || len(chunks) != 1 || chunks[0].targetOp <= first.LastOp {
		t.Fatalf("older checkpoint compaction targets: %+v, %v", chunks, err)
	}
	current, err := currentCheckpoint(&s, 2)
	if err != nil {
		t.Fatal(err)
	}
	page, err = s.Page(ctx, bucket.Name, 0, current.LastOp)
	if err != nil || len(page.Operations) != 2 {
		t.Fatalf("bad compacted page %+v %v", page, err)
	}
	move, newPut := page.Operations[0], page.Operations[1]
	if move.Kind != "MOVE" || move.ID != first.LastOp || newPut.Kind != "PUT" ||
		int32(move.Checksum+newPut.Checksum) != current.Buckets[0].Checksum {
		t.Fatalf("bad move operations %+v", page.Operations)
	}
	page, err = s.Page(ctx, bucket.Name, first.LastOp, current.LastOp)
	if err != nil || len(page.Operations) != 1 || page.Operations[0].Kind != "PUT" {
		t.Fatalf("bad resumed page %+v %v", page, err)
	}

	put(3, `{"title":"c"}`)
	if err := s.Compact(ctx, nil); err != nil {
		t.Fatal(err)
	}
	latest, err := currentCheckpoint(&s, 3)
	if err != nil {
		t.Fatal(err)
	}
	if latest.Buckets[0].Count != 3 {
		t.Fatalf("compaction below the cached checkpoint changed the incremental count: %+v", latest)
	}
	page, err = s.Page(ctx, bucket.Name, 0, latest.LastOp)
	if err != nil || len(page.Operations) != 2 {
		t.Fatalf("bad clear page %+v %v", page, err)
	}
	clear, newPut := page.Operations[0], page.Operations[1]
	if clear.Kind != "CLEAR" || clear.ID != current.LastOp || newPut.Kind != "PUT" ||
		int32(clear.Checksum+newPut.Checksum) != latest.Buckets[0].Checksum {
		t.Fatalf("bad clear operations %+v", page.Operations)
	}
	// Reuse the cached checksum at operation 1. The fetched range now
	// includes CLEAR, so it replaces that checksum and count.
	crossed, err := currentCheckpoint(&earlier, 3)
	if err != nil {
		t.Fatal(err)
	}
	if crossed.Buckets[0].Count != 2 || crossed.Buckets[0].Checksum != latest.Buckets[0].Checksum {
		t.Fatalf("CLEAR did not replace the cached checksum and count: %+v", crossed)
	}
	for _, resume := range []struct {
		after int64
		kinds []string
	}{
		{clear.ID - 1, []string{"CLEAR", "PUT"}},
		{clear.ID, []string{"PUT"}},
		{newPut.ID, nil},
	} {
		page, err := s.Page(ctx, bucket.Name, resume.after, latest.LastOp)
		var kinds []string
		for _, op := range page.Operations {
			kinds = append(kinds, op.Kind)
		}
		if err != nil || page.After != resume.after || page.Next != latest.LastOp || page.More || !slices.Equal(kinds, resume.kinds) {
			t.Fatalf("resume from %d: page %+v, want operations %v, error %v", resume.after, page, resume.kinds, err)
		}
	}

	row := Row{Table: "notes", ID: "2", Data: `{"title":"independent row"}`}
	next := replicaState{head: 4, version: 1}
	batch := replicaBatch{replicaChanges: replicaChanges{buckets: map[string]map[rowKey]Row{bucket.Name: {{row.Table, row.ID, row.Subkey}: row}}}}
	if err := s.publishReplica(ctx, state, next, false, batch); err != nil {
		t.Fatal(err)
	}
	chunks, _, valid, err = s.operationBatch(ctx, latest.LastOp, next.version, []syncproto.Bucket{bucket}, nil, 0)
	if err != nil || !valid || len(chunks) != 1 || chunks[0].targetOp > latest.LastOp {
		t.Fatalf("independent insert compaction targets: %+v, %v", chunks, err)
	}
}

func TestParameterCompactionResumesAndKeepsLiveResults(t *testing.T) {
	ctx := context.Background()
	store, exec, replicate := streamFixture(t, ctx)
	exec("CREATE TABLE access(id TEXT PRIMARY KEY, reader TEXT, category TEXT)")
	exec("INSERT INTO docs VALUES ('allowed','a'),('revoked','b')")
	exec("INSERT INTO access VALUES ('keep','alice','a'),('lose','alice','b')")
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  shared:
    auto_subscribe: true
    query: SELECT * FROM docs WHERE category IN (SELECT category FROM access WHERE reader = auth.user_id())
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	exec("UPDATE access SET category='a' WHERE id='keep'")
	exec("DELETE FROM access WHERE id='lose'")
	replicate(active)
	claims := map[string]any{"sub": "alice"}
	cp, generation, err := store.checkpoint(ctx, "user", syncproto.Request{}, nil, claims)
	if err != nil || len(cp.Buckets) != 1 {
		t.Fatalf("checkpoint before compaction: %+v %v", cp, err)
	}
	// Append two batches of updates. Every row uses a different key to
	// exercise the persisted cursor and bounded transactions.
	exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<1100)
		INSERT INTO _pebble_sync_parameters SELECT 'test', CAST(n%520 AS TEXT),'row',1000+n,'[]' FROM seq`)
	exec("UPDATE _pebble_sync_state SET last_op=2100")
	c := compactor{store: store, configID: 1, version: generation, maxOp: 1400}
	if err := c.compactParameters(ctx); err != nil {
		t.Fatal(err)
	}
	assertState := func(wantRows, wantCursor int64) {
		t.Helper()
		var rows, cursor int64
		err := store.DB.QueryRow("SELECT (SELECT count(*) FROM _pebble_sync_parameters),last_op FROM _pebble_sync_parameter_compaction").Scan(&rows, &cursor)
		if err != nil || rows != wantRows || cursor != wantCursor {
			t.Fatalf("parameter state: %d rows, cursor %d, error %v; expected %d, %d", rows, cursor, err, wantRows, wantCursor)
		}
	}
	assertState(701, 1400)
	if err := store.Compact(ctx, nil); err != nil {
		t.Fatal(err)
	}
	assertState(1, 2100)
	after, _, err := store.checkpoint(ctx, "user", syncproto.Request{}, nil, claims)
	if err != nil || len(after.Buckets) != 1 || checkpointChanged(cp, after) {
		t.Fatalf("compaction changed checkpoint results: %+v -> %+v (%v)", cp, after, err)
	}
	exec("INSERT INTO access VALUES ('lose','alice','b')")
	replicate(active)
	after, _, err = store.checkpoint(ctx, "user", syncproto.Request{}, nil, claims)
	if err != nil || len(after.Buckets) != 2 || after.LastOp != 2101 {
		t.Fatalf("parameter lookup was not recreated after compaction: %+v %v", after, err)
	}
}

func TestStreamInvalidatesCachedParameterAfterCompactingRevocation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	store, exec, replicate := streamFixture(t, ctx)
	exec("CREATE TABLE access(id TEXT PRIMARY KEY, reader TEXT, category TEXT)")
	exec("INSERT INTO docs VALUES ('allowed','a')")
	exec("INSERT INTO access VALUES ('grant','alice','a')")
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  shared:
    auto_subscribe: true
    query: SELECT * FROM docs WHERE category IN (SELECT category FROM access WHERE reader = auth.user_id())
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	var removed string
	writer := streamObserver{ResponseRecorder: httptest.NewRecorder(), inspect: func(line syncproto.Line) {
		if line.Checkpoint != nil && len(line.Checkpoint.Buckets) != 1 {
			t.Fatalf("initial authorization: %+v", line.Checkpoint)
		}
		switch {
		case line.Diff != nil:
			if len(line.Diff.Removed) != 1 {
				t.Fatalf("expected revocation, received %+v", line.Diff)
			}
			removed = line.Diff.Removed[0]
			cancel()
		case line.Complete != nil && removed == "":
			exec("DELETE FROM access WHERE id='grant'")
			replicate(active)
			if err := store.Compact(ctx, nil); err != nil {
				t.Fatal(err)
			}
		}
	}}
	err := store.Stream(ctx, "alice", syncproto.Request{}, func() (map[string]any, int64, error) {
		return map[string]any{"sub": "alice"}, time.Now().Add(time.Hour).Unix(), nil
	}, writer, syncproto.NDJSONContentType, "")
	if !errors.Is(err, context.Canceled) || removed != `1#shared|0["a"]` {
		t.Fatalf("compacted revocation was skipped: bucket %q, %v", removed, err)
	}
}

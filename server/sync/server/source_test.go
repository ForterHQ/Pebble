package syncserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"pebble/server/storage/tursodb"
	"pebble/server/sync/protocol"
	"pebble/server/sync/streams"
)

func TestReplicationPreservesSourceOrderBeforeCompaction(t *testing.T) {
	ctx := context.Background()
	store, exec, replicate := streamFixture(t, ctx)
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  feed:
    auto_subscribe: true
    query: SELECT * FROM docs
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	exec("INSERT INTO docs VALUES ('item','first')")
	exec("UPDATE docs SET category='second' WHERE id='item'")
	exec("DELETE FROM docs WHERE id='item'")
	exec("INSERT INTO docs VALUES ('item','third')")
	replicate(active)
	cp, _, err := store.checkpoint(ctx, "user", syncproto.Request{}, nil, nil)
	if err != nil || cp.LastOp != 4 || len(cp.Buckets) != 1 || cp.Buckets[0].Count != 4 {
		t.Fatalf("checkpoint %+v, error %v", cp, err)
	}
	page, err := store.Page(ctx, cp.Buckets[0].Name, 0, cp.LastOp)
	if err != nil || len(page.Operations) != 4 {
		t.Fatalf("source history %+v, error %v", page, err)
	}
	want := []struct{ kind, data string }{
		{"PUT", `{"category":"first","id":"item"}`},
		{"PUT", `{"category":"second","id":"item"}`},
		{"REMOVE", ""},
		{"PUT", `{"category":"third","id":"item"}`},
	}
	subkey := page.Operations[0].Subkey
	if subkey == "" {
		t.Fatal("expected a replica key")
	}
	for i, op := range page.Operations {
		if op.ID != int64(i+1) || op.Kind != want[i].kind || op.Data != want[i].data || op.Subkey != subkey {
			t.Fatalf("operation %d = %+v, want %+v", i, op, want[i])
		}
	}
}

func TestSourceReplicaIdentityUsesPrimaryKeyOrder(t *testing.T) {
	columns := []streams.Column{{Name: "id", PrimaryKey: 2}, {Name: "part", PrimaryKey: 1}}
	key, err := sourceRowKey("docs", columns, []any{"item", int64(7), int64(3)})
	if err != nil {
		t.Fatal(err)
	}
	reordered := []streams.Column{columns[1], columns[0]}
	same, err := sourceRowKey("docs", reordered, []any{int64(7), "item", int64(27)})
	if err != nil || same != key {
		t.Fatalf("reordered columns changed the replica key: %q, %v", same, err)
	}
	blob, err := sourceRowKey("docs", columns, []any{[]byte("item"), int64(7), int64(3)})
	if err != nil || blob == key {
		t.Fatalf("blob and text keys must be distinct: %q, %v", blob, err)
	}
}

func TestReplicaIdentityMatchesSnapshotAndCDCForAliasedTable(t *testing.T) {
	ctx := context.Background()
	store, exec, replicate := streamFixture(t, ctx)
	exec("CREATE TABLE composite (id TEXT, value TEXT, rowid TEXT, part INTEGER, binary_key BLOB, PRIMARY KEY (part, binary_key, id))")
	exec("INSERT INTO composite VALUES ('item','before','shadow',7,X'0102'),('nullable','before','shadow',NULL,X'0102')")
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  feed:
    auto_subscribe: true
    query: SELECT entries.id, entries.value FROM composite AS entries
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	exec("UPDATE composite SET value='after'")
	exec("DELETE FROM composite")
	replicate(active)
	cp, _, err := store.checkpoint(ctx, "user", syncproto.Request{}, nil, nil)
	if err != nil || len(cp.Buckets) != 1 {
		t.Fatalf("checkpoint %+v, error %v", cp, err)
	}
	page, err := store.Page(ctx, cp.Buckets[0].Name, 0, cp.LastOp)
	if err != nil || len(page.Operations) != 6 {
		t.Fatalf("snapshot and CDC operations: %+v, error %v", page, err)
	}
	byID := make(map[string][]syncproto.Operation)
	for _, op := range page.Operations {
		byID[op.RowID] = append(byID[op.RowID], op)
	}
	for _, id := range []string{"item", "nullable"} {
		ops := byID[id]
		if len(ops) != 3 {
			t.Fatalf("operations for %s: %+v", id, ops)
		}
		for i, kind := range []string{"PUT", "PUT", "REMOVE"} {
			op := ops[i]
			if op.Kind != kind || op.Table != "entries" || op.Subkey != ops[0].Subkey {
				t.Fatalf("operation %d changed source identity from %+v to %+v", i, ops[0], op)
			}
		}
	}
}

func TestReplicationPublishesLookupAndWriteBarrierTogether(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data.db")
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
	store := &Store{DB: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(query string) {
		t.Helper()
		if _, err := writer.NewQuery(query).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE projects (id TEXT PRIMARY KEY, org_id TEXT, title TEXT, allowed INTEGER)")
	exec("CREATE TABLE orgs (id TEXT PRIMARY KEY, region TEXT)")
	exec("CREATE TABLE memberships (membership_key TEXT PRIMARY KEY, user_id TEXT, region TEXT)")
	exec("CREATE TABLE unrelated (id TEXT PRIMARY KEY)")
	exec("INSERT INTO projects VALUES ('p1','org1','before',1),('p2','org2','other',1),('p3','org1','draft',0)")
	exec("INSERT INTO orgs VALUES ('org1','west'),('org2','east')")
	exec("INSERT INTO memberships VALUES ('m1','alice','west'),('m2','alice','west')")

	plan, err := streams.Compile([]byte(`version: 1
streams:
  projects:
    auto_subscribe: true
    priority: 2
    query: |
      SELECT projects.id, projects.title FROM projects
      INNER JOIN orgs ON orgs.id = projects.org_id
      INNER JOIN memberships ON memberships.region = orgs.region
      WHERE memberships.user_id = auth.user_id() AND projects.allowed = 1
`))
	if err != nil {
		t.Fatal(err)
	}
	replica := Replicator{store: store, plan: plan}
	replay := func() {
		t.Helper()
		for {
			more, err := replica.replicate(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !more {
				return
			}
		}
	}
	request := syncproto.Request{ClientID: "client-000000000000", Streams: syncproto.Streams{}}
	checkpoint := func(plan *streams.Plan, user string) (syncproto.Checkpoint, int64) {
		t.Helper()
		cp, version, err := store.checkpoint(ctx, user, request, plan, map[string]any{"sub": user})
		if err != nil {
			t.Fatal(err)
		}
		return cp, version
	}
	replay()
	first, generation := checkpoint(plan, "alice")
	if len(first.Buckets) != 1 || first.Buckets[0].Count != 1 || first.Buckets[0].Priority != 2 {
		t.Fatalf("baseline: %+v", first)
	}
	if cp, _ := checkpoint(plan, "bob"); len(cp.Buckets) != 0 {
		t.Fatalf("unexpected buckets for bob: %+v", cp)
	}
	bucket := first.Buckets[0].Name
	page, err := store.Page(ctx, bucket, 0, first.LastOp)
	if err != nil || len(page.Operations) != 1 || page.Operations[0].Data != `{"id":"p1","title":"before"}` {
		t.Fatalf("baseline operations: %+v %v", page, err)
	}

	exec("UPDATE projects SET title='after' WHERE id='p1'")
	exec("DELETE FROM memberships WHERE membership_key='m1'")
	if _, err := store.RequestCheckpoint(ctx, "alice", request.ClientID, 1); err != nil {
		t.Fatal(err)
	}
	lagging, _ := checkpoint(plan, "alice")
	if lagging.Write != nil || lagging.LastOp != first.LastOp {
		t.Fatalf("source commit escaped the replication checkpoint: %+v", lagging)
	}
	replay()
	second, version := checkpoint(plan, "alice")
	if version != generation || len(second.Buckets) != 1 || second.Write == nil || *second.Write != 1 {
		t.Fatalf("CDC and write barrier: %+v version %d", second, version)
	}
	page, err = store.Page(ctx, bucket, first.LastOp, second.LastOp)
	if err != nil || len(page.Operations) != 1 || page.Operations[0].Data != `{"id":"p1","title":"after"}` {
		t.Fatalf("incremental operations: %+v %v", page, err)
	}

	exec("DELETE FROM memberships WHERE membership_key='m2'")
	replay()
	revoked, _ := checkpoint(plan, "alice")
	if len(revoked.Buckets) != 0 || revoked.LastOp != second.LastOp+1 {
		t.Fatalf("parameter-index-only revocation: %+v", revoked)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	olderBuckets, _, err := plan.Resolve(ctx, tx, generation, second.LastOp, map[string]any{"sub": "alice"}, request)
	if err != nil || len(olderBuckets) != 1 || olderBuckets[0].Name != bucket {
		t.Fatalf("revocation changed the earlier checkpoint: %+v %v", olderBuckets, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO memberships VALUES ('m3','alice','east')")
	replay()
	moved, _ := checkpoint(plan, "alice")
	if len(moved.Buckets) != 1 || moved.Buckets[0].Name == bucket || moved.LastOp != revoked.LastOp+1 {
		t.Fatalf("permission moved to another bucket: %+v", moved)
	}

	exec("INSERT INTO unrelated VALUES ('other')")
	replay()
	unchanged, _ := checkpoint(plan, "alice")
	if unchanged.LastOp != moved.LastOp || checkpointChanged(moved, unchanged) {
		t.Fatalf("unrelated source change advanced the checkpoint: %+v -> %+v", moved, unchanged)
	}
	exec("DELETE FROM memberships WHERE membership_key='m3'")
	exec("INSERT INTO memberships VALUES ('m3','alice','east')")
	replay()
	regranted, _ := checkpoint(plan, "alice")
	if regranted.LastOp != moved.LastOp+2 || checkpointChanged(regranted, moved) {
		t.Fatalf("same-batch removal and regrant: %+v -> %+v", moved, regranted)
	}

	// The HTTP stream normalizes null parameters to an empty parameter object.
	priority := 1
	request.Streams.Subscriptions = []syncproto.Subscription{{Stream: "projects", Priority: &priority}}
	explicit, _ := checkpoint(plan, "alice")
	if len(explicit.Buckets) != 1 || len(explicit.Buckets[0].Subscriptions) != 2 ||
		explicit.Buckets[0].Subscriptions[0].Sub == nil || explicit.Buckets[0].Subscriptions[1].Default == nil ||
		explicit.Buckets[0].Priority != 1 {
		t.Fatalf("explicit subscription: %+v", explicit)
	}

	replacement, err := streams.Compile([]byte(`version: 1
streams:
  projects:
    query: SELECT id FROM projects WHERE org_id = subscription.parameter('org')
`))
	if err != nil {
		t.Fatal(err)
	}
	replica.plan = replacement
	request.Streams.Subscriptions[0].Parameters = map[string]json.RawMessage{"org": json.RawMessage(`"org2"`)}
	replay()
	current, version := checkpoint(replacement, "alice")
	if version != generation+1 || len(current.Buckets) != 1 || current.Buckets[0].Name == moved.Buckets[0].Name {
		t.Fatalf("config activation: %+v version %d", current, version)
	}
}

func TestEnumArraysUseTypedDownloadProjection(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "enums.db")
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

	for _, statement := range []string{
		`CREATE TABLE _collections (name TEXT, fields TEXT, type TEXT, system BOOLEAN)`,
		`INSERT INTO _collections VALUES ('tasks','[{"name":"tags","type":"select","valueType":"int","maxSelect":3}]', 'base', false)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, category INTEGER, tags TEXT, ordinary TEXT)`,
	} {
		if _, err := writer.NewQuery(statement).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	columns, err := tableColumns(ctx, tx, "tasks")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := streams.Compile([]byte("version: 1\nstreams:\n  tasks:\n    auto_subscribe: true\n    query: SELECT id, category, tags AS codes, ordinary FROM tasks\n"))
	if err != nil {
		t.Fatal(err)
	}
	projection := plan.Tables["tasks"][0].Projection("tasks", columns)
	rows, err := projection.Evaluate(ctx, []any{"t1", int64(0), "[0,2]", "[0,2]", int64(1)})
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("expected projected row: %v", rows.Err())
	}
	_, _, data, err := projection.Scan(rows)
	if err != nil || data != `{"category":0,"codes":[0,2],"id":"t1","ordinary":"[0,2]"}` {
		t.Fatalf("got %+v, %v", data, err)
	}
}

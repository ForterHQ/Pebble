package syncserver

import (
	"context"
	"encoding/json"
	"testing"

	"pebble/server/sync/protocol"
)

func TestOrdinaryColumnDDLOnlyChangesRowsWrittenBySource(t *testing.T) {
	ctx := context.Background()
	store, exec, replicate := streamFixture(t, ctx)
	if _, err := store.stageConfig(ctx, []byte("version: 1\nstreams:\n  docs:\n    auto_subscribe: true\n    query: SELECT * FROM docs\n"), false); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO docs VALUES ('updated','old'),('untouched','unchanged')")
	replicate(processing)

	checkpoint := func() (syncproto.Checkpoint, int64) {
		t.Helper()
		cp, generation, err := store.checkpoint(ctx, "user", syncproto.Request{}, nil, nil)
		if err != nil || len(cp.Buckets) != 1 {
			t.Fatalf("checkpoint %+v: %v", cp, err)
		}
		return cp, generation
	}
	initial, version := checkpoint()
	exec("UPDATE docs SET category='before DDL' WHERE id='updated'")
	exec("ALTER TABLE docs ADD COLUMN archived INTEGER NOT NULL DEFAULT 0")
	exec("ALTER TABLE docs ADD COLUMN label_temp TEXT NOT NULL DEFAULT ''")
	exec("ALTER TABLE docs RENAME COLUMN label_temp TO label")
	exec("UPDATE docs SET archived=1 WHERE id='updated'")
	replicate(active)
	afterAdd, generation := checkpoint()
	if generation != version || afterAdd.Buckets[0].Name != initial.Buckets[0].Name {
		t.Fatalf("ordinary DDL replaced the sync generation: %d -> %d", version, generation)
	}

	assertPage := func(from, until syncproto.Checkpoint, expected ...map[string]any) {
		t.Helper()
		page, err := store.Page(ctx, until.Buckets[0].Name, from.LastOp, until.LastOp)
		if err != nil || len(page.Operations) != len(expected) {
			t.Fatalf("page %+v: %v, expected %v", page, err, expected)
		}
		for i, want := range expected {
			op := page.Operations[i]
			var data map[string]any
			if err := json.Unmarshal([]byte(op.Data), &data); err != nil || op.Kind != "PUT" || op.RowID != "updated" {
				t.Fatalf("unexpected op %+v: %v", op, err)
			}
			if len(data) != len(want) {
				t.Fatalf("payload %v, expected %v", data, want)
			}
			for name, value := range want {
				if data[name] != value {
					t.Fatalf("payload %v, expected %v", data, want)
				}
			}
		}
	}
	assertPage(initial, afterAdd,
		map[string]any{"id": "updated", "category": "before DDL"},
		map[string]any{"id": "updated", "category": "before DDL", "archived": float64(1), "label": ""})

	exec("ALTER TABLE docs DROP COLUMN archived")
	replicate(active)
	afterDrop, generation := checkpoint()
	if generation != version || afterDrop.LastOp != afterAdd.LastOp {
		t.Fatalf("dropping a column alone changed bucket data: %+v", afterDrop)
	}
	exec("UPDATE docs SET category='after DDL' WHERE id='updated'")
	replicate(active)
	afterUpdate, _ := checkpoint()
	assertPage(afterDrop, afterUpdate, map[string]any{"id": "updated", "category": "after DDL", "label": ""})
}

func TestDroppedFilterColumnRemovesPersistedMemberships(t *testing.T) {
	ctx := context.Background()
	store, exec, replicate := streamFixture(t, ctx)
	exec("CREATE TABLE access (id TEXT PRIMARY KEY, reader TEXT, category TEXT)")
	exec("CREATE TABLE other (id TEXT PRIMARY KEY)")
	exec("INSERT INTO docs VALUES ('updated','a'),('deleted','a')")
	exec("INSERT INTO access VALUES ('granted','alice','a')")
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  filtered:
    auto_subscribe: true
    query: SELECT * FROM docs WHERE docs.category = 'a'
  shared:
    auto_subscribe: true
    query: SELECT * FROM docs WHERE category IN (SELECT access.category FROM access WHERE reader = auth.user_id())
  other:
    auto_subscribe: true
    query: SELECT * FROM other
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	checkpoint := func() (syncproto.Checkpoint, int64) {
		t.Helper()
		cp, version, err := store.checkpoint(ctx, "alice", syncproto.Request{}, nil, map[string]any{"sub": "alice"})
		if err != nil {
			t.Fatal(err)
		}
		return cp, version
	}
	initial, generation := checkpoint()
	if len(initial.Buckets) != 3 {
		t.Fatalf("initial checkpoint: %+v", initial)
	}
	exec("ALTER TABLE access DROP COLUMN category")
	exec("UPDATE access SET reader='alice' WHERE id='granted'")
	replicate(active)
	revoked, rev := checkpoint()
	if rev != generation || len(revoked.Buckets) != 2 {
		t.Fatalf("lookup result after dropped column: %+v (generation %d)", revoked, rev)
	}

	exec("ALTER TABLE docs DROP COLUMN category")
	exec("UPDATE docs SET id=id WHERE id='updated'")
	exec("DELETE FROM docs WHERE id='deleted'")
	exec("INSERT INTO other VALUES ('progress')")
	replicate(active)
	after, actualGeneration := checkpoint()
	if actualGeneration != generation || len(after.Buckets) != 2 {
		t.Fatalf("replication after dropped column: %+v (generation %d)", after, actualGeneration)
	}
	page, err := store.Page(ctx, "1#filtered|0[]", revoked.LastOp, after.LastOp)
	if err != nil || len(page.Operations) != 2 ||
		page.Operations[0].Kind != "REMOVE" || page.Operations[0].RowID != "updated" ||
		page.Operations[1].Kind != "REMOVE" || page.Operations[1].RowID != "deleted" {
		t.Fatalf("persisted bucket removals: %+v, %v", page, err)
	}
	page, err = store.Page(ctx, "1#other|0[]", revoked.LastOp, after.LastOp)
	if err != nil || len(page.Operations) != 1 || page.Operations[0].RowID != "progress" {
		t.Fatalf("unrelated replication: %+v, %v", page, err)
	}
}

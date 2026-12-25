package syncserver

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/pebble/pebble"
	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/filesystem"
	"pebble/server/storage/tursodb"
)

func TestChunkResumeAndDuplicate(t *testing.T) {
	path := t.TempDir() + "/upload"
	h := chunkHeader{Size: 6}
	for _, step := range []struct {
		offset int64
		body   string
		want   int64
	}{
		{0, "abc", 3}, {0, "abc", 3}, {0, "", 3}, {5, "z", 3}, {3, "def", 6},
	} {
		h.Offset = step.offset
		if n, err := writeChunk(path, h, []byte(step.body)); err != nil || n != step.want {
			t.Fatalf("step %+v got %d %v", step, n, err)
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "abcdef" {
		t.Fatalf("resume: %q %v", data, err)
	}
}

func TestManagedAssetLifecycle(t *testing.T) {
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ResetBootstrapState()
	exec := func(statement string) {
		t.Helper()
		if _, err := app.DB().NewQuery(statement).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	exec(assetDDL)
	app.OnRecordCreateExecute().BindFunc(func(e *core.RecordEvent) error { return trackAssets(e, false) })
	app.OnRecordUpdateExecute().BindFunc(func(e *core.RecordEvent) error { return trackAssets(e, false) })
	app.OnRecordDeleteExecute().BindFunc(func(e *core.RecordEvent) error { return trackAssets(e, true) })
	app.OnCollectionUpdateExecute().BindFunc(func(e *core.CollectionEvent) error { return trackAssetFields(e, false) })
	app.OnCollectionDeleteExecute().BindFunc(func(e *core.CollectionEvent) error { return trackAssetFields(e, true) })
	col := core.NewBaseCollection("documents")
	col.Fields.Add(&core.FileField{Name: "cover"}, &core.TextField{Name: "title"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	fs, err := app.NewFilesystem()
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close()
	create := func() (*core.Record, string) {
		t.Helper()
		r := core.NewRecord(col)
		file, err := filesystem.NewFileFromBytes([]byte("hello"), "report.txt")
		if err != nil {
			t.Fatal(err)
		}
		r.Set("cover", file)
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
		id := r.GetString("cover")
		a, err := readAsset(app, id)
		if err != nil || a.Status != "attached" || a.Name != "report.txt" || a.Size != 5 {
			t.Fatalf("attachment %+v %v", a, err)
		}
		if ok, err := fs.Exists(assetKey(id)); err != nil || !ok {
			t.Fatalf("stored object %s %v", id, err)
		}
		return r, id
	}
	detached := func(id string) {
		t.Helper()
		a, err := readAsset(app, id)
		if err != nil || a.Status != "detached" || a.Due <= time.Now().Unix() {
			t.Fatalf("missing job %+v %v", a, err)
		}
		if ok, err := fs.Exists(assetKey(id)); err != nil || !ok {
			t.Fatalf("removed before retention %v", err)
		}
	}
	r, first := create()
	abort := errors.New("abort")
	var orphan string
	if err := app.RunInTransaction(func(tx core.App) error {
		r := core.NewRecord(col)
		file, err := filesystem.NewFileFromBytes([]byte("rollback"), "rollback.txt")
		if err != nil {
			return err
		}
		r.Set("cover", file)
		if err := tx.Save(r); err != nil {
			return err
		}
		orphan = r.GetString("cover")
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	// Simulate a crash after committing another object but before removing its marker.
	if err := os.WriteFile(app.DataDir()+"/asset-journal/"+first, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := recoverAssetJournal(context.Background(), app, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if a, err := readAsset(app, orphan); err != nil || a.Status != "deleting" {
		t.Fatalf("orphan recovery: %+v %v", a, err)
	}
	if err := cleanupAssets(context.Background(), app); err != nil {
		t.Fatal(err)
	}
	if exists, err := fs.Exists(assetKey(orphan)); err != nil || exists {
		t.Fatalf("rollback cleanup: %v %v", exists, err)
	}
	if exists, err := fs.Exists(assetKey(first)); err != nil || !exists {
		t.Fatalf("committed file removed: %v %v", exists, err)
	}
	if err := app.RunInTransaction(func(tx core.App) error {
		copy, err := tx.FindRecordById(col, r.Id)
		if err != nil {
			return err
		}
		copy.Set("cover", "")
		if err := tx.Save(copy); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if a, err := readAsset(app, first); err != nil || a.Status != "attached" {
		t.Fatalf("rollback %+v %v", a, err)
	}
	r.Set("cover", "")
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	detached(first)
	deleted, second := create()
	if err := app.Delete(deleted); err != nil {
		t.Fatal(err)
	}
	detached(second)
	_, third := create()
	col.Fields.RemoveByName("cover")
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	detached(third)
	col.Fields.Add(&core.FileField{Name: "cover"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	_, fourth := create()
	if err := app.Delete(col); err != nil {
		t.Fatal(err)
	}
	detached(fourth)
	exec("UPDATE _pebble_assets SET due=1")
	if err := cleanupAssets(context.Background(), app); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first, second, third, fourth} {
		if ok, err := fs.Exists(assetKey(id)); err != nil || ok {
			t.Fatalf("orphan %s: %v", id, err)
		}
		if _, err := readAsset(app, id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("job not retired: %v", err)
		}
	}
}

func TestAssetProjectionTracksOnlyVisibleReferences(t *testing.T) {
	ctx := context.Background()
	store, exec, replicate := streamFixture(t, ctx)
	exec("CREATE TABLE _collections (id TEXT PRIMARY KEY,name TEXT,fields TEXT,type TEXT,system BOOLEAN)")
	exec(`INSERT INTO _collections VALUES ('docs_id','docs','[{"name":"cover","id":"f","type":"file","protected":true}]','base',false)`)
	exec("ALTER TABLE docs ADD COLUMN cover TEXT")
	id := "pa_12345678901234567890123456789012"
	exec("INSERT INTO docs VALUES ('r','before','" + id + "')")
	exec("INSERT INTO _pebble_assets (id,collection_id,record_id,field_id,owner,name,size,checksum,created_at,status) VALUES ('" + id + "','docs_id','r','f','owner','original',10,'hash',1,'attached')")
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  photos:
    auto_subscribe: true
    query: SELECT id, cover AS photo FROM docs WHERE category != 'hidden'
  titles:
    auto_subscribe: true
    query: SELECT id, category FROM docs
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	assertCount := func(want int) {
		t.Helper()
		var n int
		if err := store.DB.QueryRow("SELECT COUNT(*) FROM _pebble_sync_operations WHERE object_type='_pebble_assets'").Scan(&n); err != nil || n != want {
			t.Fatalf("metadata changes %d, want %d: %v", n, want, err)
		}
	}
	assertCount(1)
	exec("UPDATE docs SET category='renamed'")
	replicate(active)
	assertCount(1)
	exec(`UPDATE _pebble_assets SET metadata='{"width":10}'`)
	replicate(active)
	assertCount(2)
	var width int
	if err := store.DB.QueryRow(`SELECT json_extract(data,'$.metadata.width') FROM _pebble_sync_operations WHERE object_type='_pebble_assets' ORDER BY op_id DESC LIMIT 1`).Scan(&width); err != nil || width != 10 {
		t.Fatalf("metadata update %d: %v", width, err)
	}
	exec("UPDATE docs SET category='hidden'")
	replicate(active)
	assertCount(3)
	var n int
	if err := store.DB.QueryRow("SELECT COUNT(*) FROM _pebble_sync_members_by_source WHERE object_type='_pebble_assets'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("still visible: %d %v", n, err)
	}
}

func TestAssetStagingQuotaAndExpiry(t *testing.T) {
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ResetBootstrapState()
	if _, err := app.DB().NewQuery(assetDDL).Execute(); err != nil {
		t.Fatal(err)
	}
	a := asset{ID: "pa_00000000000000000000000000000001", Owner: "one", Status: "uploaded", Size: 1 << 30, Due: 1}
	if err := reserveAsset(app, a); err != nil {
		t.Fatal(err)
	}
	b := a
	b.ID = "pa_00000000000000000000000000000002"
	b.Size = 1
	b.Status = "uploading"
	if err := reserveAsset(app, b); !errors.Is(err, errAssetQuota) {
		t.Fatalf("quota: %v", err)
	}
	if _, err := readAsset(app, b.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("reservation leaked: %v", err)
	}
	b.Owner = "two"
	if err := reserveAsset(app, b); err != nil {
		t.Fatal(err)
	}
	fs, err := app.NewFilesystem()
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Close()
	if err := fs.Upload([]byte("complete"), assetKey(a.ID)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(app.DataDir()+"/asset-uploads", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partialFile(app, b.ID), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := cleanupAssets(context.Background(), app); err != nil {
		t.Fatal(err)
	}
	if exists, err := fs.Exists(assetKey(a.ID)); err != nil || exists {
		t.Fatalf("expired upload: %v %v", exists, err)
	}
	if _, err := os.Stat(partialFile(app, b.ID)); !os.IsNotExist(err) {
		t.Fatalf("expired partial file: %v", err)
	}
}

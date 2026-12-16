package syncserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pebble/server/storage/tursodb"
	"pebble/server/sync/protocol"
)

func TestInitRejectsOldSyncStorageWithoutChangingIt(t *testing.T) {
	ctx := context.Background()
	for _, fixture := range []struct{ schema, column string }{
		{`CREATE TABLE _pebble_sync_write_checkpoints (principal TEXT, client_id TEXT, request_id INTEGER, source_head INTEGER, requested_at INTEGER)`, "guard"},
		{`CREATE TABLE _pebble_sync_sync_configs (id INTEGER PRIMARY KEY, status TEXT, digest TEXT, content TEXT)`, "rule_mapping"},
	} {
		t.Run(fixture.column, func(t *testing.T) {
			db, err := tursodb.OpenInternal(filepath.Join(t.TempDir(), "data.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.ExecContext(ctx, fixture.schema); err != nil {
				t.Fatal(err)
			}
			store := &Store{DB: db}
			if err := store.Init(ctx); err == nil || !strings.Contains(err.Error(), fixture.column) {
				t.Fatalf("expected obsolete storage to be rejected: %v", err)
			}
			var count int
			if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_schema WHERE name GLOB '_pebble_sync_*'").Scan(&count); err != nil || count != 1 {
				t.Fatalf("failed initialization changed the database: %d objects, %v", count, err)
			}
		})
	}
}

func TestConfigDeploymentPublishesSnapshotAtomically(t *testing.T) {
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
	snapshotDB, err := tursodb.OpenInternal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshotDB.Close()

	exec := func(statement string) {
		t.Helper()
		if _, err := writer.NewQuery(statement).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE documents (id TEXT PRIMARY KEY, section TEXT)")
	exec("INSERT INTO documents VALUES ('a','old'),('b','new')")
	store := &Store{DB: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	replicate := func(status configStatus) {
		t.Helper()
		job := Replicator{store: store, status: status}
		if status == processing {
			job.source = snapshotDB
		}
		if _, err := job.replicateConfig(ctx); err != nil {
			t.Fatal(err)
		}
	}
	stage := func(content string) syncConfig {
		t.Helper()
		config, err := store.stageConfig(ctx, []byte(content), false)
		if err != nil {
			t.Fatal(err)
		}
		return config
	}
	assertCheckpoint := func(name string, count, version int64) {
		t.Helper()
		cp, gotVersion, err := store.checkpoint(ctx, "u", syncproto.Request{}, nil, nil)
		if err != nil || gotVersion != version || len(cp.Buckets) != 1 || cp.Buckets[0].Count != count ||
			!strings.Contains(cp.Buckets[0].Name, "#"+name+"|") {
			t.Fatalf("checkpoint for %s: %+v, version=%d, err=%v", name, cp, gotVersion, err)
		}
	}
	configuration := func(name, section string) string {
		return "version: 1\nstreams:\n  " + name + ":\n    auto_subscribe: true\n    query: SELECT * FROM documents WHERE section = '" + section + "'\n"
	}

	first := stage(configuration("first", "old"))
	if _, _, err := store.checkpoint(ctx, "u", syncproto.Request{}, nil, nil); !errors.Is(err, errReplicaUnavailable) {
		t.Fatalf("unpublished config returned a checkpoint: %v", err)
	}
	replicate(processing)
	assertCheckpoint("first", 1, 1)

	second := stage(configuration("second", "new"))
	if _, err := store.stageConfig(ctx, nil, true); !errors.Is(err, errConfigBusy) {
		t.Fatalf("reprocess during config deployment: %v", err)
	}
	if _, err := store.stageConfig(ctx, []byte("invalid"), false); err == nil {
		t.Fatal("invalid configuration was accepted")
	}
	if same := stage(configuration("second", "new")); same.ID != second.ID {
		t.Fatal("identical pending config was staged again")
	}
	exec("INSERT INTO documents VALUES ('c','old'),('d','new')")
	replicate(active)
	assertCheckpoint("first", 2, 1)

	// A replacement running against a persisted processing config continues
	// after the process restarts and activates within the same generation.
	store = &Store{DB: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	assertCheckpoint("second", 2, 1)
	if err := store.terminateStoppedConfigs(ctx); err != nil {
		t.Fatal(err)
	}
	var status configStatus
	if err := db.QueryRowContext(ctx, "SELECT status FROM _pebble_sync_sync_configs WHERE id=?", first.ID).Scan(&status); err != nil || status != terminated {
		t.Fatalf("replaced config: %s %v", status, err)
	}
	if got, err := store.stageConfig(ctx, nil, true); err != nil || got.ID <= second.ID {
		t.Fatalf("reprocess config: %+v %v", got, err)
	}
	assertCheckpoint("second", 2, 1)
	replicate(processing)
	assertCheckpoint("second", 2, 2)
	if err := db.QueryRowContext(ctx, "SELECT id FROM _pebble_sync_sync_configs WHERE status=?", processing).Scan(new(int64)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("processing config after activation: %v", err)
	}

	invalid := []byte("version: 1\nstreams:\n  broken:\n    auto_subscribe: true\n    query: SELECT id, documents.optional_column AS value FROM documents\n")
	if _, err := store.stageConfig(ctx, invalid, false); err == nil || !strings.Contains(err.Error(), "optional_column") {
		t.Fatalf("invalid source projection was not rejected before deployment: %v", err)
	}
	exec("ALTER TABLE documents ADD COLUMN optional_column TEXT")
	failed := stage(string(invalid))
	exec("ALTER TABLE documents DROP COLUMN optional_column")
	replicate(active)
	job := Replicator{store: store, status: processing, source: snapshotDB}
	if _, err := job.replicateConfig(ctx); err == nil {
		t.Fatal("expected replacement snapshot to fail on an unavailable source column")
	}
	assertCheckpoint("second", 2, 2)
	var message, timestamp string
	if err := db.QueryRowContext(ctx, "SELECT last_error,last_error_at FROM _pebble_sync_sync_configs WHERE id=?", failed.ID).Scan(&message, &timestamp); err != nil ||
		message == "" || timestamp == "" {
		t.Fatalf("processing error was not available to diagnostics: %q %q %v", message, timestamp, err)
	}
}

func TestClientSchemaValidationChecksProjectionAndSourceType(t *testing.T) {
	ctx := context.Background()
	store, exec, _ := streamFixture(t, ctx)
	exec("ALTER TABLE docs ADD COLUMN visits INTEGER")
	config := []byte("version: 1\nstreams:\n  feed:\n    query: SELECT id, category AS title, visits FROM docs\n")
	var schema clientSchema
	if err := json.Unmarshal([]byte(`{"tables":[{"name":"docs","columns":[{"name":"title","type":"text"},{"name":"visits","type":"text"},{"name":"old","type":"text"}]}]}`), &schema); err != nil {
		t.Fatal(err)
	}
	if _, err := store.stageConfigWithSchema(ctx, config, false, &schema); err == nil ||
		!strings.Contains(err.Error(), "docs.visits") || !strings.Contains(err.Error(), "docs.old") {
		t.Fatalf("missing projection or mismatched type passed: %v", err)
	}
	schema.Tables[0].Columns = schema.Tables[0].Columns[:2]
	schema.Tables[0].Columns[1].Type = "integer"
	if _, err := store.stageConfigWithSchema(ctx, config, false, &schema); err != nil {
		t.Fatal(err)
	}
	schema.Tables[0].Columns = schema.Tables[0].Columns[1:]
	for _, tc := range []struct{ projection, want string }{
		{"category AS visits, *", "integer"},
		{"*, category AS visits", "text"},
	} {
		config := []byte("version: 1\nstreams:\n  feed:\n    query: SELECT " + tc.projection + " FROM docs\n")
		schema.Tables[0].Columns[0].Type = tc.want
		if _, err := store.stageConfigWithSchema(ctx, config, false, &schema); err != nil {
			t.Fatalf("%s: %v", tc.projection, err)
		}
	}
}

func TestChangedCompilerDigestPublishesOneReplacementSnapshot(t *testing.T) {
	ctx := context.Background()
	store, exec, replicate := streamFixture(t, ctx)
	input := []byte(`version: 1
streams:
  docs:
    auto_subscribe: true
    query: SELECT * FROM docs
`)
	first, err := store.stageConfig(ctx, input, false)
	if err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO docs VALUES ('first','published')")
	replicate(processing)
	exec("UPDATE _pebble_sync_sync_configs SET digest='old' WHERE status='ACTIVE'")
	exec("INSERT INTO docs VALUES ('second','replayed only by the replacement')")
	replicate(active)
	original, generation, err := store.checkpoint(ctx, "user", syncproto.Request{}, nil, nil)
	if err != nil || generation != 1 || len(original.Buckets) != 1 || original.Buckets[0].Count != 1 {
		t.Fatalf("checkpoint while replacement is staged: %+v, generation %d, error %v", original, generation, err)
	}
	// A persisted deployment may also have been staged before the compiler changed.
	exec("UPDATE _pebble_sync_sync_configs SET digest='old' WHERE status='PROCESSING'")
	replicate(processing)
	replicate(active)
	current, generation, err := store.checkpoint(ctx, "user", syncproto.Request{}, nil, nil)
	if err != nil || generation != 2 || len(current.Buckets) != 1 || current.Buckets[0].Count != 2 {
		t.Fatalf("replacement checkpoint: %+v, generation %d, error %v", current, generation, err)
	}
	var digest string
	var pending int
	err = store.DB.QueryRowContext(ctx, `SELECT digest,(SELECT COUNT(*) FROM _pebble_sync_sync_configs WHERE status='PROCESSING')
		FROM _pebble_sync_sync_configs WHERE status='ACTIVE'`).Scan(&digest, &pending)
	if err != nil || pending != 0 || digest != first.Digest {
		t.Fatalf("active digest %q, pending %d, error %v", digest, pending, err)
	}
}

func TestErroredConfigServesLastCheckpointUntilReplacement(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data.db")
	writer, err := tursodb.Connect(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.NewQuery("CREATE TABLE notes (id TEXT PRIMARY KEY)").Execute(); err != nil {
		t.Fatal(err)
	}
	db, err := tursodb.OpenInternal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &Store{DB: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	config, err := store.stageConfig(ctx, []byte("version: 1\nstreams: {}\n"), false)
	if err != nil {
		t.Fatal(err)
	}
	replica := Replicator{store: store, status: processing}
	if _, err := replica.replicateConfig(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := store.stageConfig(ctx, []byte("version: 1\nstreams: {}\n# newer deployment\n"), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.recoverActiveConfig(ctx, config.ID, errors.New("CDC cursor lost")); err != nil {
		t.Fatal(err)
	}
	assertConfig := func(id int64, status configStatus) {
		t.Helper()
		var got configStatus
		if err := db.QueryRowContext(ctx, "SELECT status FROM _pebble_sync_sync_configs WHERE id=?", id).Scan(&got); err != nil || got != status {
			t.Fatalf("config %d: %q %v, want %q", id, got, err, status)
		}
	}
	assertConfig(config.ID, errored)
	assertConfig(pending.ID, processing)
	if _, version, err := store.checkpoint(ctx, "u", syncproto.Request{}, nil, nil); err != nil || version != 1 {
		t.Fatalf("checkpoint while recovering: version %d, %v", version, err)
	}
	if _, err := replica.replicateConfig(ctx); err != nil {
		t.Fatal(err)
	}
	assertConfig(config.ID, stopped)
	assertConfig(pending.ID, active)
	if err := store.recoverActiveConfig(ctx, config.ID, errors.New("stale replication error")); err != nil {
		t.Fatal(err)
	}
	assertConfig(pending.ID, active)
	if _, version, err := store.checkpoint(ctx, "u", syncproto.Request{}, nil, nil); err != nil || version != 2 {
		t.Fatalf("checkpoint after recovery: version %d, %v", version, err)
	}
}

func TestIncrementalConfigReusesBucketsAndParameterIndexes(t *testing.T) {
	ctx := context.Background()
	store, exec, replicate := streamFixture(t, ctx)
	exec("CREATE TABLE access (id TEXT PRIMARY KEY, reader TEXT, category TEXT)")
	exec("INSERT INTO access VALUES ('grant','alice','a')")
	exec("INSERT INTO docs VALUES ('a','a'),('b','b')")
	stage := func(yaml string) syncConfig {
		t.Helper()
		got, err := store.stageConfig(ctx, []byte("version: 1\nstreams:\n"+yaml), false)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	const original = "  shared:\n    auto_subscribe: true\n    query: SELECT * FROM docs WHERE category IN (SELECT category FROM access WHERE reader = auth.user_id())\n"
	const renamed = "  renamed:\n    auto_subscribe: true\n    query: SELECT * FROM docs WHERE category IN (SELECT category FROM access WHERE reader = auth.user_id())\n"
	const additional = "  added:\n    auto_subscribe: true\n    query: SELECT * FROM docs WHERE category = 'b'\n"
	first := stage(original)
	replicate(processing)
	claims := map[string]any{"sub": "alice"}
	request := syncproto.Request{}
	read := func() (syncproto.Checkpoint, int64, int64) {
		t.Helper()
		snapshot, _, err := store.checkpointAfter(ctx, "user", request, nil, claims, nil)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.checkpoint, snapshot.version, snapshot.configID
	}
	initial, version, _ := read()
	if len(initial.Buckets) != 1 || initial.LastOp != 3 {
		t.Fatalf("initial checkpoint: %+v", initial)
	}
	name := initial.Buckets[0].Name
	exec("INSERT INTO docs VALUES ('c','a')")
	next := stage(renamed + additional)
	replicate(processing)
	if cp, _, id := read(); id != first.ID || cp.LastOp != initial.LastOp {
		t.Fatalf("configuration activated before active replication caught up: %+v", cp)
	}
	replicate(active)
	caughtUp, _, _ := read()
	replicate(processing)
	current, gen, configID := read()
	if gen != version || configID != next.ID || len(current.Buckets) != 2 || current.LastOp != caughtUp.LastOp+1 {
		t.Fatalf("incremental checkpoint: %+v (generation %d, config %d)", current, gen, configID)
	}
	reused := slices.IndexFunc(current.Buckets, func(bucket syncproto.Bucket) bool { return bucket.Name == name })
	if reused < 0 || !equalChecksum(caughtUp.Buckets[0], current.Buckets[reused]) {
		t.Fatalf("existing bucket wasn't reused: %+v -> %+v", caughtUp.Buckets, current.Buckets)
	}
	page, err := store.Page(ctx, name, initial.LastOp, current.LastOp)
	if err != nil || len(page.Operations) != 1 || page.Operations[0].RowID != "c" {
		t.Fatalf("existing cursor did not survive deployment: %+v %v", page, err)
	}
	var parameters int
	if err := store.DB.QueryRow("SELECT count(*) FROM _pebble_sync_parameters").Scan(&parameters); err != nil || parameters != 1 {
		t.Fatalf("reused parameter index was rebuilt: %d %v", parameters, err)
	}

	// A metadata-only change keeps the operation and generation watermarks.
	observed := &streamCheckpoint{checkpoint: current, version: gen, configID: configID, claims: claims}
	metadata := stage(strings.Replace(renamed, "auto_subscribe: true", "auto_subscribe: false", 1) + additional)
	replicate(processing)
	snapshot, changed, err := store.checkpointAfter(ctx, "user", request, nil, claims, observed)
	cp, gen, id := snapshot.checkpoint, snapshot.version, snapshot.configID
	if err != nil || !changed || gen != version || id != metadata.ID || len(cp.Buckets) != 1 || cp.LastOp != current.LastOp {
		t.Fatalf("metadata change skipped at the same op: %+v (generation %d, config %d, changed %v): %v", cp, gen, id, changed, err)
	}
	if _, _, valid, err := store.operationBatch(ctx, current.LastOp, version, current.Buckets, nil, configID); err != nil || valid {
		t.Fatalf("operation reader used an obsolete config: valid=%v err=%v", valid, err)
	}
	stage(renamed)
	replicate(processing)
	var retired int
	if err := store.DB.QueryRow("SELECT count(*) FROM _pebble_sync_buckets WHERE name LIKE '%added%'").Scan(&retired); err != nil || retired != 0 {
		t.Fatalf("retired bucket not removed: %d %v", retired, err)
	}
	stage(renamed + additional)
	replicate(processing)
	readded, gen, _ := read()
	if gen != version || len(readded.Buckets) != 2 {
		t.Fatalf("readded definition: %+v (generation %d)", readded, gen)
	}
	for _, bucket := range readded.Buckets {
		for _, old := range current.Buckets {
			if bucket.Name == old.Name && bucket.Name != name {
				t.Fatalf("reassigned a retired bucket name: %s", bucket.Name)
			}
		}
	}
	exec("DELETE FROM access WHERE id='grant'")
	replicate(active)
	revoked, _, _ := read()
	if len(revoked.Buckets) != 1 {
		t.Fatalf("remapped index did not revoke access during replay: %+v", revoked)
	}
}

package sync

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"pebble/server/sync/protocol"
)

func TestManagedSchemaCapturesUpdatesAndMetadata(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "managed.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var schema Schema
	if err := json.Unmarshal([]byte(`{"tables":[
		{"name":"items","view_name":"visible_items","columns":[{"name":"title","type":"text"},{"name":"score","type":"integer"}],
		 "include_metadata":true,"include_old":["title"],"include_old_only_when_changed":true,"ignore_empty_update":true,
		 "indexes":[{"name":"title_idx","columns":[{"name":"title","type":"text","ascending":false}]}]},
		{"name":"private_items","local_only":true,"insert_only":true,"direct":true,"columns":[{"name":"title","type":"text"}]},
		{"name":"outbox","insert_only":true,"columns":[{"name":"title","type":"text"}]}
	]}`), &schema); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceSchema(ctx, schema); err != nil {
		t.Fatal(err)
	}
	write := func(statements ...string) int64 {
		t.Helper()
		queries := make([]Statement, len(statements))
		for i, statement := range statements {
			queries[i].SQL = statement
		}
		id, err := db.WriteSQL(ctx, queries)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	if id := write("INSERT INTO private_items VALUES('local','local')", "UPDATE private_items SET title='still local'"); id != 0 {
		t.Fatalf("local-only transaction %d", id)
	}
	if _, err := db.WriteSQL(ctx, []Statement{{SQL: "INSERT INTO visible_items(id,title) VALUES('discarded','one'), ('','two')"}}); err == nil {
		t.Fatal("expected an empty synced ID to abort the write")
	}
	rows, err := db.QuerySQL(ctx, Statement{SQL: "SELECT id FROM visible_items"})
	if err != nil || len(rows) != 0 {
		t.Fatalf("invalid write left visible rows: %+v, %v", rows, err)
	}
	id := write(
		`INSERT INTO visible_items(id,title,_metadata) VALUES('i',json('{"text":1}'),'insert')`,
		"UPDATE visible_items SET title=NULL,_metadata='update' WHERE id='i'",
		"UPDATE visible_items SET title=NULL WHERE id='i'",
		"UPDATE visible_items SET _deleted=1,_metadata='delete' WHERE id='i'",
	)
	upload, err := db.nextUpload(ctx, "client")
	if err != nil || id != 1 || upload.TxID != id || len(upload.Entries) != 3 {
		t.Fatalf("upload %+v, id %d, %v", upload, id, err)
	}
	for i, expected := range []string{
		`{"action":"PUT","collection":"items","row_id":"i","metadata":"insert","values":{"title":"{\"text\":1}"}}`,
		`{"action":"PATCH","collection":"items","row_id":"i","previous":{"title":"{\"text\":1}"},"metadata":"update","values":{"title":null}}`,
		`{"action":"DELETE","collection":"items","row_id":"i","previous":{"title":null},"metadata":"delete"}`,
	} {
		got, err := json.Marshal(upload.Entries[i])
		if err != nil || string(got) != expected {
			t.Fatalf("entry %d = %s, %v; want %s", i, got, err, expected)
		}
	}
	if err := db.completeUpload(ctx, upload, ""); err != nil {
		t.Fatal(err)
	}
	var target int64
	if _, err := db.sql.Exec("UPDATE pebble_sync_state SET target=0"); err != nil {
		t.Fatal(err)
	}
	id = write("INSERT INTO outbox VALUES('queued','only queued')")
	rows, err = db.QuerySQL(ctx, Statement{SQL: "SELECT * FROM outbox"})
	if err != nil || len(rows) != 0 || id != 2 {
		t.Fatalf("insert-only rows %+v, id %d, %v", rows, id, err)
	}
	if err := db.sql.QueryRow("SELECT target FROM pebble_sync_state").Scan(&target); err != nil || target != 0 {
		t.Fatalf("manual CRUD set a write checkpoint target %d, %v", target, err)
	}
	upload, err = db.nextUpload(ctx, "client")
	if err != nil || upload.TxID != id || len(upload.Entries) != 1 || upload.Entries[0].Op != "PUT" {
		t.Fatalf("insert-only upload %+v, %v", upload, err)
	}
}

func TestManagedTableVersionChangesOnlyForCommittedRowChanges(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "versions.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.ReplaceSchema(ctx, Schema{Tables: []Table{{
		Name: "items", Direct: true, Columns: []Column{{Name: "title", Type: "TEXT"}},
	}}}); err != nil {
		t.Fatal(err)
	}
	version := func() int64 {
		t.Helper()
		var value int64
		if err := db.sql.QueryRowContext(ctx, "SELECT version FROM pebble_sync_managed_versions WHERE name='items'").Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	initial := version()
	if _, err := db.WriteSQL(ctx, []Statement{{SQL: "INSERT INTO items(id,title) VALUES('one','same')"}}); err != nil {
		t.Fatal(err)
	}
	inserted := version()
	if inserted != initial+1 {
		t.Fatalf("insert version %d, want %d", inserted, initial+1)
	}
	if _, err := db.WriteSQL(ctx, []Statement{{SQL: "UPDATE items SET title='same' WHERE id='one'"}}); err != nil {
		t.Fatal(err)
	}
	if got := version(); got != inserted {
		t.Fatalf("unchanged update version %d, want %d", got, inserted)
	}
	if _, err := db.WriteSQL(ctx, []Statement{
		{SQL: "UPDATE items SET title='rolled back' WHERE id='one'"},
		{SQL: "UPDATE missing_table SET title='failure'"},
	}); err == nil {
		t.Fatal("expected the transaction to roll back")
	}
	if got := version(); got != inserted {
		t.Fatalf("rolled-back update version %d, want %d", got, inserted)
	}
	if _, err := db.WriteSQL(ctx, []Statement{{SQL: "UPDATE items SET title='changed' WHERE id='one'"}}); err != nil {
		t.Fatal(err)
	}
	committed := version()
	if committed != inserted+1 {
		t.Fatalf("changed row version %d, want %d", committed, inserted+1)
	}
	if err := db.ReplaceSchema(ctx, Schema{}); err != nil {
		t.Fatal(err)
	}
	if got := version(); got != committed+1 {
		t.Fatalf("removed table version %d, want %d", got, committed+1)
	}
}

func TestCheckpointInvalidatesOnlyChangedManagedTables(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "checkpoint.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.ReplaceSchema(ctx, Schema{Tables: []Table{
		{Name: "todos", Columns: []Column{{Name: "title", Type: "TEXT"}}},
		{Name: "tags"},
	}}); err != nil {
		t.Fatal(err)
	}
	checkVersions := func(todos, tags int64) {
		t.Helper()
		var actualTodos, actualTags int64
		err := db.sql.QueryRowContext(ctx, `SELECT
			(SELECT version FROM pebble_sync_managed_versions WHERE name='todos'),
			(SELECT version FROM pebble_sync_managed_versions WHERE name='tags')`).Scan(&actualTodos, &actualTags)
		if err != nil || actualTodos != todos || actualTags != tags {
			t.Fatalf("versions (%d, %d), want (%d, %d): %v", actualTodos, actualTags, todos, tags, err)
		}
	}
	cp := syncproto.Checkpoint{Target: syncproto.Target{LastOp: 1},
		Buckets: []syncproto.Bucket{{Name: "bucket", Count: 1, Checksum: 1}}}
	notifications := 0
	publish := func(priority *int) {
		t.Helper()
		if ok, err := db.publishCheckpoint(ctx, cp, priority, nil, func() {
			notifications++
		}); !ok || err != nil {
			t.Fatalf("publish: %t %v", ok, err)
		}
	}
	if err := db.acceptPage(ctx, &syncproto.Data{Bucket: "bucket", Next: 1, Operations: []syncproto.Operation{
		{ID: 1, Kind: "PUT", Table: "todos", RowID: "one", Data: `{"title":"one"}`, Checksum: 1},
	}}); err != nil {
		t.Fatal(err)
	}
	checkVersions(1, 1)
	priority := 0
	publish(&priority)
	checkVersions(2, 1)
	if notifications != 1 {
		t.Fatalf("partial checkpoint notifications: %d", notifications)
	}
	publish(nil)
	checkVersions(2, 1)
	if notifications != 1 {
		t.Fatalf("unchanged checkpoints notified: %d", notifications)
	}
	if err := db.TriggerResync(ctx, false); err != nil {
		t.Fatal(err)
	}
	publish(nil)
	checkVersions(2, 1)
	if err := db.deleteBuckets(ctx, []string{"bucket"}); err != nil {
		t.Fatal(err)
	}
	cp.Buckets = nil
	publish(nil)
	checkVersions(3, 1)
	if notifications != 2 {
		t.Fatalf("revoked row notifications: %d", notifications)
	}
}

func TestManagedSchemaMigrationAndCheckpointProjection(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "managed.sqlite")
	db, err := Open(path, "account")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()

	table := Table{Name: "items", Columns: []Column{{Name: "score", Type: "integer"}}}
	schema := Schema{Tables: []Table{table}}
	install := func() {
		t.Helper()
		if err := db.ReplaceSchema(ctx, schema); err != nil {
			t.Fatal(err)
		}
	}
	install()
	op := syncproto.Operation{ID: 1, Kind: "PUT", Table: "items", RowID: "i", Data: `{"score":"101","later":7}`, Checksum: 1}
	if err := db.acceptPage(ctx, &syncproto.Data{Bucket: "bucket", Next: 1, Operations: []syncproto.Operation{op}}); err != nil {
		t.Fatal(err)
	}
	cp := syncproto.Checkpoint{Target: syncproto.Target{LastOp: 1}, Buckets: []syncproto.Bucket{{Name: "bucket", Checksum: 1, Priority: 3}}}
	if ok, err := db.publish(ctx, cp, nil); !ok || err != nil {
		t.Fatalf("first publish %v, %v", ok, err)
	}
	query := func(statement string, want any) {
		t.Helper()
		result, err := db.QuerySQL(ctx, Statement{SQL: statement})
		if err != nil || len(result) != 1 || result[0]["v"] != want {
			t.Fatalf("%s yielded %+v, %v; want %v", statement, result, err, want)
		}
	}
	query("SELECT score AS v FROM items", int64(101))
	schema.Tables[0].Direct = true
	install()
	query("SELECT score AS v FROM items", "101")
	schema.Tables[0].Columns = append(schema.Tables[0].Columns, Column{Name: "later", Type: "integer"})
	install()
	query("SELECT later AS v FROM items", nil)
	if ok, err := db.publish(ctx, cp, nil); !ok || err != nil {
		t.Fatalf("schema replay %v, %v", ok, err)
	}
	query("SELECT later AS v FROM items", int64(7))

	db.Close()
	db, err = Open(path, "account")
	if err != nil {
		t.Fatal(err)
	}
	query("SELECT later AS v FROM items", int64(7))
	schema.Tables[0].LocalOnly = true
	install()
	query("SELECT count(*) AS v FROM items", int64(0))
	if _, err := db.WriteSQL(ctx, []Statement{{SQL: "INSERT INTO items VALUES ('local',55,NULL)"}}); err != nil {
		t.Fatal(err)
	}
	schema.Tables[0].Direct = false
	install()
	query("SELECT score AS v FROM items WHERE id='local'", int64(55))
	schema.Tables[0].LocalOnly = false
	install()
	query("SELECT score AS v FROM items WHERE id='i'", int64(101))
	query("SELECT count(*) AS v FROM items WHERE id='local'", int64(0))
	if err := db.ClearCache(ctx); err != nil {
		t.Fatal(err)
	}
	query("SELECT count(*) AS v FROM items", int64(0))
}

func TestManagedSchemaRollsBackOnInvalidReplacement(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "managed.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	schema := Schema{Tables: []Table{{Name: "local", TableOptions: TableOptions{LocalOnly: true}}}}
	if err := db.ReplaceSchema(ctx, schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteSQL(ctx, []Statement{{SQL: "INSERT INTO local VALUES ('keep')"}}); err != nil {
		t.Fatal(err)
	}
	bad := Schema{Tables: []Table{{Name: "occupied", ViewName: "pebble_sync_data"}}}
	if err := db.ReplaceSchema(ctx, bad); err == nil {
		t.Fatal("expected SQLite object name collision")
	}
	rows, err := db.QuerySQL(ctx, Statement{SQL: "SELECT id FROM local"})
	if err != nil || len(rows) != 1 || rows[0]["id"] != "keep" {
		t.Fatalf("previous schema not restored: %+v, %v", rows, err)
	}
}

func TestPartialCheckpointDefersRemovalToFullCheckpoint(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "partial.sqlite")
	db, err := Open(path, "account")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	if err := db.ReplaceSchema(ctx, Schema{Tables: []Table{
		{Name: "items", Columns: []Column{{Name: "value", Type: "text"}}},
	}}); err != nil {
		t.Fatal(err)
	}
	fast := syncproto.Bucket{Name: "fast", Priority: 0}
	slow := syncproto.Bucket{Name: "slow", Priority: 3}
	var fastOffset, slowOffset int64
	data := func(bucket *syncproto.Bucket, offset *int64, id int64, kind, row, payload string) {
		t.Helper()
		operation := syncproto.Operation{ID: id, Kind: kind, RowID: row, Data: payload, Table: "items", Checksum: uint32(id)}
		page := &syncproto.Data{Bucket: bucket.Name, After: *offset, Next: id, Operations: []syncproto.Operation{operation}}
		if err := db.acceptPage(ctx, page); err != nil {
			t.Fatal(err)
		}
		*offset = id
		if kind == "CLEAR" {
			bucket.Checksum = 0
		}
		bucket.Checksum += int32(operation.Checksum)
	}
	checkpoint := func(id int64, priority *int) {
		t.Helper()
		ok, err := db.publish(ctx, syncproto.Checkpoint{
			Target: syncproto.Target{LastOp: id}, Buckets: []syncproto.Bucket{fast, slow},
		}, priority)
		if err != nil || !ok {
			t.Fatalf("publish %d: %v %v", id, ok, err)
		}
		fastOffset = id
		if priority == nil {
			slowOffset = id
		}
	}
	assert := func(want string) {
		t.Helper()
		rows, err := db.QuerySQL(ctx, Statement{SQL: "SELECT group_concat(id || ':' || value, ',' ORDER BY id) AS rows FROM items"})
		if err != nil || len(rows) != 1 || rows[0]["rows"] != want {
			t.Fatalf("rows %+v, %v; want %s", rows, err, want)
		}
	}
	data(&slow, &slowOffset, 1, "PUT", "overlap", `{"value":"slow"}`)
	data(&fast, &fastOffset, 2, "PUT", "overlap", `{"value":"fast"}`)
	data(&fast, &fastOffset, 3, "PUT", "gone", `{"value":"fast"}`)
	checkpoint(3, nil)
	assert("gone:fast,overlap:fast")

	data(&fast, &fastOffset, 4, "REMOVE", "overlap", "")
	data(&fast, &fastOffset, 5, "CLEAR", "", "")
	data(&fast, &fastOffset, 6, "PUT", "new", `{"value":"fast"}`)
	priority := 0
	checkpoint(6, &priority)
	assert("gone:fast,new:fast,overlap:fast")
	db.Close()
	db, err = Open(path, "account")
	if err != nil {
		t.Fatal(err)
	}
	checkpoint(6, nil)
	assert("new:fast,overlap:slow")
}

func TestStructuredWritesUseManagedTableCapture(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "sync.db"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	columns := []Column{{Name: "title", Type: "text"}}
	err = db.ReplaceSchema(ctx, Schema{Tables: []Table{
		{Name: "private", Columns: columns, TableOptions: TableOptions{LocalOnly: true}},
		{Name: "outbox", Columns: columns, TableOptions: TableOptions{InsertOnly: true}},
		{Name: "items", ViewName: "visible_items", Columns: columns, TableOptions: TableOptions{
			IncludeMetadata: true, IncludeOld: json.RawMessage("true"),
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	metadata := "removal"
	_, err = db.Write(ctx, []syncproto.Entry{
		{Op: "PUT", Table: "private", ID: "local", Data: map[string]json.RawMessage{"title": json.RawMessage(`"local"`)}},
		{Op: "PUT", Table: "outbox", ID: "pending"},
		{Op: "PUT", Table: "items", ID: "item", Data: map[string]json.RawMessage{"title": json.RawMessage(`"synced"`)}},
		{Op: "DELETE", Table: "items", ID: "item", Metadata: &metadata},
	})
	if err != nil {
		t.Fatal(err)
	}
	upload, err := db.nextUpload(ctx, "client")
	if err != nil || len(upload.Entries) != 3 {
		t.Fatalf("upload = %+v, %v", upload, err)
	}
	deleted := upload.Entries[2]
	if deleted.Op != "DELETE" || deleted.Metadata == nil || *deleted.Metadata != metadata ||
		string(deleted.Old) != `{"title":"synced"}` {
		t.Fatalf("delete = %+v", deleted)
	}
	rows, err := db.QuerySQL(ctx, Statement{SQL: "SELECT id,title FROM private"})
	if err != nil || len(rows) != 1 || rows[0]["id"] != "local" || rows[0]["title"] != "local" {
		t.Fatalf("local-only table: %+v, %v", rows, err)
	}
	rows, err = db.QuerySQL(ctx, Statement{SQL: "SELECT id FROM outbox"})
	if err != nil || len(rows) != 0 {
		t.Fatalf("insert-only table: %+v, %v", rows, err)
	}
}

func TestEnumColumnsUseArraysInUpload(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "enums.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = db.ReplaceSchema(ctx, Schema{Tables: []Table{{Name: "todos", Columns: []Column{
		{Name: "category", Type: "integer", LogicalType: "enum_int"},
		{Name: "tags", Type: "text", LogicalType: "enum_int_array"},
		{Name: "keywords", Type: "text", LogicalType: "enum_text_array"},
		{Name: "ordinary_text", Type: "text"},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteSQL(ctx, []Statement{
		{SQL: `INSERT INTO todos(id,category,tags,keywords,ordinary_text) VALUES('a',0,'[0,2]','["001"]','[0,2]')`},
		{SQL: `INSERT INTO todos(id,category) VALUES('b',0)`},
	}); err != nil {
		t.Fatal(err)
	}
	upload, err := db.nextUpload(ctx, "client")
	if err != nil || len(upload.Entries) != 2 {
		t.Fatalf("invalid upload %+v, %v", upload, err)
	}
	first := upload.Entries[0].Data
	for column, want := range map[string]string{
		"category": "0", "tags": "[0,2]", "keywords": `["001"]`, "ordinary_text": `"[0,2]"`,
	} {
		if got := string(first[column]); got != want {
			t.Errorf("%s: got %s, want %s", column, got, want)
		}
	}
	if _, exists := upload.Entries[1].Data["tags"]; exists {
		t.Error("omitted multi-select should use the server default")
	}

	err = db.ReplaceSchema(ctx, Schema{Tables: []Table{{Name: "todos", Columns: []Column{
		{Name: "category", Type: "integer", LogicalType: "enum_int"},
		{Name: "tags", Type: "text", LogicalType: "enum_text_array"},
		{Name: "keywords", Type: "text", LogicalType: "enum_text_array"},
		{Name: "ordinary_text", Type: "text"},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	failures, err := db.Failures(ctx)
	if err != nil || len(failures) != 1 || !strings.Contains(string(failures[0]), "ENUM_SCHEMA_CHANGED") {
		t.Fatalf("expected the old transaction in failed writes: %s, %v", failures, err)
	}
	if pending, err := db.nextUpload(ctx, "client"); err != nil || len(pending.Entries) != 0 {
		t.Fatalf("old enum writes can still be uploaded: %+v, %v", pending, err)
	}
}

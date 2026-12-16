package sync

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"pebble/server/sync/protocol"
)

func TestLocalMappingBindsIDSelectedFieldAndRemainingRecord(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "raw.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.WriteSQL(ctx, []Statement{{SQL: "CREATE TABLE raw_items(id TEXT PRIMARY KEY, value INT, rest TEXT, whole TEXT)"}})
	if err != nil {
		t.Fatal(err)
	}
	var table RawTable
	err = json.Unmarshal([]byte(`{
		"name": "items",
		"put": {"sql": "INSERT INTO raw_items VALUES(?,?,?,?)", "bindings": [{"source":"id"},{"source":"field","field":"value"},{"source":"remaining"},{"source":"record"}]},
		"delete": {"sql": "DELETE FROM raw_items WHERE id=?", "bindings":[{"source":"id"}]}
	}`), &table)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceRawTables(ctx, []RawTable{table}); err != nil {
		t.Fatal(err)
	}
	raw := `{"value":9007199254740997,"other":[true]}`
	if _, err := db.Write(ctx, []syncproto.Entry{{Op: "PUT", Table: "items", ID: "1", Data: map[string]json.RawMessage{
		"value": json.RawMessage("9007199254740997"), "other": json.RawMessage("[true]"),
	}}}); err != nil {
		t.Fatal(err)
	}
	result, err := db.QuerySQL(ctx, Statement{SQL: "SELECT value,rest,json_extract(whole,'$.value') AS whole_value,json_valid(?) AS valid FROM raw_items", Args: []any{raw}})
	if err != nil || len(result) != 1 || result[0]["value"] != int64(9007199254740997) ||
		result[0]["rest"] != `{"other":[true]}` || result[0]["whole_value"] != int64(9007199254740997) {
		t.Fatalf("raw statement parameters: %+v %v", result, err)
	}
}

func TestGeneratedRawTableTriggers(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "raw.sqlite"), "account")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.WriteSQL(ctx, []Statement{{SQL: "CREATE TABLE local_docs(id TEXT PRIMARY KEY, body TEXT, local TEXT)"}}); err != nil {
		t.Fatal(err)
	}
	table := RawTable{Name: "docs", TableName: "local_docs", SyncedColumns: []string{"body"}}
	if err := db.ReplaceRawTables(ctx, []RawTable{table}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateRawTableCRUDTriggers(ctx, "docs"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.WriteSQL(ctx, []Statement{
		{SQL: "INSERT INTO local_docs VALUES ('doc','local content','private')"},
		{SQL: "UPDATE local_docs SET local='still private' WHERE id='doc'"},
		{SQL: "UPDATE local_docs SET body=NULL WHERE id='doc'"},
	})
	if err != nil {
		t.Fatal(err)
	}
	upload, err := db.nextUpload(ctx, "client")
	if err != nil || upload.TxID != tx || len(upload.Entries) != 2 {
		t.Fatalf("generated triggers: %+v %v", upload, err)
	}
	if put, patch := upload.Entries[0], upload.Entries[1]; put.Op != "PUT" || string(put.Data["body"]) != `"local content"` ||
		len(put.Data) != 1 || patch.Op != "PATCH" || string(patch.Data["body"]) != "null" {
		t.Fatalf("generated CRUD entries: %+v %+v", put, patch)
	}
	if _, err := db.WriteSQL(ctx, []Statement{{SQL: "UPDATE local_docs SET id='other' WHERE id='doc'"}}); err == nil {
		t.Fatal("raw SQL update changed the row id")
	}
}

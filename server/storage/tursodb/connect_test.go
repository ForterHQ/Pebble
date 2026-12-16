package tursodb

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	turso "turso.tech/database/tursogo"
)

func TestCDCEnabledOnEveryPhysicalConnection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cdc.db")
	inner, err := turso.NewConnector(path + "?_busy_timeout=10000")
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(cdcConnector{inner: inner})
	db.SetMaxOpenConns(2)
	defer db.Close()

	ctx := context.Background()
	first, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	if _, err := first.ExecContext(ctx, "CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ExecContext(ctx, "INSERT INTO notes (id, title) VALUES ('n1', 'first')"); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ExecContext(ctx, "UPDATE notes SET title='second' WHERE id='n1'"); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ExecContext(ctx, "DELETE FROM notes WHERE id='n1'"); err != nil {
		t.Fatal(err)
	}
	var changes []struct {
		Table  string `db:"table_name"`
		Kind   int    `db:"change_type"`
		ID     string `db:"id"`
		Txn    int64  `db:"change_txn_id"`
		Before string `db:"before_state"`
		After  string `db:"after_state"`
	}
	rows, err := first.QueryContext(ctx, "SELECT table_name, change_type, CAST(id AS TEXT) AS id, change_txn_id, COALESCE(bin_record_json_object(table_columns_json_array('notes'), before), '') AS before_state, COALESCE(bin_record_json_object(table_columns_json_array('notes'), after), '') AS after_state FROM turso_cdc WHERE table_name = 'notes' ORDER BY change_id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var change struct {
			Table  string `db:"table_name"`
			Kind   int    `db:"change_type"`
			ID     string `db:"id"`
			Txn    int64  `db:"change_txn_id"`
			Before string `db:"before_state"`
			After  string `db:"after_state"`
		}
		if err := rows.Scan(&change.Table, &change.Kind, &change.ID, &change.Txn, &change.Before, &change.After); err != nil {
			t.Fatal(err)
		}
		changes = append(changes, change)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if len(changes) != 3 || changes[0].Table != "notes" || changes[0].ID != "1" || changes[0].Txn == 0 || changes[0].After == "" || changes[0].Kind != 1 {
		t.Fatalf("expected the second physical connection's insert in CDC, got %#v", changes)
	}
	if changes[1].Kind != 0 || changes[1].Before == "" || changes[1].After == "" || changes[2].Kind != -1 || changes[2].Before == "" {
		t.Fatalf("CDC update/delete row images were incomplete: %#v", changes)
	}
}

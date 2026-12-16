package syncserver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Turso enables CDC per connection. Persistent triggers also mark writes from
// connections that didn't enable CDC.
const sourceSchemaVersionSQL = "PRAGMA schema_version"

const sourceGuardHeadSQL = "SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name='_pebble_sync_capture_guard'),0)"

type catalogTableState struct {
	Root int64
	SQL  string
}

func installSourceGuards(ctx context.Context, tx *sql.Tx, relations map[string]*sourceRelation) (bool, string, error) {
	catalog := make(map[string]catalogTableState, len(relations))
	installed := false
	triggers := make(map[string]string)
	rows, err := tx.QueryContext(ctx, "SELECT name, tbl_name FROM sqlite_schema WHERE type='trigger' AND name GLOB '_pebble_sync_capture_*'")
	if err != nil {
		return false, "", err
	}
	for rows.Next() {
		var name, table string
		if err := rows.Scan(&name, &table); err != nil {
			rows.Close()
			return false, "", err
		}
		triggers[name] = table
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, "", err
	}
	for name, relation := range relations {
		var state catalogTableState
		if err := tx.QueryRowContext(ctx, "SELECT rootpage,sql FROM sqlite_schema WHERE type='table' AND name=? COLLATE NOCASE",
			relation.table).Scan(&state.Root, &state.SQL); err != nil {
			return false, "", err
		}
		catalog[name] = state
		for _, operation := range []string{"INSERT", "UPDATE", "DELETE"} {
			trigger := fmt.Sprintf("_pebble_sync_capture_%x_%s", sha256.Sum256([]byte(name)), strings.ToLower(operation))
			existing, exists := triggers[trigger]
			if exists && strings.EqualFold(existing, relation.table) {
				continue
			}
			table := "\"" + strings.ReplaceAll(relation.table, "\"", "\"\"") + "\""
			if exists {
				if _, err := tx.ExecContext(ctx, "DROP TRIGGER "+trigger); err != nil {
					return false, "", err
				}
			}
			if _, err := tx.ExecContext(ctx, "CREATE TRIGGER "+trigger+" AFTER "+operation+" ON "+table+
				" BEGIN INSERT INTO _pebble_sync_capture_guard(source) VALUES ('"+strings.ReplaceAll(name, "'", "''")+"'); END"); err != nil {
				return false, "", err
			}
			installed = true
		}
	}
	data, err := json.Marshal(catalog)
	return installed, string(data), err
}

func uncoveredSourceSchema(previous, current string, history map[string][]sourceSchema) (bool, error) {
	var before, after map[string]catalogTableState
	if err := json.Unmarshal([]byte(previous), &before); err != nil {
		return false, err
	}
	if err := json.Unmarshal([]byte(current), &after); err != nil {
		return false, err
	}
	for name, old := range before {
		if next, ok := after[name]; !ok || (old != next && len(history[name]) == 0) {
			return true, nil
		}
	}
	return len(before) != len(after), nil
}

func guardUncaptured(ctx context.Context, tx *sql.Tx, previous replicaState, catalog string) (bool, error) {
	var missing int64
	err := tx.QueryRowContext(ctx, `SELECT marker.id FROM _pebble_sync_capture_guard AS marker
		WHERE marker.id>? AND marker.source IN (SELECT key FROM json_each(?))
		EXCEPT SELECT id FROM turso_cdc WHERE change_id>? AND table_name='_pebble_sync_capture_guard' AND change_type=1 AND id>?
		LIMIT 1`, previous.guard, catalog, previous.head, previous.guard).Scan(&missing)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

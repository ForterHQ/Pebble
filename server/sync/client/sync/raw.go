package sync

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// RawTable maps a synced object type to an application-managed SQLite table.
type RawTable struct {
	Name          string            `json:"name"`
	TableName     string            `json:"table_name,omitempty"`
	SyncedColumns []string          `json:"synced_columns"`
	Put           *PendingStatement `json:"put,omitempty"`
	Delete        *PendingStatement `json:"delete,omitempty"`
	Clear         string            `json:"clear,omitempty"`
	TableOptions
}

type PendingStatement struct {
	SQL      string       `json:"sql"`
	Bindings []RowBinding `json:"bindings"`
}

func (p *PendingStatement) UnmarshalJSON(raw []byte) error {
	type statement PendingStatement
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*statement)(p))
}

type RowBinding struct {
	Source string `json:"source"`
	Field  string `json:"field,omitempty"`
}

// ReplaceRawTables installs the application's raw table mappings. The caller
// owns physical table creation and migration, including any capture triggers.
func (d *DB) ReplaceRawTables(ctx context.Context, tables []RawTable) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceRawTables(ctx, tx, tables); err != nil {
		return err
	}
	return tx.Commit()
}

func replaceRawTables(ctx context.Context, tx *sql.Tx, tables []RawTable) error {
	previous, err := rawTables(ctx, tx)
	if err != nil {
		return err
	}
	next := make(map[string]RawTable, len(tables))
	for _, table := range tables {
		if _, exists := next[table.Name]; exists {
			return fmt.Errorf("duplicate raw table %q", table.Name)
		}
		next[table.Name] = table
	}
	capture := make(map[string]bool, len(previous))
	for _, table := range previous {
		if replacement, ok := next[table.Name]; ok && reflect.DeepEqual(table, replacement) {
			continue
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_raw_projection WHERE object_type=?", table.Name); err != nil {
			return err
		}
		var installed bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='trigger' AND name IN (?,?))",
			rawTriggerPrefix(table.Name)+"_insert", rawTriggerPrefix(table.Name)+"_update").Scan(&installed); err != nil {
			return err
		}
		if installed {
			capture[table.Name] = true
			if err := dropRawTriggers(ctx, tx, table.Name); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_raw_schema"); err != nil {
		return err
	}
	for _, table := range tables {
		if table.Name == "" {
			return errors.New("raw table requires a synced object type")
		}
		var managed bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pebble_sync_managed_schema WHERE name=?)", table.Name).Scan(&managed); err != nil {
			return err
		}
		if managed {
			return fmt.Errorf("raw table %q conflicts with a managed table", table.Name)
		}
		if _, err := table.oldColumnNames(nil); err != nil {
			return err
		}
		resolved, err := resolveRawTable(ctx, tx, table)
		if err != nil {
			return err
		}
		if err := resolved.Put.validate(false); err != nil {
			return fmt.Errorf("%s: %w", table.Name, err)
		}
		if err := resolved.Delete.validate(true); err != nil {
			return fmt.Errorf("%s: %w", table.Name, err)
		}
		raw, err := json.Marshal(table)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO pebble_sync_raw_schema VALUES (?,?)", table.Name, string(raw)); err != nil {
			return err
		}
		if capture[table.Name] {
			if err := createRawTriggers(ctx, tx, table); err != nil {
				return err
			}
		}
	}
	return projectTables(ctx, tx)
}

func sqlIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

var rawID = RowBinding{Source: "id"}

func resolveRawTable(ctx context.Context, tx *sql.Tx, table RawTable) (RawTable, error) {
	if table.Put != nil && table.Delete != nil {
		return table, nil
	}
	if table.TableName == "" {
		return table, fmt.Errorf("raw table %s requires a local name to infer its statements", table.Name)
	}
	rows, err := tx.QueryContext(ctx, "SELECT name FROM pragma_table_info(?) ORDER BY cid", table.TableName)
	if err != nil {
		return table, err
	}
	defer rows.Close()
	hasID := false
	columns := []string{"id"}
	values := []string{"?"}
	var updates []string
	source := []RowBinding{rawID}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return table, err
		}
		if name == "id" {
			hasID = true
			continue
		}
		if table.SyncedColumns != nil && !slices.Contains(table.SyncedColumns, name) {
			continue
		}
		field := sqlIdentifier(name)
		columns = append(columns, field)
		values = append(values, "?")
		updates = append(updates, field+"=excluded."+field)
		source = append(source, RowBinding{Source: "field", Field: name})
	}
	if err := rows.Err(); err != nil {
		return table, err
	}
	if !hasID {
		return table, fmt.Errorf("raw table %s has no id column", table.TableName)
	}
	physical := sqlIdentifier(table.TableName)
	if table.Put == nil {
		conflict := "NOTHING"
		if len(updates) != 0 {
			conflict = "UPDATE SET " + strings.Join(updates, ",")
		}
		table.Put = &PendingStatement{
			SQL: "INSERT INTO " + physical + " (" + strings.Join(columns, ",") + ") VALUES (" +
				strings.Join(values, ",") + ") ON CONFLICT(id) DO " + conflict,
			Bindings: source,
		}
	}
	if table.Delete == nil {
		table.Delete = &PendingStatement{SQL: "DELETE FROM " + physical + " WHERE id=?", Bindings: []RowBinding{rawID}}
	}
	return table, nil
}

func rawTables(ctx context.Context, tx *sql.Tx) ([]RawTable, error) {
	rows, err := tx.QueryContext(ctx, "SELECT definition FROM pebble_sync_raw_schema ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tables []RawTable
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var table RawTable
		if err := json.Unmarshal([]byte(raw), &table); err != nil {
			return nil, err
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}

func projectionTables(ctx context.Context, tx *sql.Tx) ([]RawTable, error) {
	tables, err := rawTables(ctx, tx)
	if err != nil {
		return nil, err
	}
	managed, err := managedTables(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, table := range managed {
		if !table.LocalOnly {
			tables = append(tables, table.mapping())
		}
	}
	return tables, nil
}

func projectTables(ctx context.Context, tx *sql.Tx) error {
	tables, err := projectionTables(ctx, tx)
	if err != nil {
		return err
	}
	for _, table := range tables {
		table, err = resolveRawTable(ctx, tx, table)
		if err != nil {
			return err
		}
		if err := projectRawTable(ctx, tx, table); err != nil {
			return fmt.Errorf("apply raw table %s: %w", table.Name, err)
		}
	}
	return nil
}

// The raw statements run in the checkpoint transaction. Replayed PUTs also
// run when the data is identical, for example after adding direct columns.
func projectRawTable(ctx context.Context, tx *sql.Tx, table RawTable) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.data FROM pebble_sync_rows r LEFT JOIN pebble_sync_raw_projection p
		ON p.object_type=r.object_type AND p.id=r.id WHERE r.object_type=?1 AND (r.data IS NOT p.data OR EXISTS(
			SELECT 1 FROM pebble_sync_publish_rows replay WHERE replay.object_type=r.object_type AND replay.id=r.id))
		UNION ALL SELECT p.id,NULL FROM pebble_sync_raw_projection p WHERE p.object_type=?1 AND NOT EXISTS(
			SELECT 1 FROM pebble_sync_rows r WHERE r.object_type=p.object_type AND r.id=p.id)
		ORDER BY 1`, table.Name)
	if err != nil {
		return err
	}
	defer rows.Close()
	type change struct {
		id   string
		data sql.NullString
	}
	var changes []change
	for rows.Next() {
		var item change
		if err := rows.Scan(&item.id, &item.data); err != nil {
			return err
		}
		changes = append(changes, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range changes {
		if item.data.Valid {
			if err := table.Put.execute(ctx, tx, item.id, item.data); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO pebble_sync_raw_projection VALUES (?,?,?)
				ON CONFLICT(object_type,id) DO UPDATE SET data=excluded.data`, table.Name, item.id, item.data.String)
		} else {
			if err := table.Delete.execute(ctx, tx, item.id, item.data); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, "DELETE FROM pebble_sync_raw_projection WHERE object_type=? AND id=?", table.Name, item.id)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (p PendingStatement) validate(delete bool) error {
	if strings.TrimSpace(p.SQL) == "" {
		return errors.New("raw statement requires SQL")
	}
	for _, binding := range p.Bindings {
		if delete && binding.Source != "id" {
			return errors.New("raw delete can only bind the row ID")
		}
		switch binding.Source {
		case "id", "record", "remaining":
			if binding.Field == "" {
				continue
			}
		case "field":
			if binding.Field != "" {
				continue
			}
		}
		return fmt.Errorf("invalid raw statement binding: %s %q", binding.Source, binding.Field)
	}
	return nil
}

func (p PendingStatement) execute(ctx context.Context, tx *sql.Tx, id string, data sql.NullString) error {
	var fields map[string]json.RawMessage
	var extras sql.NullString
	for _, binding := range p.Bindings {
		switch binding.Source {
		case "field", "remaining":
			if fields == nil {
				if err := json.Unmarshal([]byte(data.String), &fields); err != nil {
					return err
				}
				if fields == nil {
					return errors.New("expected a synchronized row object")
				}
			}
		}
	}
	for _, binding := range p.Bindings {
		if binding.Source != "remaining" {
			continue
		}
		remaining := make(map[string]json.RawMessage, len(fields))
		for k, v := range fields {
			remaining[k] = v
		}
		for _, used := range p.Bindings {
			if used.Source == "field" {
				delete(remaining, used.Field)
			}
		}
		if len(remaining) != 0 {
			value, err := json.Marshal(remaining)
			if err != nil {
				return err
			}
			extras = sql.NullString{String: string(value), Valid: true}
		}
		break
	}
	args := make([]any, len(p.Bindings))
	for i, binding := range p.Bindings {
		switch binding.Source {
		case "id":
			args[i] = id
		case "record":
			args[i] = data
		case "field":
			args[i] = rawColumnValue(fields[binding.Field])
		case "remaining":
			args[i] = extras
		}
	}
	_, err := tx.ExecContext(ctx, p.SQL, args...)
	return err
}

func rawColumnValue(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil
	}
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if v {
			return int64(1)
		}
		return int64(0)
	case json.Number:
		if integer, err := v.Int64(); err == nil {
			return integer
		}
		if real, err := v.Float64(); err == nil {
			return real
		}
	}
	return nil
}

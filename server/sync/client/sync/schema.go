package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Schema defines managed projections and mappings for application-owned tables.
type Schema struct {
	Tables    []Table    `json:"tables"`
	RawTables []RawTable `json:"local_mappings"`
}

type Table struct {
	Name     string   `json:"name"`
	ViewName string   `json:"view_name,omitempty"`
	Columns  []Column `json:"columns"`
	Indexes  []Index  `json:"indexes,omitempty"`
	Direct   bool     `json:"direct,omitempty"`
	TableOptions
}

type Column struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	LogicalType string `json:"logical_type,omitempty"`
}

type Index struct {
	Name    string          `json:"name"`
	Columns []IndexedColumn `json:"columns"`
}

type IndexedColumn struct {
	Column
	Ascending bool `json:"ascending"`
}

// TableOptions are shared by managed and raw tables.
type TableOptions struct {
	LocalOnly                 bool            `json:"local_only,omitempty"`
	InsertOnly                bool            `json:"insert_only,omitempty"`
	IncludeMetadata           bool            `json:"include_metadata,omitempty"`
	IncludeOld                json.RawMessage `json:"include_old,omitempty"`
	IncludeOldOnlyWhenChanged bool            `json:"include_old_only_when_changed,omitempty"`
	IgnoreEmptyUpdate         bool            `json:"ignore_empty_update,omitempty"`
}

func (t Table) view() string {
	if t.ViewName != "" {
		return t.ViewName
	}
	return t.Name
}

func (t Table) storage() string {
	switch {
	case t.Direct:
		return t.Name
	case t.LocalOnly:
		return "pebble_sync_data_local__" + t.Name
	default:
		return "pebble_sync_data__" + t.Name
	}
}

func (t Table) indexName(index Index) string {
	return t.storage() + "__" + index.Name
}

// ReplaceSchema applies one schema change in the same SQLite transaction as
// the data migration and raw table mapping changes.
func (d *DB) ReplaceSchema(ctx context.Context, schema Schema) error {
	d.upload.Lock()
	defer d.upload.Unlock()

	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceManagedTables(ctx, tx, schema.Tables); err != nil {
		return err
	}
	if err := replaceRawTables(ctx, tx, schema.RawTables); err != nil {
		return err
	}
	return tx.Commit()
}

func managedTables(ctx context.Context, tx *sql.Tx) ([]Table, error) {
	rows, err := tx.QueryContext(ctx, "SELECT definition FROM pebble_sync_managed_schema ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tables []Table
	for rows.Next() {
		var definition []byte
		var table Table
		if err := rows.Scan(&definition); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(definition, &table); err != nil {
			return nil, err
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}

func replaceManagedTables(ctx context.Context, tx *sql.Tx, tables []Table) error {
	previous, err := managedTables(ctx, tx)
	if err != nil {
		return err
	}
	next := make(map[string]Table, len(tables))
	for _, table := range tables {
		if _, exists := next[table.Name]; exists {
			return fmt.Errorf("duplicate sync table %q", table.Name)
		}
		if err := table.validate(); err != nil {
			return err
		}
		next[table.Name] = table
	}

	old := make(map[string]Table, len(previous))
	localMoves := make(map[string][]tableRow)
	for _, before := range previous {
		old[before.Name] = before
		after, exists := next[before.Name]
		if exists && reflect.DeepEqual(before, after) {
			continue
		}
		if exists {
			if err := rejectChangedEnumWrites(ctx, tx, before, after); err != nil {
				return err
			}
		}
		if err := before.dropPresentation(ctx, tx); err != nil {
			return err
		}
		if exists && before.LocalOnly == after.LocalOnly && before.Direct == after.Direct {
			continue
		}
		if exists && before.LocalOnly && after.LocalOnly {
			rows, err := before.localRows(ctx, tx)
			if err != nil {
				return err
			}
			localMoves[before.Name] = rows
		}
		// Retain live rows when a managed projection is removed or replaced.
		if !before.LocalOnly {
			if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_rows WHERE object_type=?", before.Name); err != nil {
				return err
			}
			data := "data"
			if before.Direct {
				data = rowJSON("r", columnNames(before.Columns))
			}
			statement := "INSERT INTO pebble_sync_rows SELECT ?,id," + data + " FROM " + sqlIdentifier(before.storage()) + " AS r"
			if _, err := tx.ExecContext(ctx, statement, before.Name); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "DROP TABLE "+sqlIdentifier(before.storage())); err != nil {
			return err
		}
		if !before.LocalOnly {
			if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_raw_projection WHERE object_type=?", before.Name); err != nil {
				return err
			}
		}
		if !exists {
			if _, err := tx.ExecContext(ctx, bumpManagedVersion(before.Name)); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_managed_schema"); err != nil {
		return err
	}
	for _, table := range tables {
		before, exists := old[table.Name]
		if !exists || !reflect.DeepEqual(before, table) {
			if exists && before.LocalOnly == table.LocalOnly && before.Direct == table.Direct {
				if table.Direct {
					if err := table.migrateDirectColumns(ctx, tx, before); err != nil {
						return err
					}
				}
			} else {
				if err := table.createStorage(ctx, tx); err != nil {
					return err
				}
				if err := table.restoreLocalRows(ctx, tx, localMoves[table.Name]); err != nil {
					return err
				}
			}
			if err := table.createPresentation(ctx, tx); err != nil {
				return err
			}
			if err := table.installVersionTriggers(ctx, tx); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, bumpManagedVersion(table.Name)); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(table)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO pebble_sync_managed_schema VALUES (?,?)", table.Name, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

// Reusing an old queued value against a new enum could change its meaning.
func rejectChangedEnumWrites(ctx context.Context, tx *sql.Tx, before, after Table) error {
	previous := make(map[string]string, len(before.Columns))
	for _, column := range before.Columns {
		previous[column.Name] = column.LogicalType
	}
	var changed []string
	for _, column := range after.Columns {
		old, exists := previous[column.Name]
		if exists && old != column.LogicalType &&
			(strings.HasPrefix(old, "enum_") || strings.HasPrefix(column.LogicalType, "enum_")) {
			changed = append(changed, column.Name)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	keys, err := json.Marshal(changed)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT c.tx_id FROM pebble_sync_crud c
		JOIN json_each(c.data) item WHERE c.object_type=? AND item.key IN (SELECT value FROM json_each(?))`, before.Name, string(keys))
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		request, err := loadUpload(ctx, tx, "", id)
		if err != nil {
			return err
		}
		if err := finishUpload(ctx, tx, request, `{"code":"ENUM_SCHEMA_CHANGED","message":"枚举字段类型已变更，请重新提交这笔离线写入"}`); err != nil {
			return err
		}
	}
	return nil
}

func (t Table) validate() error {
	if t.Name == "" || strings.ContainsRune(t.Name+t.ViewName, 0) {
		return fmt.Errorf("invalid sync table name %q", t.Name)
	}
	if t.Direct && t.ViewName != "" {
		return fmt.Errorf("direct table %s cannot override its view name", t.Name)
	}
	if len(t.Columns) > 1999 {
		return fmt.Errorf("too many columns in sync table %s", t.Name)
	}
	columns := map[string]bool{"id": true}
	if t.IncludeMetadata && !t.Direct {
		columns["_metadata"], columns["_deleted"] = true, true
	}
	for _, col := range t.Columns {
		name := strings.ToLower(col.Name)
		if name == "" || strings.ContainsRune(name, 0) || columns[name] || (!t.Direct && !validColumnType(col.Type)) {
			return fmt.Errorf("invalid sync column %q of type %q in %s", col.Name, col.Type, t.Name)
		}
		columns[name] = true
	}
	for _, index := range t.Indexes {
		if index.Name == "" || strings.ContainsRune(index.Name, 0) || len(index.Columns) == 0 {
			return fmt.Errorf("invalid sync index %q in %s", index.Name, t.Name)
		}
		for _, col := range index.Columns {
			if col.Name == "" || strings.ContainsRune(col.Name, 0) || (!t.Direct && !validColumnType(col.Type)) {
				return fmt.Errorf("invalid indexed column %q in %s", col.Name, t.Name)
			}
		}
	}
	_, err := t.oldColumnNames(columnNames(t.Columns))
	return err
}

func validColumnType(kind string) bool {
	switch strings.ToUpper(kind) {
	case "TEXT", "INTEGER", "INT", "REAL", "FLOAT", "DOUBLE", "DOUBLE PRECISION", "NUMERIC", "BLOB", "ANY":
		return true
	}
	return false
}

func (t Table) createStorage(ctx context.Context, tx *sql.Tx) error {
	query := "CREATE TABLE " + sqlIdentifier(t.storage()) + "(id TEXT PRIMARY KEY NOT NULL"
	if t.Direct {
		for _, col := range t.Columns {
			query += "," + sqlIdentifier(col.Name) + " ANY"
		}
		query += ") STRICT"
	} else {
		query += ",data TEXT)"
	}
	_, err := tx.ExecContext(ctx, query)
	return err
}

func (t Table) migrateDirectColumns(ctx context.Context, tx *sql.Tx, before Table) error {
	old, next := columnNames(before.Columns), columnNames(t.Columns)
	prefix := "ALTER TABLE " + sqlIdentifier(t.Name)
	slices.Sort(next)
	added := false
	for _, col := range next {
		if slices.Contains(old, col) {
			continue
		}
		if _, err := tx.ExecContext(ctx, prefix+" ADD COLUMN "+sqlIdentifier(col)+" ANY"); err != nil {
			return err
		}
		added = true
	}
	for _, col := range old {
		if !slices.Contains(next, col) {
			if _, err := tx.ExecContext(ctx, prefix+" DROP COLUMN "+sqlIdentifier(col)); err != nil {
				return err
			}
		}
	}
	if added {
		// Replay the downloaded operations at the next checkpoint so the
		// new columns are populated subject to the usual publication gates.
		return refreshPublishedRows(ctx, tx)
	}
	return nil
}

type tableRow struct{ id, data string }

func (t Table) localRows(ctx context.Context, tx *sql.Tx) ([]tableRow, error) {
	fields := "data"
	if t.Direct {
		fields = rowJSON("r", columnNames(t.Columns))
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,"+fields+" FROM "+sqlIdentifier(t.storage())+" r")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tableRow
	for rows.Next() {
		var row tableRow
		if err := rows.Scan(&row.id, &row.data); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (t Table) restoreLocalRows(ctx context.Context, tx *sql.Tx, rows []tableRow) error {
	if len(rows) == 0 {
		return nil
	}
	mapping, err := resolveRawTable(ctx, tx, t.mapping())
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := mapping.Put.execute(ctx, tx, row.id, sql.NullString{String: row.data, Valid: true}); err != nil {
			return err
		}
	}
	return nil
}

func (t Table) mapping() RawTable {
	physical := sqlIdentifier(t.storage())
	table := RawTable{Name: t.Name, TableName: t.storage(), Clear: "DELETE FROM " + physical}
	if !t.Direct {
		table.Put = &PendingStatement{SQL: "INSERT INTO " + physical + " AS current(id,data) VALUES (?,?)" +
			" ON CONFLICT(id) DO UPDATE SET data=excluded.data WHERE current.data IS NOT excluded.data",
			Bindings: []RowBinding{rawID, {Source: "record"}}}
		table.Delete = &PendingStatement{SQL: "DELETE FROM " + physical + " WHERE id=?", Bindings: []RowBinding{rawID}}
	}
	return table
}

func columnNames(columns []Column) []string {
	names := make([]string, len(columns))
	for i, col := range columns {
		names[i] = col.Name
	}
	return names
}

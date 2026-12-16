package sync

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mattn/go-sqlite3"
	syncproto "pebble/server/sync/protocol"
)

type ObservationVersion struct {
	Schema int64            `json:"schema"`
	Tables map[string]int64 `json:"tables"`
}

type Snapshot struct {
	Rows         [][]map[string]any  `json:"rows"`
	Dependencies []string            `json:"dependencies"`
	Version      *ObservationVersion `json:"version,omitempty"`
}

// ReadSnapshot evaluates all queries against the same committed SQLite state.
// The authorizer tracks the physical tables accessed through views and joins.
func (d *DB) ReadSnapshot(ctx context.Context, statements []Statement, observe bool) (Snapshot, error) {
	result := Snapshot{Rows: make([][]map[string]any, 0, len(statements)), Dependencies: []string{}}
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	tables := map[string]struct{}{}
	setDependencies := func(value map[string]struct{}) error {
		return conn.Raw(func(raw any) error {
			raw.(*sqliteConnection).readTables = value
			return nil
		})
	}
	if err := setDependencies(tables); err != nil {
		return result, err
	}
	defer setDependencies(nil)
	for _, input := range statements {
		statement, err := tx.PrepareContext(ctx, input.SQL)
		if err != nil {
			return result, err
		}
		rows, err := selectRows(func() (*sql.Rows, error) { return statement.QueryContext(ctx, input.Args...) })
		statement.Close()
		if err != nil {
			return result, err
		}
		result.Rows = append(result.Rows, rows)
	}
	if err := setDependencies(nil); err != nil {
		return result, err
	}
	if !observe {
		return result, tx.Commit()
	}

	version, err := observationVersion(ctx, tx)
	if err != nil {
		return result, err
	}
	result.Version = &version
	for table := range tables {
		if strings.HasPrefix(table, "pebble_sync_") || strings.HasPrefix(table, "sqlite_") {
			if _, ok := version.Tables[table]; !ok {
				return result, fmt.Errorf("watch 无法监听 SQLite 表 %s", table)
			}
		}
		result.Dependencies = append(result.Dependencies, table)
	}
	slices.Sort(result.Dependencies)
	return result, tx.Commit()
}

func (d *DB) ObservationVersion(ctx context.Context) (ObservationVersion, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return ObservationVersion{}, err
	}
	defer tx.Rollback()
	return observationVersion(ctx, tx)
}

func observationVersion(ctx context.Context, tx *sql.Tx) (ObservationVersion, error) {
	result := ObservationVersion{Tables: map[string]int64{}}
	if err := tx.QueryRowContext(ctx, "PRAGMA main.schema_version").Scan(&result.Schema); err != nil {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT CASE WHEN json_extract(definition,'$.direct') THEN name
		            WHEN json_extract(definition,'$.local_only') THEN 'pebble_sync_data_local__' || name
		            ELSE 'pebble_sync_data__' || name END, COALESCE(version,0)
		FROM pebble_sync_managed_schema LEFT JOIN pebble_sync_managed_versions USING(name)
		UNION ALL SELECT name,version FROM pebble_sync_query_versions
	`)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var version int64
		if err := rows.Scan(&name, &version); err != nil {
			return result, err
		}
		result.Tables[name] += version
	}
	return result, rows.Err()
}

func (d *DB) TrackApplicationTables(ctx context.Context) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
		SELECT name FROM pragma_table_list
		WHERE schema='main' AND type='table' AND name NOT GLOB 'pebble_sync_*' AND name NOT GLOB 'sqlite_*'
		AND name NOT IN (SELECT name FROM pebble_sync_managed_schema WHERE json_extract(definition,'$.direct'))
		AND NOT EXISTS (SELECT 1 FROM sqlite_schema
		                WHERE name='pebble_sync_watch_' || pragma_table_list.name || '_update' AND type='trigger')
	`)
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, name := range names {
		for _, op := range []string{"insert", "update", "delete"} {
			query := "CREATE TRIGGER IF NOT EXISTS " + sqlIdentifier("pebble_sync_watch_"+name+"_"+op) +
				" AFTER " + op + " ON " + sqlIdentifier(name) + " BEGIN INSERT INTO pebble_sync_query_versions VALUES (" +
				sqlString(name) + ",1) ON CONFLICT(name) DO UPDATE SET version=version+1; END"
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (d *DB) IsReadOnly(ctx context.Context, query string) (bool, error) {
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	var readOnly bool
	err = conn.Raw(func(raw any) error {
		statement, err := raw.(*sqliteConnection).Prepare(query)
		if err != nil {
			return err
		}
		defer statement.Close()
		readOnly = statement.(*sqlite3.SQLiteStmt).Readonly()
		return nil
	})
	return readOnly, err
}

func selectRows(query func() (*sql.Rows, error)) ([]map[string]any, error) {
	result := []map[string]any{}
	rows, err := query()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	values := make([]any, len(columns))
	destinations := make([]any, len(columns))
	for i := range values {
		destinations[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(destinations...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(columns))
		for i, name := range columns {
			row[name] = values[i]
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

// Mutate implements the SDK's high-level CRUD, including JSON documents
// stored as TEXT and the requirement to write raw tables with SQL.
func (d *DB) Mutate(ctx context.Context, entry syncproto.Entry) (int64, error) {
	if !tablePattern.MatchString(entry.Table) || entry.ID == "" || len(entry.ID) > 255 {
		return 0, errors.New("无效的集合、字段或记录 ID")
	}
	if entry.Op == "DELETE" && len(entry.Data) != 0 {
		return 0, errors.New("删除操作不能附带字段")
	}
	scalar := make(map[string]json.RawMessage, len(entry.Data))
	for name, value := range entry.Data {
		if strings.EqualFold(name, "id") {
			return 0, errors.New("id cannot be patched")
		}
		value = bytes.TrimSpace(value)
		switch {
		case len(value) != 0 && (value[0] == '[' || value[0] == '{'):
			value, _ = json.Marshal(string(value))
		case bytes.Equal(value, []byte("true")):
			value = []byte("1")
		case bytes.Equal(value, []byte("false")):
			value = []byte("0")
		}
		scalar[name] = value
	}
	entry.Data = scalar
	return d.writeTransaction(ctx, func(tx *sql.Tx) error {
		tables, err := managedTables(ctx, tx)
		if err != nil {
			return err
		}
		for _, table := range tables {
			if table.Name == entry.Table {
				return writeManagedEntry(ctx, tx, entry, table)
			}
		}
		var raw bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pebble_sync_raw_schema WHERE name=?)", entry.Table).Scan(&raw); err != nil {
			return err
		}
		if raw {
			return errors.New("请使用 writeTransaction 写入 raw table")
		}
		return writeEntry(ctx, tx, entry)
	})
}

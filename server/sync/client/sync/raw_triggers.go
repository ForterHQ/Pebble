package sync

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
)

// CreateRawTableCRUDTriggers installs local write-capture triggers for a raw
// table using its configured SQLite name and synced columns.
func (d *DB) CreateRawTableCRUDTriggers(ctx context.Context, name string) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	tables, err := rawTables(ctx, tx)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if table.Name != name {
			continue
		}
		if err := createRawTriggers(ctx, tx, table); err != nil {
			return err
		}
		return tx.Commit()
	}
	return fmt.Errorf("unknown raw table %s", name)
}

func rawTriggerPrefix(name string) string {
	key := sha256.Sum256([]byte(name))
	return "pebble_sync_raw_crud_" + hex.EncodeToString(key[:8])
}

func sqlString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func createRawTriggers(ctx context.Context, tx *sql.Tx, table RawTable) error {
	if table.TableName == "" {
		return fmt.Errorf("raw table %s has no SQLite table name", table.Name)
	}
	// Infer the same ordered column set used by downloads.
	inferred, err := resolveRawTable(ctx, tx, RawTable{Name: table.Name, TableName: table.TableName, SyncedColumns: table.SyncedColumns})
	if err != nil {
		return err
	}
	bindings := inferred.Put.Bindings[1:]
	columns := make([]string, len(bindings))
	for i, binding := range bindings {
		columns[i] = binding.Field
	}
	prefix := rawTriggerPrefix(table.Name)
	if err := dropCaptureTriggers(ctx, tx, prefix); err != nil {
		return err
	}
	return installPhysicalTriggers(ctx, tx, table.TableName, table.Name, prefix, columns, table.SyncedColumns, table.TableOptions)
}

func dropRawTriggers(ctx context.Context, tx *sql.Tx, name string) error {
	return dropCaptureTriggers(ctx, tx, rawTriggerPrefix(name))
}

package sync

import (
	"context"
	"database/sql"
	"strings"
)

func bumpManagedVersion(name string) string {
	return "INSERT INTO pebble_sync_managed_versions VALUES (" + sqlString(name) +
		",1) ON CONFLICT(name) DO UPDATE SET version=version+1;"
}

// Both the Go engine and the SDK connection write to the physical table.
// Updating the version in the same transaction makes rollbacks invisible.
func (t Table) installVersionTriggers(ctx context.Context, tx *sql.Tx) error {
	physical := sqlIdentifier(t.storage())
	for _, operation := range []string{"INSERT", "UPDATE", "DELETE"} {
		name := sqlIdentifier("pebble_sync_managed_version_" + strings.ToLower(operation) + "_" + t.storage())
		when := ""
		if operation == "UPDATE" {
			changed := []string{"OLD.id IS NOT NEW.id"}
			if t.Direct {
				for _, column := range t.Columns {
					quoted := sqlIdentifier(column.Name)
					changed = append(changed, "OLD."+quoted+" IS NOT NEW."+quoted)
				}
			} else {
				changed = append(changed, "OLD.data IS NOT NEW.data")
			}
			// A flat OR would exceed SQLite's expression depth on a wide table.
			if t.Direct {
				when = " WHEN CASE WHEN " + strings.Join(changed, " THEN 1 WHEN ") + " THEN 1 ELSE 0 END"
			} else {
				when = " WHEN " + strings.Join(changed, " OR ")
			}
		}
		if _, err := tx.ExecContext(ctx, "CREATE TRIGGER IF NOT EXISTS "+name+" AFTER "+operation+" ON "+physical+
			when+" BEGIN "+bumpManagedVersion(t.Name)+" END"); err != nil {
			return err
		}
	}
	return nil
}

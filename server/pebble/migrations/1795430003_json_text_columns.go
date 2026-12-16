package migrations

import (
	"fmt"
	"strings"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/security"
)

func init() {
	core.SystemMigrations.Register(func(app core.App) error {
		collections, err := app.FindAllCollections(core.CollectionTypeBase, core.CollectionTypeAuth)
		if err != nil {
			return err
		}
		for _, collection := range collections {
			if err := migrateJSONTextColumns(app, collection); err != nil {
				return fmt.Errorf("migrate JSON storage for %s: %w", collection.Name, err)
			}
		}
		if app.HasTable("_pebble_sync_replica") {
			// Republish rows under a new bucket version, including rows whose
			// stored values did not need rewriting.
			_, err = app.DB().NewQuery("UPDATE _pebble_sync_replica SET rebuild=1 WHERE id=1").Execute()
		}
		return err
	}, nil)
}

func migrateJSONTextColumns(app core.App, collection *core.Collection) error {
	columns, err := app.TableInfo(collection.Name)
	if err != nil {
		return err
	}
	for _, column := range columns {
		if !strings.EqualFold(column.Type, "JSON") {
			continue
		}
		field := collection.Fields.GetByName(column.Name)
		if field == nil || !strings.HasPrefix(field.ColumnType(app), "TEXT ") {
			continue
		}
		table := quoteMigrationIdentifier(collection.Name)
		name := quoteMigrationIdentifier(column.Name)
		temporary := quoteMigrationIdentifier("_json_" + security.PseudorandomString(12))
		// Turso supports changing a column definition when it is renamed.
		// Renaming it back preserves its position and dependent schema objects.
		for _, q := range []string{
			"ALTER TABLE " + table + " ALTER COLUMN " + name + " TO " + temporary + " " + field.ColumnType(app),
			"ALTER TABLE " + table + " RENAME COLUMN " + temporary + " TO " + name,
			"UPDATE " + table + " SET " + name + "=CAST(" + name + " AS TEXT) WHERE typeof(" + name + ")='integer'",
			"UPDATE " + table + " SET " + name + "=printf('%!.17g'," + name + ") WHERE typeof(" + name + ")='real'",
		} {
			if _, err := app.DB().NewQuery(q).Execute(); err != nil {
				return fmt.Errorf("convert column %s: %w", column.Name, err)
			}
		}
	}
	return nil
}

func quoteMigrationIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

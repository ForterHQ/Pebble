package platform

import (
	"testing"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

func TestJSONStorageMigrationOnTurso(t *testing.T) {
	app := newEnvironmentTestApp(t, "development")
	collection := core.NewBaseCollection("json_items")
	collection.Fields.Add(&core.JSONField{Name: "document"}, &core.GeoPointField{Name: "coordinates"},
		&core.SelectField{Name: "tags", MaxSelect: 2, ValueType: core.SelectTypeText, Options: []core.SelectOption{{Code: "a"}, {Code: "b"}}})
	collection.AddIndex("json_document", false, "document", "")
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
	exec := func(query string) {
		t.Helper()
		if _, err := app.DB().NewQuery(query).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	exec("ALTER TABLE json_items ALTER COLUMN document TO old_document JSON DEFAULT NULL")
	exec("ALTER TABLE json_items RENAME COLUMN old_document TO document")
	exec("ALTER TABLE json_items ALTER COLUMN tags TO old_tags JSON DEFAULT '[]' NOT NULL")
	exec("ALTER TABLE json_items RENAME COLUMN old_tags TO tags")
	exec("ALTER TABLE json_items ALTER COLUMN coordinates TO old_coordinates JSON DEFAULT '{\"lon\":0,\"lat\":0}' NOT NULL")
	exec("ALTER TABLE json_items RENAME COLUMN old_coordinates TO coordinates")
	exec("CREATE VIEW json_items_view AS SELECT document, tags, coordinates FROM json_items")
	exec("INSERT INTO json_items (id,document,tags) VALUES ('value','123','[\"a\"]'),('unset',NULL,'[]'),('real','0.125','[]')")
	exec("CREATE TABLE IF NOT EXISTS _pebble_sync_replica (id INTEGER PRIMARY KEY, rebuild INTEGER NOT NULL)")
	exec("INSERT INTO _pebble_sync_replica (id,rebuild) VALUES (1,0) ON CONFLICT DO NOTHING")
	exec("DELETE FROM _migrations WHERE file='1795430003_json_text_columns.go'")
	if err := app.RunSystemMigrations(); err != nil {
		t.Fatal(err)
	}
	var rebuild int
	if err := app.DB().NewQuery("SELECT rebuild FROM _pebble_sync_replica WHERE id=1").Row(&rebuild); err != nil || rebuild != 1 {
		t.Fatalf("migration did not request a new sync snapshot: rebuild=%d, err=%v", rebuild, err)
	}

	var rows []struct {
		Storage string
		Kind    string
		Tags    string
		Point   string
	}
	if err := app.DB().NewQuery(`SELECT typeof(document) AS storage, COALESCE(json_type(document),'sql-null') AS kind,
		json_type(tags) AS tags, json_type(coordinates) AS point FROM json_items_view`).All(&rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows lost during migration: %+v", rows)
	}
	for id, want := range map[string]struct{ storage, kind string }{
		"value": {"text", "integer"}, "real": {"text", "real"}, "unset": {"null", "sql-null"},
	} {
		var actual struct {
			Storage string
			Kind    string
		}
		if err := app.DB().NewQuery(`SELECT typeof(document) AS storage, COALESCE(json_type(document),'sql-null') AS kind
			FROM json_items WHERE id={:id}`).Bind(dbx.Params{"id": id}).One(&actual); err != nil {
			t.Fatal(err)
		}
		if actual.Storage != want.storage || actual.Kind != want.kind {
			t.Fatalf("%s: got %+v, want %+v", id, actual, want)
		}
	}
	for _, row := range rows {
		if row.Tags != "array" || row.Point != "object" {
			t.Fatalf("invalid shapes in view: %+v", row)
		}
	}
	columns, err := app.TableInfo(collection.Name)
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range columns {
		if column.Type != "TEXT" {
			t.Fatalf("expected TEXT for %s: %s", column.Name, column.Type)
		}
	}
	indexes, err := app.TableIndexes(collection.Name)
	if err != nil || indexes["json_document"] == "" {
		t.Fatalf("migration lost index: %+v, %v", indexes, err)
	}
}

func TestTypedEnumMigrationOnTurso(t *testing.T) {
	app := newEnvironmentTestApp(t, "development")
	table := core.NewBaseCollection("old_enum_items")
	table.Fields.Add(
		&core.TextField{Name: "title"},
		&core.SelectField{Name: "category", ValueType: core.SelectTypeText, Required: true, Options: []core.SelectOption{{Code: "legacy"}}},
	)
	table.AddIndex("old_enum_category", false, "category", "")
	if err := app.Save(table); err != nil {
		t.Fatal(err)
	}
	row := core.NewRecord(table)
	row.Set("title", "keep")
	row.Set("category", "legacy")
	if err := app.Save(row); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE VIEW old_enum_view AS SELECT id, category FROM old_enum_items`,
		`UPDATE _collections SET fields=json_remove(fields,'$[2].valueType','$[2].options') WHERE name='old_enum_items'`,
		`DELETE FROM _migrations WHERE file='1795430004_typed_enums.go'`,
	} {
		if _, err := app.DB().NewQuery(query).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.ReloadCachedCollections(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunSystemMigrations(); err != nil {
		t.Fatal(err)
	}
	table, err := app.FindCollectionByNameOrId(table.Id)
	if err != nil {
		t.Fatal(err)
	}
	enum := table.Fields.GetByName("category").(*core.SelectField)
	if enum.Required || len(enum.Options) != 0 {
		t.Fatalf("legacy enum was not reset: %#v", enum)
	}
	row, err = app.FindRecordById(table, row.Id)
	if err != nil || row.GetRaw("category") != nil || row.GetString("title") != "keep" {
		t.Fatalf("unexpected migrated record: %v, %v", row, err)
	}
	var count int
	if err := app.DB().NewQuery(`SELECT count(*) FROM old_enum_view WHERE category IS NULL`).Row(&count); err != nil || count != 1 {
		t.Fatalf("view is invalid: %d, %v", count, err)
	}
	indexes, err := app.TableIndexes(table.Name)
	if err != nil || indexes["old_enum_category"] == "" {
		t.Fatalf("migration lost the category index: %v, %v", indexes, err)
	}
}

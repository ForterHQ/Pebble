package core_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tests"
)

func TestSelectFieldBaseMethods(t *testing.T) {
	testFieldBaseMethods(t, core.FieldTypeSelect)
}

func TestSelectFieldTypedValues(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()

	collection := core.NewBaseCollection("typed_enums")
	collection.Fields.Add(
		&core.SelectField{Name: "empty", ValueType: core.SelectTypeInt},
		&core.SelectField{Name: "position", ValueType: core.SelectTypeInt, Options: []core.SelectOption{{Note: "位置"}, {Note: "联系人"}}},
		&core.SelectField{Name: "color", ValueType: core.SelectTypeText, Options: []core.SelectOption{{Code: "001"}, {Code: "none"}}},
		&core.SelectField{Name: "positions", ValueType: core.SelectTypeInt, MaxSelect: 2, Options: []core.SelectOption{{}, {}}},
		&core.SelectField{Name: "colors", ValueType: core.SelectTypeText, MaxSelect: 2, Options: []core.SelectOption{{Code: "001"}, {Code: "none"}}},
	)
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}

	columns, err := app.TableInfo(collection.Name)
	if err != nil {
		t.Fatal(err)
	}
	wantTypes := map[string]string{"position": "INTEGER", "color": "TEXT", "positions": "TEXT", "colors": "TEXT"}
	for _, column := range columns {
		if want, found := wantTypes[column.Name]; found && column.Type != want {
			t.Errorf("%s column type: got %s, want %s", column.Name, column.Type, want)
		}
	}
	record := core.NewRecord(collection)
	assertEnumJSON(t, collection.Fields.GetByName("empty").(*core.SelectField).Options, "[]")
	assertEnumJSON(t, record.Get("empty"), "null")
	assertEnumJSON(t, record.Get("position"), "null")
	assertEnumJSON(t, record.Get("color"), "null")
	assertEnumJSON(t, record.Get("positions"), "[]")
	assertEnumJSON(t, record.Get("colors"), "[]")
	record.Set("position", 0)
	record.Set("color", "none")
	record.Set("positions", []int{0})
	record.Set("positions+", 1)
	record.Set("positions-", 0)
	record.Set("+positions", 0)
	record.Set("colors", []string{"001", "none"})
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}

	record, err = app.FindRecordById(collection, record.Id)
	if err != nil {
		t.Fatal(err)
	}
	assertEnumJSON(t, record.Get("position"), "0")
	assertEnumJSON(t, record.Get("color"), `"none"`)
	assertEnumJSON(t, record.Get("positions"), "[0,1]")
	assertEnumJSON(t, record.Get("colors"), `["001","none"]`)

	for _, tc := range []struct {
		field string
		value any
		want  string
	}{
		{"position", "0", "安全整数"},
		{"position", 0.5, "安全整数"},
		{"position", true, "安全整数"},
		{"position", 5, "不在该字段"},
		{"color", 1, "文本编码"},
		{"colors", "001", "编码数组"},
		{"positions", nil, "使用 [] 清空"},
		{"positions", []any{0, nil}, "[1]"},
		{"positions", []int{0, 0}, "重复"},
	} {
		record := record.Fresh()
		record.Set(tc.field, tc.value)
		err := app.Save(record)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s=%v: got %v, want %s", tc.field, tc.value, err, tc.want)
		}
	}

	record.Set("position", nil)
	record.Set("positions", []int{})
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
}

func TestSelectFieldOptionChanges(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()

	collection := core.NewBaseCollection("enum_changes")
	collection.Fields.Add(&core.TextField{Name: "title"}, &core.SelectField{
		Name: "category", ValueType: core.SelectTypeInt, Required: true, Options: []core.SelectOption{{}, {}},
	})
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(collection)
	record.Set("title", "keep this")
	if err := app.Save(record); err == nil {
		t.Fatal("required enum accepted empty value")
	}
	record.Set("category", 0)
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	enum := collection.Fields.GetByName("category").(*core.SelectField)
	options := enum.Options
	enum.Options = options[1:]
	if err := app.Save(collection); err == nil || !strings.Contains(err.Error(), "仍被 1 条记录使用") {
		t.Fatalf("expected referenced option error, got %v", err)
	}
	enum.Options = append(options[:1:1], core.SelectOption{Note: "new"})
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
	assertEnumJSON(t, enum.Options[1].Code, "2")

	stale, err := app.FindCollectionByNameOrId(collection.Id)
	if err != nil {
		t.Fatal(err)
	}
	// Custom codes are accepted in display order, followed by automatic allocation.
	enum.Options = append(enum.Options, core.SelectOption{Code: 8}, core.SelectOption{Code: 4}, core.SelectOption{})
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
	assertEnumJSON(t, enum.Options[2].Code, "8")
	assertEnumJSON(t, enum.Options[3].Code, "4")
	assertEnumJSON(t, enum.Options[4].Code, "9")
	assertEnumJSON(t, enum.NextCode, "10")

	staleField := stale.Fields.GetByName("category").(*core.SelectField)
	staleField.Options = append(staleField.Options, core.SelectOption{Code: 10})
	if err := app.Save(stale); err == nil || !strings.Contains(err.Error(), "请刷新后重试") {
		t.Fatalf("expected stale option update error, got %v", err)
	}
	// An unused value below the counter cannot be assigned by a later edit.
	enum.Options = append(enum.Options, core.SelectOption{Code: 1})
	if err := app.Save(collection); err == nil || !strings.Contains(err.Error(), "至少为 10") {
		t.Fatalf("expected reserved option error, got %v", err)
	}

	enum.ValueType = core.SelectTypeText
	enum.Required = false
	enum.Options = []core.SelectOption{{Code: "none"}}
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
	record, err = app.FindRecordById(collection, record.Id)
	if err != nil {
		t.Fatal(err)
	}
	assertEnumJSON(t, record.Get("category"), "null")
	assertEnumJSON(t, record.Get("title"), `"keep this"`)
}

func assertEnumJSON(t *testing.T, value any, want string) {
	t.Helper()
	got, err := json.Marshal(value)
	if err != nil || string(got) != want {
		t.Fatalf("got %s, want %s (%v)", got, want, err)
	}
}

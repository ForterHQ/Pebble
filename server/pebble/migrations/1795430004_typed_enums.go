package migrations

import (
	"fmt"

	"github.com/pebble/pebble/core"
)

func init() {
	core.SystemMigrations.Register(func(app core.App) error {
		collections, err := app.FindAllCollections(core.CollectionTypeBase, core.CollectionTypeAuth)
		if err != nil {
			return err
		}
		changed := false
		for _, collection := range collections {
			save := false
			for _, field := range collection.Fields {
				enum, ok := field.(*core.SelectField)
				if !ok || enum.ValueType != "" {
					continue
				}
				enum.ValueType = core.SelectTypeText
				switch {
				case collection.Name == "users" && enum.Name == "account_type":
					enum.Options = []core.SelectOption{{Code: "registered", Note: "正式用户"}, {Code: "anonymous", Note: "游客"}}
				case collection.Name == "users" && enum.Name == "status":
					enum.Options = []core.SelectOption{{Code: "active", Note: "正常"}, {Code: "disabled", Note: "停用"}}
				default:
					enum.Options = []core.SelectOption{}
					enum.Required = false
				}
				save = true
			}
			if save {
				if err := app.Save(collection); err != nil {
					return fmt.Errorf("rebuild enums in %s: %w", collection.Name, err)
				}
				changed = true
			}
		}
		if changed && app.HasTable("_pebble_sync_replica") {
			_, err = app.DB().NewQuery("UPDATE _pebble_sync_replica SET rebuild=1 WHERE id=1").Execute()
		}
		return err
	}, nil)
}

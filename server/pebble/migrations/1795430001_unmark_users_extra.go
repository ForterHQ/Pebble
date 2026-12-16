package migrations

import "github.com/pebble/pebble/core"

func init() {
	core.SystemMigrations.Register(func(txApp core.App) error {
		users, err := txApp.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		if field := users.Fields.GetByName("extra"); field != nil && field.GetSystem() {
			field.SetSystem(false)
			return txApp.Save(users)
		}
		return nil
	}, func(txApp core.App) error { return nil })
}

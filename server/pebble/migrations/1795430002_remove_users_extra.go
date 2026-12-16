package migrations

import "github.com/pebble/pebble/core"

func init() {
	core.SystemMigrations.Register(func(txApp core.App) error {
		users, err := txApp.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		if users.Fields.GetByName("extra") == nil {
			return nil
		}
		users.Fields.RemoveByName("extra")
		return txApp.Save(users)
	}, func(txApp core.App) error { return nil })
}

package migrations

import (
	"github.com/pebble/pebble/core"
)

func init() {
	core.SystemMigrations.Register(func(txApp core.App) error {
		users, err := txApp.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		for _, name := range []string{"name", "avatar", "created", "updated", "account_type", "status"} {
			if field := users.Fields.GetByName(name); field != nil {
				field.SetSystem(true)
			}
		}
		return txApp.Save(users)
	}, func(txApp core.App) error { return nil })
}

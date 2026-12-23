package migrations

import "github.com/pebble/pebble/core"

func init() {
	core.SystemMigrations.Register(func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		users.Fields.Add(
			&core.NumberField{Name: "last_login_at", OnlyInt: true, Hidden: true, System: true},
			&core.TextField{Name: "last_login_identity_id", Hidden: true, System: true},
		)
		if err := app.Save(users); err != nil {
			return err
		}
		if !app.HasTable("_auth_audit") {
			return nil
		}
		// Historical OAuth audit entries also include binding, so only use
		// events whose purpose is known. These entries have no identity ID.
		_, err = app.DB().NewQuery(`WITH last_login AS (
			SELECT user_id, MAX(created_at) AS logged_at FROM _auth_audit
			WHERE result = 'ok' AND event IN ('login.code', 'login.password')
			GROUP BY user_id
		)
		UPDATE users SET last_login_at = last_login.logged_at
		FROM last_login WHERE users.id = last_login.user_id AND users.last_login_at = 0`).Execute()
		return err
	}, nil)
}

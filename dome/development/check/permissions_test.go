package development_test

import (
	"os"
	"testing"

	"github.com/pebble/pebble"
	"github.com/pebble/pebble/core"
	"pebble/server/storage/tursodb"
	"pebble/server/sync/platform"
)

func installWithDayCollections(t *testing.T, app core.App) {
	t.Helper()
	tags := core.NewBaseCollection("tags")
	tags.Id = "demotags0000001"
	tags.Fields.Add(&core.TextField{Name: "name"}, &core.TextField{Name: "color"})
	todos := core.NewBaseCollection("todos")
	todos.Id = "demotodos000001"
	todos.Fields.Add(&core.TextField{Name: "title"}, &core.TextField{Name: "note"}, &core.TextField{Name: "status"},
		&core.TextField{Name: "completed_at"}, &core.AutodateField{Name: "created", OnCreate: true},
		&core.RelationField{Name: "tag_ids", CollectionId: tags.Id, MaxSelect: 99})
	events := core.NewBaseCollection("countdowns")
	events.Id = "countdowns00001"
	for _, name := range []string{"title", "note", "target_date", "category", "color"} {
		events.Fields.Add(&core.TextField{Name: name})
	}
	events.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	for _, col := range []*core.Collection{tags, todos, events} {
		if err := app.Save(col); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := os.ReadFile("../collections.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.ImportCollectionsByMarshaledJSON(raw, false); err != nil {
		t.Fatal(err)
	}
}

func TestGroupRulesIsolation(t *testing.T) {
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	if err := platform.Install(app, platform.Options{Mode: "development"}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ResetBootstrapState()
	installWithDayCollections(t, app)

	record := func(table string, values map[string]any) *core.Record {
		t.Helper()
		col, err := app.FindCollectionByNameOrId(table)
		if err != nil {
			t.Fatal(err)
		}
		row := core.NewRecord(col)
		for key, value := range values {
			row.Set(key, value)
		}
		if err := app.Save(row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	person := func(mail string) *core.Record {
		return record("users", map[string]any{"email": mail, "account_type": "registered", "status": "active"})
	}
	owner := person("owner@example.test")
	member := person("member@example.test")
	outsider := person("outsider@example.test")
	group := record("withday_groups", map[string]any{"name": "共享组", "_created_by": owner.Id})
	legacy := record("withday_members", map[string]any{"group_id": group.Id, "user_id": member.Id, "_created_by": owner.Id})
	invite := record("withday_invites", map[string]any{"group_id": group.Id, "group_name": "共享组", "invited_user_id": member.Id, "_created_by": owner.Id, "status": "pending"})
	decoy := record("withday_invites", map[string]any{"group_id": group.Id, "group_name": "共享组", "invited_user_id": outsider.Id, "_created_by": owner.Id, "status": "accepted"})
	shared := record("todos", map[string]any{"group_id": group.Id, "_created_by": owner.Id})
	personal := record("todos", map[string]any{"_created_by": owner.Id})
	reminder := record("withday_reminders", map[string]any{"record_id": shared.Id, "kind": "task", "rule": "off", "_created_by": member.Id})

	check := func(label string, who, row *core.Record, rule *string, body map[string]any, want bool) {
		t.Helper()
		ok, err := app.CanAccessRecord(row, &core.RequestInfo{Auth: who, Body: body}, rule)
		if err != nil || ok != want {
			t.Errorf("%s: access=%v, want %v, error=%v", label, ok, want, err)
		}
	}
	check("owner reads personal", owner, personal, personal.Collection().ViewRule, nil, true)
	check("member denied personal", member, personal, personal.Collection().ViewRule, nil, false)
	check("pending or legacy member denied despite another accepted member", member, shared, shared.Collection().ViewRule, nil, false)
	check("pending member cannot list group", member, group, group.Collection().ListRule, nil, false)
	check("pending member cannot list another member", member, decoy, decoy.Collection().ListRule, nil, false)
	check("target reads own invitation", member, invite, invite.Collection().ViewRule, nil, true)
	check("other member cannot read pending invitation", outsider, invite, invite.Collection().ViewRule, nil, false)
	check("legacy membership cannot be issued", owner, legacy, legacy.Collection().CreateRule, nil, false)
	check("legacy membership cannot be downloaded via API", member, legacy, legacy.Collection().ViewRule, nil, false)
	check("owner can create a pending invite", owner, invite, invite.Collection().CreateRule, nil, true)
	check("member cannot create an invite to someone else's group", outsider, invite, invite.Collection().CreateRule, nil, false)
	accept := map[string]any{"status": "accepted"}
	check("owner cannot accept for member", owner, invite, invite.Collection().UpdateRule, accept, false)
	check("outsider cannot accept", outsider, invite, invite.Collection().UpdateRule, accept, false)
	check("target cannot rewrite group", member, invite, invite.Collection().UpdateRule, map[string]any{"status": "accepted", "group_id": "other"}, false)
	check("target cannot rewrite recipient", member, invite, invite.Collection().UpdateRule, map[string]any{"status": "accepted", "invited_user_id": outsider.Id}, false)
	check("target cannot rewrite the invite title", member, invite, invite.Collection().UpdateRule, map[string]any{"status": "accepted", "group_name": "Other"}, false)
	check("target can accept", member, invite, invite.Collection().UpdateRule, accept, true)
	check("target can decline", member, invite, invite.Collection().UpdateRule, map[string]any{"status": "declined"}, true)
	check("owner can cancel", owner, invite, invite.Collection().UpdateRule, map[string]any{"status": "cancelled"}, true)
	check("target cannot delete the invite", member, invite, invite.Collection().DeleteRule, nil, false)
	invite.Set("status", "accepted")
	if err := app.Save(invite); err != nil {
		t.Fatal(err)
	}
	check("member reads other accepted members", member, decoy, decoy.Collection().ViewRule, nil, true)
	check("member reads shared", member, shared, shared.Collection().ViewRule, nil, true)
	check("member updates status", member, shared, shared.Collection().UpdateRule, map[string]any{"status": "completed"}, true)
	check("member cannot move shared", member, shared, shared.Collection().UpdateRule, map[string]any{"group_id": ""}, false)
	check("member cannot change owner reminder", member, shared, shared.Collection().UpdateRule, map[string]any{"reminder": "before:5"}, false)
	check("member cannot delete owner task", member, shared, shared.Collection().DeleteRule, nil, false)
	check("member can leave", member, invite, invite.Collection().UpdateRule, map[string]any{"status": "left"}, true)
	check("owner can revoke", owner, invite, invite.Collection().UpdateRule, map[string]any{"status": "revoked"}, true)
	check("repeat acceptance denied", member, invite, invite.Collection().UpdateRule, accept, false)
	check("cannot create as already accepted", owner, invite, invite.Collection().CreateRule, nil, false)
	check("owner cannot read member reminder", owner, reminder, reminder.Collection().ViewRule, nil, false)
	group.Set("dissolved_at", "2026-01-04T00:00:00Z")
	if err := app.Save(group); err != nil {
		t.Fatal(err)
	}
	check("dissolved group readable", member, shared, shared.Collection().ViewRule, nil, true)
	check("dissolved group read-only", member, shared, shared.Collection().UpdateRule, nil, false)
	invite.Set("status", "revoked")
	if err := app.Save(invite); err != nil {
		t.Fatal(err)
	}
	check("revoked invitation cannot be replayed", member, invite, invite.Collection().UpdateRule, accept, false)
	check("removed member denied", member, shared, shared.Collection().ViewRule, nil, false)
	for _, terminal := range []string{"declined", "cancelled", "left"} {
		invite.Set("status", terminal)
		if err := app.Save(invite); err != nil {
			t.Fatal(err)
		}
		check(terminal+" invitation cannot be replayed", member, invite, invite.Collection().UpdateRule, accept, false)
	}
	invite.Set("status", "pending")
	if err := app.Save(invite); err != nil {
		t.Fatal(err)
	}
	check("cannot accept into a dissolved group", member, invite, invite.Collection().UpdateRule, accept, false)
}

package syncserver

import (
	"errors"
	"testing"

	"github.com/pebble/pebble"
	"github.com/pebble/pebble/core"
	"pebble/server/storage/tursodb"
)

func TestMaterializedRelationCount(t *testing.T) {
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	save := func(model core.Model) {
		t.Helper()
		if err := app.Save(model); err != nil {
			t.Fatal(err)
		}
	}
	groups := core.NewBaseCollection("groups")
	groups.Fields.Add(&core.NumberField{Name: "size", OnlyInt: true, RelationCount: true})
	save(groups)
	alice, bob := core.NewRecord(groups), core.NewRecord(groups)
	save(alice)
	save(bob)

	links := core.NewBaseCollection("memberships")
	links.Fields.Add(&core.RelationField{Name: "group", CollectionId: groups.Id, Required: true})
	save(links)
	makeLink := func(owner string) *core.Record {
		record := core.NewRecord(links)
		record.Set("group", owner)
		return record
	}
	link := makeLink(alice.Id)
	save(link)

	assertCount := func(id string, expected float64) {
		t.Helper()
		record, err := app.FindRecordById(groups, id)
		if err != nil {
			t.Fatal(err)
		}
		if got := record.GetFloat("size"); got != expected {
			t.Fatalf("count for %s = %v, want %v", id, got, expected)
		}
	}

	links.Fields.GetByName("group").(*core.RelationField).BacklinkName = "members"
	links.Fields.GetByName("group").(*core.RelationField).BacklinkCount = groups.Fields.GetByName("size").GetId()
	save(links)
	assertCount(alice.Id, 1)
	assertCount(bob.Id, 0)

	link.Set("group", bob.Id)
	save(link)
	assertCount(alice.Id, 0)
	assertCount(bob.Id, 1)

	bob.Set("size", 100)
	if err := app.Save(bob); err == nil {
		t.Fatal("accepted a client-supplied count")
	}
	assertCount(bob.Id, 1)

	abort := errors.New("rollback")
	err := app.RunInTransaction(func(tx core.App) error {
		if err := tx.Save(makeLink(bob.Id)); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	assertCount(bob.Id, 1)

	if err := app.Delete(link); err != nil {
		t.Fatal(err)
	}
	assertCount(bob.Id, 0)
	save(makeLink(bob.Id))
	groupField := links.Fields.GetByName("group").(*core.RelationField)
	groupField.BacklinkCount = ""
	save(links)
	assertCount(bob.Id, 0)
	groupField.BacklinkCount = groups.Fields.GetByName("size").GetId()
	save(links)
	assertCount(bob.Id, 1)
	if err := app.Delete(links); err != nil {
		t.Fatal(err)
	}
	assertCount(bob.Id, 0)
}

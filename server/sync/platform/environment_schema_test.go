package platform

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/pebble/pebble"
	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
	"pebble/server/storage/tursodb"
)

func newEnvironmentTestApp(t *testing.T, mode string) core.App {
	t.Helper()
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	if err := Install(app, Options{Mode: mode}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	return app
}

func TestEnvironmentSchemaDeploymentIsAdditiveAndKeepsRecords(t *testing.T) {
	dev := newEnvironmentTestApp(t, "development")
	prod := newEnvironmentTestApp(t, "production")
	devNotes := core.NewBaseCollection("notes")
	devNotes.Fields.Add(&core.TextField{Name: "title"}, &core.BoolField{Name: "pinned"})
	if err := dev.Save(devNotes); err != nil {
		t.Fatal(err)
	}
	prodNotes := core.NewBaseCollection("notes")
	prodNotes.Fields.Add(&core.TextField{Name: "title"})
	if err := prod.Save(prodNotes); err != nil {
		t.Fatal(err)
	}

	liveNotes, err := prod.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(liveNotes)
	record.Set("title", "keep this row")
	if err := prod.Save(record); err != nil {
		t.Fatal(err)
	}

	devUsers, err := dev.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	devUsers.Fields.Add(&core.JSONField{Name: "extra"})
	if err := dev.Save(devUsers); err != nil {
		t.Fatal(err)
	}

	diff, err := environmentSchemaDiff(dev, prod)
	if err != nil {
		t.Fatal(err)
	}
	if len(diff.Changes) != 2 {
		t.Fatalf("expected note field and users extension changes, got %#v", diff.Changes)
	}
	for _, change := range diff.Changes {
		if !change.Deployable {
			t.Fatalf("unexpected blocked change: %#v", change)
		}
	}
	if _, err := deployEnvironmentSchema(dev, prod, diff.Token); err != nil {
		t.Fatal(err)
	}

	updatedNotes, err := prod.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	if updatedNotes.Fields.GetByName("pinned") == nil {
		t.Fatal("new field was not deployed")
	}
	if _, err = prod.FindRecordById(updatedNotes, record.Id); err != nil {
		t.Fatalf("existing record was lost: %v", err)
	}
	prodUsers, err := prod.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	if prodUsers.Fields.GetByName("extra") == nil {
		t.Fatal("users extension field was not deployed")
	}
}

func TestEnvironmentSchemaDeploymentBlocksDeletionAndTypeChanges(t *testing.T) {
	dev := newEnvironmentTestApp(t, "development")
	prod := newEnvironmentTestApp(t, "production")
	devCollection := core.NewBaseCollection("notes")
	devCollection.Fields.Add(&core.TextField{Name: "title"})
	if err := dev.Save(devCollection); err != nil {
		t.Fatal(err)
	}
	prodCollection := core.NewBaseCollection("notes")
	prodCollection.Fields.Add(&core.NumberField{Name: "title"}, &core.TextField{Name: "old_field"})
	if err := prod.Save(prodCollection); err != nil {
		t.Fatal(err)
	}
	diff, err := environmentSchemaDiff(dev, prod)
	if err != nil {
		t.Fatal(err)
	}
	if len(diff.Changes) != 2 {
		t.Fatalf("expected type change and removal, got %#v", diff.Changes)
	}
	for _, change := range diff.Changes {
		if change.Deployable {
			t.Fatalf("expected blocked change: %#v", change)
		}
	}
}

func TestEnvironmentSchemaDiffReportsCollectionSettingsChanges(t *testing.T) {
	dev := newEnvironmentTestApp(t, "development")
	prod := newEnvironmentTestApp(t, "production")

	devCollection := core.NewBaseCollection("notes")
	devCollection.Fields.Add(&core.TextField{Name: "title"})
	rule := "@request.auth.id != ''"
	devCollection.ListRule = &rule
	if err := dev.Save(devCollection); err != nil {
		t.Fatal(err)
	}

	prodCollection := core.NewBaseCollection("notes")
	prodCollection.Fields.Add(&core.TextField{Name: "title"})
	if err := prod.Save(prodCollection); err != nil {
		t.Fatal(err)
	}

	diff, err := environmentSchemaDiff(dev, prod)
	if err != nil {
		t.Fatal(err)
	}
	if len(diff.Changes) != 1 || diff.Changes[0].Change != "集合配置变化" || diff.Changes[0].Deployable {
		t.Fatalf("expected collection settings change to be reported as blocked, got %#v", diff.Changes)
	}
}

func TestDeployedSchemaIsProtectedInDevelopment(t *testing.T) {
	dev := newEnvironmentTestApp(t, "development")
	prod := newEnvironmentTestApp(t, "production")
	if err := InstallEnvironmentSchemaDeployment(dev, prod); err != nil {
		t.Fatal(err)
	}
	deployed := core.NewBaseCollection("notes")
	deployed.Fields.Add(&core.TextField{Name: "title"})
	if err := prod.Save(deployed); err != nil {
		t.Fatal(err)
	}

	incoming, err := cloneCollection(deployed)
	if err != nil {
		t.Fatal(err)
	}
	incoming.Fields.Add(&core.BoolField{Name: "done"})
	if err := validateDeployedCollectionUpdate(deployed, incoming, nil); err != nil {
		t.Fatalf("new field should remain editable: %v", err)
	}

	changed, err := cloneCollection(incoming)
	if err != nil {
		t.Fatal(err)
	}
	changed.Fields.RemoveByName("title")
	changed.Fields.Add(&core.NumberField{Name: "title"})
	if err := validateDeployedCollectionUpdate(deployed, changed, nil); err == nil {
		t.Fatal("published field type change was accepted")
	}

	removed := core.NewBaseCollection("notes")
	if err := validateDeployedCollectionUpdate(deployed, removed, nil); err == nil {
		t.Fatal("published field deletion was accepted")
	}
}

func TestDeployedSchemaProtectionCoversCollectionImports(t *testing.T) {
	dev := newEnvironmentTestApp(t, "development")
	prod := newEnvironmentTestApp(t, "production")
	if err := InstallEnvironmentSchemaDeployment(dev, prod); err != nil {
		t.Fatal(err)
	}
	deployed := core.NewBaseCollection("notes")
	deployed.Fields.Add(&core.TextField{Name: "title"})
	for _, app := range []core.App{dev, prod} {
		notes := core.NewBaseCollection("notes", deployed.Id)
		notes.Fields.Add(&core.TextField{Name: "title"})
		notes.AddIndex("idx_notes_title", false, "title", "")
		if err := app.Save(notes); err != nil {
			t.Fatal(err)
		}
	}
	prodNotes, err := prod.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(prodNotes)
	record.Set("title", "Keep this row")
	if err := prod.Save(record); err != nil {
		t.Fatal(err)
	}
	r, err := apis.NewRouter(dev)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dev.OnTerminate().Trigger(&core.TerminateEvent{App: dev}) })
	if err := dev.OnServe().Trigger(&core.ServeEvent{App: dev, Router: r, Server: &http.Server{}}); err != nil {
		t.Fatal(err)
	}
	mux, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := user(t, dev, "_superusers").NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}

	importJSON := func(collections []any, deleteMissing bool, status int, message string) {
		t.Helper()
		res := request(t, mux, http.MethodPut, "/api/collections/import", admin, map[string]any{
			"collections": collections, "deleteMissing": deleteMissing,
		})
		if res.Code != status || !strings.Contains(res.Body.String(), message) {
			t.Fatalf("import %d, want %d with %q: %s", res.Code, status, message, res.Body)
		}
	}
	system, err := dev.FindCollectionByNameOrId("_superusers")
	if err != nil {
		t.Fatal(err)
	}
	additive := []any{
		system,
		map[string]any{"id": deployed.Id, "name": "notes", "type": "base", "indexes": []string{},
			"fields": []map[string]any{{"name": "done", "type": "bool"}}},
		map[string]any{"name": "tasks", "type": "base", "fields": []map[string]any{{"name": "title", "type": "text"}}},
	}
	importJSON(additive, false, http.StatusNoContent, "")
	for _, name := range []string{"notes", "tasks"} {
		collection, err := dev.FindCollectionByNameOrId(name)
		if err != nil || collection.Fields.GetByName("title") == nil || collection.Fields.GetByName(CreatedByField) == nil {
			t.Fatalf("missing merged fields for %s: %v (%v)", name, collection, err)
		}
		indexes, err := dev.TableIndexes(name)
		if err != nil || !isCreatedByIndex(indexes[createdByIndexName(name)]) {
			t.Fatalf("missing managed index for %s: %v (%v)", name, indexes, err)
		}
		if name == "notes" && indexes["idx_notes_title"] == "" {
			t.Fatal("import lost the existing notes index")
		}
	}

	deploy := func(changeCount int) {
		t.Helper()
		diffJSON := request(t, mux, http.MethodGet, "/api/sync/v1/admin/environment/schema-diff", admin, nil)
		var diff EnvironmentSchemaDiff
		if err := json.Unmarshal(diffJSON.Body.Bytes(), &diff); diffJSON.Code != http.StatusOK || err != nil || len(diff.Changes) != changeCount {
			t.Fatalf("unexpected deployment preview %d: %s (%v)", diffJSON.Code, diffJSON.Body, err)
		}
		res := request(t, mux, http.MethodPost, "/api/sync/v1/admin/environment/schema-deploy", admin, map[string]string{"token": diff.Token})
		if res.Code != http.StatusOK {
			t.Fatalf("deployment failed %d: %s", res.Code, res.Body)
		}
	}
	deploy(2)
	if _, err := prod.FindCollectionByNameOrId("tasks"); err != nil {
		t.Fatal(err)
	}
	notes, err := prod.FindCollectionByNameOrId("notes")
	if err != nil || notes.Fields.GetByName("done") == nil {
		t.Fatalf("new field was not deployed: %v", err)
	}
	if row, err := prod.FindRecordById(notes, record.Id); err != nil || row.GetString("title") != "Keep this row" {
		t.Fatalf("existing production data was changed: %v (%v)", row, err)
	}
	importJSON([]any{map[string]any{"id": notes.Id, "name": "notes", "indexes": []string{
		`create index if not exists "idx_notes_title" on "notes" ("title")`,
		`CREATE INDEX idx_notes_done ON notes (done)`,
	}}}, false, http.StatusNoContent, "")
	deploy(1)
	indexes, err := prod.TableIndexes("notes")
	if err != nil || indexes["idx_notes_done"] == "" {
		t.Fatalf("added index was not deployed: %v (%v)", indexes, err)
	}
	importJSON([]any{map[string]any{"id": notes.Id, "name": "notes", "indexes": []string{
		`CREATE UNIQUE INDEX idx_notes_title ON notes (title)`,
	}}}, false, http.StatusBadRequest, "idx_notes_title")
	deletingIndex, err := cloneCollection(notes)
	if err != nil {
		t.Fatal(err)
	}
	deletingIndex.RemoveIndex("idx_notes_title")
	importJSON([]any{deletingIndex, map[string]any{"name": "tasks"}}, true, http.StatusBadRequest, "idx_notes_title")

	breaking, err := cloneCollection(notes)
	if err != nil {
		t.Fatal(err)
	}
	titleID := breaking.Fields.GetByName("title").GetId()
	breaking.Fields.Add(&core.NumberField{Id: titleID, Name: "title"})
	importJSON([]any{breaking}, false, http.StatusBadRequest, "notes.title")
	importJSON([]any{map[string]any{"name": "draft", "type": "base"}}, true, http.StatusBadRequest, "删除缺失集合")
	if dev.HasTable("draft") {
		t.Fatal("rejected import left a draft table")
	}

	renamed, err := cloneCollection(notes)
	if err != nil {
		t.Fatal(err)
	}
	renamed.Name = "renamed_notes"
	importJSON([]any{renamed}, false, http.StatusBadRequest, "集合设置不能修改")

	for _, app := range []core.App{dev, prod} {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			t.Fatal(err)
		}
		users.Fields.Add(&core.TextField{Name: "department"})
		if err := app.Save(users); err != nil {
			t.Fatal(err)
		}
	}
	importJSON([]any{map[string]any{"name": "users", "fields": []map[string]any{{"name": "region", "type": "text"}}}},
		false, http.StatusNoContent, "")
	importJSON([]any{notes, map[string]any{"name": "tasks"}, map[string]any{"name": "users"}},
		true, http.StatusBadRequest, "users.department")
}
func cloneCollection(c *core.Collection) (*core.Collection, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	clone := &core.Collection{}
	if err = json.Unmarshal(b, clone); err != nil {
		return nil, err
	}
	return clone, nil
}

func TestEnvironmentSchemaDeploysRelatedCollectionsTogether(t *testing.T) {
	dev := newEnvironmentTestApp(t, "development")
	prod := newEnvironmentTestApp(t, "production")
	devParent := core.NewBaseCollection("z_parent", "dev_parent")
	devParent.Fields.Add(&core.TextField{Name: "title"})
	if err := dev.Save(devParent); err != nil {
		t.Fatal(err)
	}
	prodParent := core.NewBaseCollection("z_parent", "prod_parent")
	prodParent.Fields.Add(&core.TextField{Name: "title"})
	if err := prod.Save(prodParent); err != nil {
		t.Fatal(err)
	}
	labels := core.NewBaseCollection("z_labels")
	if err := dev.Save(labels); err != nil {
		t.Fatal(err)
	}
	child := core.NewBaseCollection("a_child")
	child.Fields.Add(
		&core.RelationField{Name: "parent", CollectionId: devParent.Id},
		&core.RelationField{Name: "label", CollectionId: labels.Id},
	)
	if err := dev.Save(child); err != nil {
		t.Fatal(err)
	}
	labels.Fields.Add(&core.RelationField{Name: "child", CollectionId: child.Id})
	if err := dev.Save(labels); err != nil {
		t.Fatal(err)
	}
	diff, err := environmentSchemaDiff(dev, prod)
	if err != nil || len(diff.Changes) != 2 {
		t.Fatalf("expected two new collections: %#v, %v", diff.Changes, err)
	}
	if _, err := prod.DB().NewQuery(`CREATE TABLE _sync_environment_deployments (
		token TEXT NOT NULL CHECK (token = ''), changes TEXT NOT NULL
	)`).Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := deployEnvironmentSchema(dev, prod, diff.Token); err == nil {
		t.Fatal("expected history write to fail")
	}
	for _, collection := range []*core.Collection{child, labels} {
		if _, err := prod.FindCollectionByNameOrId(collection.Id); !errors.Is(err, sql.ErrNoRows) || prod.HasTable(collection.Name) {
			t.Fatalf("failed deployment left collection %s in production: %v", collection.Name, err)
		}
	}
	if _, err := prod.DB().NewQuery("DROP TABLE _sync_environment_deployments").Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := deployEnvironmentSchema(dev, prod, diff.Token); err != nil {
		t.Fatal(err)
	}
	deployed, err := prod.FindCollectionByNameOrId(child.Id)
	if err != nil {
		t.Fatal(err)
	}
	if parent := deployed.Fields.GetByName("parent").(*core.RelationField); parent.CollectionId != prodParent.Id {
		t.Fatalf("relation points to %s, want %s", parent.CollectionId, prodParent.Id)
	}
	localCollections, err := schemaCollections(dev)
	if err != nil {
		t.Fatal(err)
	}
	productionCollections, err := schemaCollections(prod)
	if err != nil {
		t.Fatal(err)
	}
	productionIDs := productionCollectionIDs(localCollections, productionCollections)
	child.Fields.Add(&core.TextField{Name: "description"})
	if err := validateDeployedCollectionUpdate(deployed, child, productionIDs); err != nil {
		t.Fatalf("adding a field after deploying a mapped relation: %v", err)
	}
	child.Fields.GetByName("parent").(*core.RelationField).CollectionId = labels.Id
	if err := validateDeployedCollectionUpdate(deployed, child, productionIDs); err == nil {
		t.Fatal("replacing the relation target was accepted")
	}
	if diff, err := environmentSchemaDiff(dev, prod); err != nil || len(diff.Changes) != 0 {
		t.Fatalf("unexpected pending changes after deploy: %#v, %v", diff.Changes, err)
	}
	if _, err := deployEnvironmentSchema(dev, prod, diff.Token); err == nil {
		t.Fatal("stale preview was accepted")
	}
	var history int
	if err := prod.DB().NewQuery("SELECT COUNT(*) FROM _sync_environment_deployments").Row(&history); err != nil || history != 1 {
		t.Fatalf("expected one committed deployment: %d, %v", history, err)
	}
}

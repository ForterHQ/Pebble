package platform

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pebble/pebble/core"

	"pebble/server/cloudmethods"
)

func TestCloudMethodRelatedQueries(t *testing.T) {
	app, handler := testApp(t, "development")
	admin := cloudAdminToken(t, app)
	alice, bob := user(t, app, "users"), user(t, app, "users")
	tasks, checks, _ := cloudCollections(t, app)
	viewRule := "_created_by = @request.auth.id && @request.context = 'expand'"
	makeTarget := func(name string, fields ...core.Field) *core.Collection {
		t.Helper()
		table := core.NewBaseCollection(name)
		table.Fields.Add(&core.TextField{Name: "name"}, &core.TextField{Name: "secret", Hidden: true})
		table.Fields.Add(fields...)
		table.ViewRule = &viewRule
		if err := app.Save(table); err != nil {
			t.Fatal(err)
		}
		return table
	}
	workspaces := makeTarget("workspaces")
	projects := makeTarget("projects", &core.RelationField{Name: "workspace", CollectionId: workspaces.Id, MaxSelect: 1})
	labels := makeTarget("labels")
	taskDetails := makeTarget("task_details", &core.RelationField{Name: "task", CollectionId: tasks.Id, MaxSelect: 1})
	taskDetails.AddIndex("unique_task_details_task", true, "task", "")
	taskGroups := makeTarget("task_groups", &core.RelationField{Name: "tasks", CollectionId: tasks.Id, MaxSelect: 5})
	checks.ViewRule = &viewRule
	tasks.Fields.Add(
		&core.RelationField{Name: "project", CollectionId: projects.Id, MaxSelect: 1},
		&core.RelationField{Name: "labels", CollectionId: labels.Id, MaxSelect: 5},
		&core.RelationField{Name: "private_project", CollectionId: projects.Id, MaxSelect: 1, Hidden: true},
	)
	for _, table := range []*core.Collection{tasks, checks, taskDetails} {
		if err := app.Save(table); err != nil {
			t.Fatal(err)
		}
	}
	ws := cloudRecord(t, app, workspaces, alice, map[string]any{"name": "Workspace"})
	project := cloudRecord(t, app, projects, alice, map[string]any{"name": "Visible", "workspace": ws.Id, "secret": "hidden!"})
	private := cloudRecord(t, app, projects, bob, map[string]any{"name": "Private"})
	firstLabel := cloudRecord(t, app, labels, alice, map[string]any{"name": "First"})
	lastLabel := cloudRecord(t, app, labels, alice, map[string]any{"name": "Last"})
	bobLabel := cloudRecord(t, app, labels, bob, map[string]any{"name": "Bob's label"})
	first := cloudRecord(t, app, tasks, alice, map[string]any{
		"title": "One", "project": project.Id, "labels": []string{lastLabel.Id, bobLabel.Id, firstLabel.Id},
	})
	second := cloudRecord(t, app, tasks, alice, map[string]any{"title": "Two", "project": private.Id})
	cloudRecord(t, app, tasks, bob, map[string]any{"title": "Bob's task", "project": project.Id})
	cloudRecord(t, app, checks, alice, map[string]any{"task": first.Id, "label": "Existing"})
	cloudRecord(t, app, checks, bob, map[string]any{"task": first.Id, "label": "Bob's check"})
	cloudRecord(t, app, taskDetails, alice, map[string]any{"task": first.Id, "name": "Details"})
	cloudRecord(t, app, taskGroups, alice, map[string]any{"tasks": []string{first.Id, second.Id}, "name": "Group"})

	catalog := request(t, handler, "GET", cloudAdmin+"_collections", admin, nil)
	cloudResponse(t, catalog, 200, `"name":"task_details_via_task","collection":"task_details","multiple":false`)
	cloudResponse(t, catalog, 200, `"list":false,"view":true,"read":true`)
	path := cloudAdmin + "tasks.related"
	config := cloudmethods.Config{
		Trigger: cloudmethods.TriggerClient,
		Source:  `function handle() { return null; }`,
		Tables: map[string]cloudmethods.Grant{
			"tasks": {Read: true}, "projects": {Read: true}, "workspaces": {Read: true},
			"labels": {Read: true}, "task_checks": {Read: true, Insert: true},
			"task_details": {Read: true}, "task_groups": {Read: true},
		},
	}
	draft := cloudSaveDraft(t, handler, admin, path, "", config)
	projects.Fields.Add(&core.TextField{Name: "added_later"})
	if err := app.Save(projects); err != nil {
		t.Fatal(err)
	}
	trial := func(source string) *httptest.ResponseRecorder {
		t.Helper()
		return request(t, handler, "POST", path+"/test", admin, map[string]any{
			"revision": draft, "userId": alice.Id, "input": map[string]any{},
			"source": `function handle(input, ctx) { const tasks = ctx.db.from("tasks"); ` + source + " }",
		})
	}

	response := trial(`
		const query = tasks.select(["title"]).expand("project.workspace")
			.expand("labels", { fields: ["name"] })
			.expand("task_checks_via_task", { as: "checks", fields: ["label"] })
			.expand("task_groups_via_tasks", { fields: ["name"] })
			.expand("task_details_via_task", { fields: ["name"] });
		const page = query.order("title").limit(1);
		const first = page.execute();
		const second = page.cursor(first.nextCursor).execute();
		const single = query.eq("title", "One").single().execute().row;
		const narrow = tasks.select(["project"]).expand("project.workspace", { fields: ["name"] })
			.expand("project", { as: "parent", fields: ["name"] }).eq("title", "One").single().execute().row;
		return { first: first.rows[0], second: second.rows[0], single: single.project.workspace.name, narrow,
			hasMore: !!second.nextCursor, missing: query.eq("title", "Missing").maybeSingle().execute().row };
	`)
	for _, expected := range []string{
		`"title":"One"`, `"title":"Two"`, `"hasMore":false`, `"missing":null`, `"project":null`,
		`"checks":[{"label":"Existing"}]`, `"checks":[]`, `"labels":[{"name":"Last"},{"name":"First"}]`, `"labels":[]`,
		`"task_details_via_task":{"name":"Details"}`, `"task_details_via_task":null`,
		`"task_groups_via_tasks":[{"name":"Group"}]`, `"single":"Workspace"`, `"project":"` + project.Id + `"`,
		`"parent":{"name":"Visible","workspace":{"name":"Workspace"}}`, `"name":"Visible"`,
	} {
		cloudResponse(t, response, 200, expected)
	}
	if strings.Count(response.Body.String(), `"task_groups_via_tasks":[{"name":"Group"}]`) != 2 {
		t.Fatalf("expected reverse multiple relation for both pages: %s", response.Body.String())
	}
	for _, excluded := range []string{`"secret"`, `"added_later"`, `"Private"`, "Bob's"} {
		if strings.Contains(response.Body.String(), excluded) {
			t.Fatalf("related query exposed %q: %s", excluded, response.Body.String())
		}
	}
	for _, tc := range []struct{ source, path, message string }{
		{`return tasks.select().expand("project.missing").eq("title", "Missing").execute();`, "project.missing", "INVALID_INPUT"},
		{`return tasks.select().expand("project", {fields:["added_later"]}).execute();`, "project", "FORBIDDEN"},
		{`return tasks.select().expand("project", {as:"title"}).execute();`, "project", "冲突"},
		{`return tasks.select().expand("private_project").execute();`, "private_project", "FORBIDDEN"},
		{`return tasks.select().expand("project").expand("project").execute();`, "project", "只能配置一次"},
	} {
		response := trial(tc.source)
		cloudResponse(t, response, 200, `"relation":"`+tc.path+`"`)
		cloudResponse(t, response, 200, tc.message)
	}
	cloudResponse(t, trial(`return ctx.db.from("projects").select().execute();`), 200, "FORBIDDEN")
	cloudResponse(t, trial(`
		const page = tasks.select().expand("project").limit(1).execute();
		return tasks.select().expand("labels").limit(1).cursor(page.nextCursor).execute();
	`), 200, "查询游标无效")
	cloudResponse(t, trial(`
		const task = tasks.select(["id"]).eq("title", "One").single().execute().row;
		ctx.db.from("task_checks").insert({task: task.id, label: "New"}).execute();
		return tasks.select(["title"]).expand("task_checks_via_task", {fields:["label"]})
			.eq("id", task.id).single().execute().row;
	`), 200, `"label":"New"`)
	cloudCount(t, app, checks, 2)

	delete(config.Tables, "workspaces")
	draft = cloudSaveDraft(t, handler, admin, path, draft, config)
	response = trial(`return tasks.select().expand("project.workspace").execute();`)
	cloudResponse(t, response, 200, `"relation":"project.workspace"`)
	cloudResponse(t, response, 200, "FORBIDDEN")

	projects.ViewRule = nil
	public := ""
	projects.ListRule = &public
	if err := app.Save(projects); err != nil {
		t.Fatal(err)
	}
	cloudResponse(t, trial(`return tasks.select().expand("project").execute();`), 200, "查看规则已锁定")
}

func TestCloudMethodRelatedReadBudget(t *testing.T) {
	app, handler := testApp(t, "development")
	admin := cloudAdminToken(t, app)
	alice := user(t, app, "users")
	tasks, checks, _ := cloudCollections(t, app)
	public := ""
	tasks.ListRule = &public
	if err := app.Save(tasks); err != nil {
		t.Fatal(err)
	}
	task := cloudRecord(t, app, tasks, alice, map[string]any{"title": "One"})
	const largeChecks = 30
	for i := 0; i < largeChecks; i++ {
		cloudRecord(t, app, checks, alice, map[string]any{"task": task.Id, "label": strings.Repeat("x", 4500)})
	}
	path := cloudAdmin + "tasks.related-budget"
	draft := cloudSaveDraft(t, handler, admin, path, "", cloudmethods.Config{
		Trigger: cloudmethods.TriggerClient,
		Source: `function handle(input, ctx) {
			return ctx.db.from("tasks").select(["id"]).expand("task_checks_via_task", {fields:["label"]}).single().execute();
		}`,
		Tables: map[string]cloudmethods.Grant{"tasks": {Read: true}, "task_checks": {Read: true}},
	})
	run := func() *httptest.ResponseRecorder {
		return request(t, handler, "POST", path+"/test", admin, map[string]any{
			"revision": draft, "userId": alice.Id, "input": map[string]any{},
		})
	}
	cloudResponse(t, run(), 200, "BATCH_TOO_LARGE")
	for i := largeChecks; i < 500; i++ {
		cloudRecord(t, app, checks, alice, map[string]any{"task": task.Id, "label": "Check"})
	}
	result := run()
	cloudResponse(t, result, 200, `"relation":"task_checks_via_task"`)
	cloudResponse(t, result, 200, "BATCH_TOO_LARGE")
}

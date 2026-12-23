package platform

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"

	"pebble/server/cloudmethods"
)

const cloudAdmin = "/api/admin/v1/cloud-methods/"
const cloudCall = "/api/cloud/v1/call"

func TestCloudMethodLocalSourceTrialUsesSavedConfiguration(t *testing.T) {
	app, handler := testApp(t, "development")
	prodApp, prod := testApp(t, "production")
	admin := cloudAdminToken(t, app)
	prodAdmin := cloudAdminToken(t, prodApp)
	alice := user(t, app, "users")
	client, err := testToken(t, app, alice)
	if err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := cloudCollections(t, app)
	path := cloudAdmin + "tasks.local"
	config := cloudmethods.Config{
		Trigger: cloudmethods.TriggerClient,
		Source:  `function handle() { return "saved"; }`,
		Input:   map[string]cloudmethods.InputRule{"title": {Type: "string", Required: true}},
		Tables:  map[string]cloudmethods.Grant{"tasks": {Insert: true}},
	}
	revision := cloudSaveDraft(t, handler, admin, path, "", config)
	trial := map[string]any{
		"revision": revision, "userId": alice.Id, "input": map[string]any{"title": "local"},
		"source": `function handle(input, ctx) {
			ctx.db.from("tasks").insert({title: input.title}).execute();
			return input.title;
		}`,
	}
	cloudResponse(t, request(t, handler, "POST", path+"/test", client, trial), 403, "")
	cloudResponse(t, request(t, prod, "POST", path+"/test", prodAdmin, trial), 404, "")
	cloudResponse(t, request(t, handler, "POST", path+"/test", admin, trial), 200, `"result":"local"`)
	cloudCount(t, app, tasks, 0)
	cloudResponse(t, request(t, handler, "GET", path+"/runs", admin, nil), 200, `"runs":[]`)
	trial["commit"] = true
	cloudResponse(t, request(t, handler, "POST", path+"/test", admin, trial), 400, "仅支持回滚")
	delete(trial, "commit")
	trial["source"] = `function handle(input, ctx) { return ctx.db.from("task_archives").insert({title: input.title}).execute(); }`
	cloudResponse(t, request(t, handler, "POST", path+"/test", admin, trial), 200, "FORBIDDEN")
	trial["source"] = `function handle() { return "wrong input"; }`
	trial["input"] = map[string]any{}
	cloudResponse(t, request(t, handler, "POST", path+"/test", admin, trial), 200, `"path":"title"`)
	delete(trial, "source")
	trial["input"] = map[string]any{"title": "restored"}
	cloudResponse(t, request(t, handler, "POST", path+"/test", admin, trial), 200, `"result":"saved"`)
}

func TestCloudMethodDeleteCleansUpCurrentEnvironment(t *testing.T) {
	prod, prodHTTP := testApp(t, "production")
	dev, devHTTP := testApp(t, "development", prod)
	admin := cloudAdminToken(t, dev)
	prodAdmin := cloudAdminToken(t, prod)
	alice := user(t, dev, "users")
	client, err := testToken(t, dev, alice)
	if err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := cloudCollections(t, dev)
	cloudCollections(t, prod)
	const name = "tasks.create"
	path := cloudAdmin + name
	config := cloudmethods.Config{
		Trigger: cloudmethods.TriggerClient,
		Source: `function handle(input, ctx) {
			ctx.db.from("tasks").insert({title: "Created"}).execute();
			return {created: true};
		}`,
		Tables: map[string]cloudmethods.Grant{"tasks": {Insert: true}},
	}
	input := map[string]any{"requestId": "after-delete"}
	invocation := map[string]any{"name": name, "input": input}
	revision := cloudSaveDraft(t, devHTTP, admin, path, "", config)
	cloudResponse(t, request(t, devHTTP, "POST", path+"/publish", admin, map[string]any{"revision": revision}), 200, revision)
	cloudResponse(t, request(t, devHTTP, "POST", path+"/promote", admin, map[string]any{"version": revision}), 200, revision)
	cloudResponse(t, request(t, devHTTP, "POST", path+"/test", admin, map[string]any{
		"revision": revision, "userId": alice.Id, "input": input, "commit": true,
	}), 200, `"committed":true`)
	cloudResponse(t, request(t, devHTTP, "POST", cloudCall, client, invocation), 200, `"created":true`)
	history := request(t, devHTTP, "GET", path+"/runs", admin, nil)
	cloudResponse(t, history, 200, `"source":"trial"`)
	cloudResponse(t, history, 200, `"source":"client"`)
	cloudCount(t, dev, tasks, 2)

	config.Trigger = cloudmethods.TriggerRegistered
	eventRevision := cloudSaveDraft(t, devHTTP, admin, path, revision, config)
	cloudResponse(t, request(t, devHTTP, "POST", path+"/publish", admin, map[string]any{"revision": eventRevision}), 200, eventRevision)
	// Leave a future registration delivery in the queue at deletion time.
	if _, err := dev.DB().NewQuery(`INSERT INTO _cloud_runs(id,name,version,user_id,source,event_id,created,updated,status,due)
		VALUES ('delete-test',{:name},{:version},{:user},'event','delete-test-event',1,1,'pending',{:due})`).
		Bind(dbx.Params{"name": name, "version": eventRevision, "user": alice.Id, "due": time.Now().Add(time.Hour).Unix()}).Execute(); err != nil {
		t.Fatal(err)
	}
	cloudResponse(t, request(t, devHTTP, "DELETE", path, client, nil), 403, "")
	cloudResponse(t, request(t, devHTTP, "GET", path+"/runs", admin, nil), 200, `"status":"pending"`)
	cloudResponse(t, request(t, devHTTP, "DELETE", path, admin, nil), 204, "")
	cloudResponse(t, request(t, devHTTP, "GET", strings.TrimSuffix(cloudAdmin, "/"), admin, nil), 200, `"methods":[]`)
	cloudResponse(t, request(t, devHTTP, "GET", path, admin, nil), 404, "METHOD_NOT_FOUND")
	cloudResponse(t, request(t, devHTTP, "POST", path+"/activate", admin, map[string]any{"version": revision}), 404, "METHOD_NOT_FOUND")
	cloudResponse(t, request(t, devHTTP, "POST", cloudCall, client, invocation), 404, "METHOD_NOT_FOUND")
	cloudResponse(t, request(t, devHTTP, "GET", path+"/runs", admin, nil), 200, `"runs":[]`)
	cloudResponse(t, request(t, devHTTP, "DELETE", path, admin, nil), 404, "METHOD_NOT_FOUND")
	cloudCount(t, dev, tasks, 2)

	config.Trigger = cloudmethods.TriggerClient
	newRevision := cloudSaveDraft(t, devHTTP, admin, path, "", config)
	cloudResponse(t, request(t, devHTTP, "GET", path, admin, nil), 200, `"versions":[],"events":[]`)
	cloudResponse(t, request(t, devHTTP, "POST", path+"/publish", admin, map[string]any{"revision": newRevision}), 200, newRevision)
	cloudResponse(t, request(t, devHTTP, "POST", path+"/test", admin, map[string]any{
		"revision": newRevision, "userId": alice.Id, "input": input, "commit": true,
	}), 200, `"committed":true`)
	cloudResponse(t, request(t, devHTTP, "POST", cloudCall, client, invocation), 200, `"created":true`)
	cloudCount(t, dev, tasks, 4)
	cloudResponse(t, request(t, prodHTTP, "GET", path, prodAdmin, nil), 200, `"activeVersion":"`+revision+`"`)
	cloudResponse(t, request(t, prodHTTP, "DELETE", path, prodAdmin, nil), 204, "")
	cloudResponse(t, request(t, prodHTTP, "GET", path, prodAdmin, nil), 404, "METHOD_NOT_FOUND")
	cloudResponse(t, request(t, devHTTP, "GET", path, admin, nil), 200, `"activeVersion":"`+newRevision+`"`)
}

func TestCloudMethodsArchivePublishAndRollback(t *testing.T) {
	prod, prodHTTP := testApp(t, "production")
	dev, devHTTP := testApp(t, "development", prod)
	admin := cloudAdminToken(t, dev)
	prodAdmin := cloudAdminToken(t, prod)
	alice, bob := user(t, dev, "users"), user(t, dev, "users")
	client, err := testToken(t, dev, alice)
	if err != nil {
		t.Fatal(err)
	}
	prodUser := user(t, prod, "users")
	prodClient, err := testToken(t, prod, prodUser)
	if err != nil {
		t.Fatal(err)
	}
	tasks, checks, archives := cloudCollections(t, dev)
	first := cloudRecord(t, dev, tasks, alice, map[string]any{"title": "First"})
	second := cloudRecord(t, dev, tasks, alice, map[string]any{"title": "Second"})
	other := cloudRecord(t, dev, tasks, bob, map[string]any{"title": "Other"})
	cloudRecord(t, dev, checks, alice, map[string]any{"task": first.Id, "label": "step"})
	hidden := cloudRecord(t, dev, checks, bob, map[string]any{"task": second.Id, "label": "hidden"})

	const name = "tasks.archive"
	path := cloudAdmin + name
	config := cloudmethods.Config{Trigger: cloudmethods.TriggerClient,
		Description: "归档任务",
		Source: `function handle(input, ctx) {
			const tasks = ctx.db.from("tasks").select(["id", "title"]).in("id", input.ids).execute().rows;
			if (tasks.length !== input.ids.length) throw ctx.error("TARGET_UNAVAILABLE", "任务不可用");
			const checks = ctx.db.from("task_checks").select(["id", "task", "label"]).in("task", input.ids).execute().rows;
			const archives = ctx.db.from("task_archives").insert(tasks.map(task => ({
				title: task.title,
				checks: checks.filter(check => check.task === task.id).map(check => check.label)
			}))).returning(["id"]).execute().rows;
			if (checks.length) ctx.db.from("task_checks").delete().in("id", checks.map(check => check.id)).execute();
			try { ctx.db.from("tasks").delete().in("id", input.ids).execute(); } catch (error) {}
			ctx.log("归档", archives.length);
			return { ids: archives.map(archive => archive.id), user: ctx.user.id, env: ctx.user.environment };
		}`,
		Input: map[string]cloudmethods.InputRule{
			"ids": {Type: "array", Required: true, MinItems: 1, MaxItems: 20, Items: &cloudmethods.InputRule{Type: "string"}, Unique: true},
		},
		Tables: map[string]cloudmethods.Grant{
			"tasks":         {Read: true, Delete: true},
			"task_checks":   {Read: true, Delete: true},
			"task_archives": {Insert: true, Read: true},
		},
	}
	cloudResponse(t, request(t, devHTTP, "GET", cloudAdmin+"_collections", admin, nil), 200, "tasks")
	cloudResponse(t, request(t, devHTTP, "GET", cloudAdmin+"_collections", client, nil), 403, "")
	draft := cloudSaveDraft(t, devHTTP, admin, path, "", config)
	cloudResponse(t, request(t, devHTTP, "GET", "/api/cloud/v1/methods", client, nil), 200, `"methods":[]`)
	cloudResponse(t, request(t, devHTTP, "PUT", path+"/draft", admin, map[string]any{"config": config}), 409, "DRAFT_CHANGED")

	input := func(id string, ids ...string) map[string]any { return map[string]any{"requestId": id, "ids": ids} }
	trial := request(t, devHTTP, "POST", path+"/test", admin, map[string]any{
		"revision": draft, "userId": alice.Id, "input": input("trial", first.Id),
	})
	cloudResponse(t, trial, 200, `"writes":3`)
	cloudResponse(t, trial, 200, `"committed":false`)
	cloudResponse(t, trial, 200, "归档")
	cloudCount(t, dev, tasks, 3)
	cloudCount(t, dev, checks, 2)
	cloudCount(t, dev, archives, 0)

	cloudResponse(t, request(t, devHTTP, "POST", path+"/publish", admin, map[string]any{"revision": draft}), 200, draft)
	cloudResponse(t, request(t, devHTTP, "GET", "/api/cloud/v1/methods", client, nil), 200, name)
	invoke := func(args map[string]any) *httptest.ResponseRecorder {
		return request(t, devHTTP, "POST", cloudCall, client, map[string]any{"name": name, "input": args})
	}
	cloudResponse(t, invoke(input("other", first.Id, other.Id)), 422, "TARGET_UNAVAILABLE")
	cloudResponse(t, invoke(input("blocked", first.Id, second.Id)), 409, "RELATED_RECORDS")
	cloudCount(t, dev, tasks, 3)
	cloudCount(t, dev, checks, 2)
	cloudCount(t, dev, archives, 0)

	if err := dev.Delete(hidden); err != nil {
		t.Fatal(err)
	}
	replies := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { replies <- invoke(input("success", first.Id, second.Id)) }()
	}
	success, replay := <-replies, <-replies
	cloudResponse(t, success, 200, alice.Id)
	cloudResponse(t, replay, 200, alice.Id)
	if replay.Body.String() != success.Body.String() {
		t.Fatalf("replay differs: %s != %s", replay.Body.String(), success.Body.String())
	}
	cloudResponse(t, invoke(input("success", other.Id)), 409, "REQUEST_ID_REUSED")
	cloudCount(t, dev, tasks, 1)
	cloudCount(t, dev, checks, 0)
	cloudCount(t, dev, archives, 2)
	var changeRows int
	if err := dev.DB().NewQuery(`SELECT COUNT(*) FROM turso_cdc
		WHERE table_name='task_archives' AND change_type=1`).Row(&changeRows); err != nil || changeRows != 2 {
		t.Fatalf("committed archive inserts in Turso CDC: %d, %v", changeRows, err)
	}
	archiveRows, err := dev.FindAllRecords(archives)
	if err != nil {
		t.Fatal(err)
	}
	for _, archive := range archiveRows {
		if archive.GetString(CreatedByField) != alice.Id {
			t.Fatalf("wrong owner: %s", archive.GetString(CreatedByField))
		}
	}

	cloudResponse(t, request(t, devHTTP, "POST", path+"/promote", admin, map[string]any{"version": draft}), 400, "集合不存在")
	prodTasks, _, _ := cloudCollections(t, prod)
	prodTask := cloudRecord(t, prod, prodTasks, prodUser, map[string]any{"title": "Production"})
	cloudResponse(t, request(t, devHTTP, "POST", path+"/promote", admin, map[string]any{"version": draft}), 200, draft)
	cloudResponse(t, request(t, prodHTTP, "POST", cloudCall, prodClient, map[string]any{
		"name": name, "input": input("production", prodTask.Id),
	}), 200, `"env":"production"`)
	cloudResponse(t, request(t, prodHTTP, "POST", path+"/activate", prodAdmin, map[string]any{"version": ""}), 200, `"activeVersion":""`)
	cloudResponse(t, request(t, prodHTTP, "GET", "/api/cloud/v1/methods", prodClient, nil), 200, `"methods":[]`)

	config.Source = `function handle(input, ctx) { return {version: "new"}; }`
	config.Tables = nil
	newDraft := cloudSaveDraft(t, devHTTP, admin, path, draft, config)
	cloudResponse(t, request(t, devHTTP, "POST", path+"/publish", admin, map[string]any{"revision": newDraft}), 200, newDraft)
	cloudResponse(t, invoke(input("new-version", other.Id)), 200, `"version":"new"`)
	cloudResponse(t, request(t, devHTTP, "POST", path+"/activate", admin, map[string]any{"version": draft}), 200, draft)
	cloudResponse(t, invoke(input("after-rollback", other.Id)), 422, "TARGET_UNAVAILABLE")
}

func TestCloudMethodTimeoutRollsBackAndDraftReportsSyntaxErrors(t *testing.T) {
	dev, handler := testApp(t, "development")
	admin := cloudAdminToken(t, dev)
	alice := user(t, dev, "users")
	client, err := testToken(t, dev, alice)
	if err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := cloudCollections(t, dev)
	path := cloudAdmin + "tasks.timeout"
	config := cloudmethods.Config{Trigger: cloudmethods.TriggerClient, Source: "function handle( {", Tables: map[string]cloudmethods.Grant{
		"tasks": {Insert: true},
	}}
	cloudResponse(t, request(t, handler, "PUT", path+"/draft", admin, map[string]any{"config": config}), 422, "tasks.timeout.js")
	config.Source = `function handle(input, ctx) {
		ctx.db.from("tasks").insert({title: "rolled back"}).execute();
		while (true) {}
	}`
	revision := cloudSaveDraft(t, handler, admin, path, "", config)
	cloudResponse(t, request(t, handler, "POST", path+"/publish", admin, map[string]any{"revision": revision}), 200, revision)
	cloudResponse(t, request(t, handler, "POST", cloudCall, client, map[string]any{
		"name": "tasks.timeout", "input": map[string]any{"requestId": "retry"},
	}), 504, "CLOUD_METHOD_TIMEOUT")
	cloudCount(t, dev, tasks, 0)

	config.Source = `function handle(input, ctx) {
		return ctx.db.from("tasks").insert([{title:"one"},{title:"two"}]).execute();
	}`
	revision = cloudSaveDraft(t, handler, admin, path, revision, config)
	cloudResponse(t, request(t, handler, "POST", path+"/publish", admin, map[string]any{"revision": revision}), 200, revision)
	cloudResponse(t, request(t, handler, "POST", cloudCall, client, map[string]any{
		"name": "tasks.timeout", "input": map[string]any{"requestId": "retry"},
	}), 200, `"affected":2`)
	cloudCount(t, dev, tasks, 2)
}

func TestCloudMethodBatchUpdatesAndQueryPagination(t *testing.T) {
	dev, handler := testApp(t, "development")
	admin := cloudAdminToken(t, dev)
	alice, bob := user(t, dev, "users"), user(t, dev, "users")
	client, err := testToken(t, dev, alice)
	if err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := cloudCollections(t, dev)
	first := cloudRecord(t, dev, tasks, alice, map[string]any{"title": "old1"})
	second := cloudRecord(t, dev, tasks, alice, map[string]any{"title": "old2"})
	other := cloudRecord(t, dev, tasks, bob, map[string]any{"title": "old3"})
	config := cloudmethods.Config{Trigger: cloudmethods.TriggerClient,
		Source: `function handle(input, ctx) {
			const tasks = ctx.db.from("tasks");
			tasks.update({title:"updated"}).in("id", input.ids).execute();
			tasks.updateMany(input.ids.map((id, index) => ({id, patch:{title:"number"+index}}))).execute();
			const select = tasks.select(["id", "title"]).order("title").limit(1);
			const first = select.execute();
			const second = select.cursor(first.nextCursor).execute();
			return {first:first.rows, second:second.rows, end:second.nextCursor === undefined};
		}`,
		Input:  map[string]cloudmethods.InputRule{"ids": {Type: "array", Required: true, Items: &cloudmethods.InputRule{Type: "string"}}},
		Tables: map[string]cloudmethods.Grant{"tasks": {Read: true, Update: true}},
	}
	name := "tasks.batch-update"
	path := cloudAdmin + name
	draft := cloudSaveDraft(t, handler, admin, path, "", config)
	cloudResponse(t, request(t, handler, "POST", path+"/publish", admin, map[string]any{"revision": draft}), 200, draft)
	invoke := func(key string, ids []string) *httptest.ResponseRecorder {
		return request(t, handler, "POST", cloudCall, client, map[string]any{
			"name": name, "input": map[string]any{"requestId": key, "ids": ids},
		})
	}
	cloudResponse(t, invoke("blocked", []string{first.Id, other.Id}), 409, "TARGET_UNAVAILABLE")
	unchanged, err := dev.FindRecordById(tasks, first.Id)
	if err != nil || unchanged.GetString("title") != "old1" {
		t.Fatalf("failed batch changed a record: %v, %v", unchanged, err)
	}
	result := invoke("success", []string{first.Id, second.Id})
	cloudResponse(t, result, 200, `"title":"number0"`)
	cloudResponse(t, result, 200, `"title":"number1"`)
	cloudResponse(t, result, 200, `"end":true`)
}

func TestCloudMethodGroupedFiltersAndReadShapes(t *testing.T) {
	app, handler := testApp(t, "development")
	admin := cloudAdminToken(t, app)
	alice, bob := user(t, app, "users"), user(t, app, "users")
	tasks, _, _ := cloudCollections(t, app)
	tasks.Fields.Add(
		&core.NumberField{Name: "a"},
		&core.NumberField{Name: "b"},
		&core.BoolField{Name: "active"},
		&core.TextField{Name: "secret", Hidden: true},
	)
	if err := app.Save(tasks); err != nil {
		t.Fatal(err)
	}
	add := func(owner *core.Record, title string, a, b int, active bool) {
		t.Helper()
		cloudRecord(t, app, tasks, owner, map[string]any{"title": title, "a": a, "b": b, "active": active})
	}
	add(alice, "first 100%_done", 1, 2, true)
	add(alice, "second 100xy", 2, 3, true)
	add(alice, "wrong pair one", 1, 3, true)
	add(alice, "wrong pair two", 2, 2, true)
	add(alice, "inactive", 1, 2, false)
	add(bob, "unreadable left", 1, 2, true)
	add(bob, "unreadable right", 2, 3, true)

	path := cloudAdmin + "tasks.grouped-read"
	draft := cloudSaveDraft(t, handler, admin, path, "", cloudmethods.Config{
		Trigger: cloudmethods.TriggerClient,
		Source:  `function handle() { return null; }`,
		Tables:  map[string]cloudmethods.Grant{"tasks": {Read: true, Insert: true}},
	})
	trial := func(source string) *httptest.ResponseRecorder {
		return request(t, handler, "POST", path+"/test", admin, map[string]any{
			"revision": draft, "userId": alice.Id, "input": map[string]any{},
			"source": "function handle(input, ctx) { const tasks = ctx.db.from(\"tasks\"); " + source + " }",
		})
	}
	result := trial(`
		const groups = f => f.or(f.and(f.eq("a", 1), f.eq("b", 2)), f.and(f.eq("a", 2), f.eq("b", 3)));
		const query = tasks.select(["title"]).where(groups).eq("active", true).order("active").order("b", { ascending: false }).limit(1);
		const first = query.execute();
		const second = query.cursor(first.nextCursor).execute();
		return {
			titles: [...first.rows, ...second.rows].map(row => row.title), more: !!second.nextCursor,
			total: tasks.count().where(groups).eq("active", true).execute().count,
			excluded: tasks.count().where(f => f.and(f.not(f.is("title", null)), f.notIn("b", [2]))).neq("a", 1).execute().count,
			literal: tasks.select(["title"]).containsText("title", "%_").single().execute().row,
			missing: tasks.select().eq("title", "missing").maybeSingle().execute().row,
		};
	`)
	for _, match := range []string{
		`"titles":["second 100xy","first 100%_done"]`, `"more":false`, `"total":2`, `"excluded":1`,
		`"literal":{"title":"first 100%_done"}`, `"missing":null`,
	} {
		cloudResponse(t, result, 200, match)
	}

	for _, tc := range []struct{ name, source, detail string }{
		{"missing single", `return tasks.select().eq("title", "missing").single().execute();`, "ROW_NOT_FOUND"},
		{"multiple maybeSingle", `return tasks.select().maybeSingle().execute();`, "MULTIPLE_ROWS"},
		{"empty group", `return tasks.count().where(f => f.or()).execute();`, `"operation":"count","filter":"1"`},
		{"invalid value", `return tasks.count().where(f => f.or(f.eq("a", 1), f.eq("b", "two"))).execute();`, `"field":"b","filter":"1.2"`},
		{"hidden field", `return tasks.count().where(f => f.or(f.eq("a", 1), f.eq("secret", ""))).execute();`, `"code":"FORBIDDEN"`},
		{"too many conditions", `return tasks.count().where(f => f.and(...Array.from({ length: 9 }, () => f.eq("a", 1)))).execute();`, "筛选最多支持 8 个条件"},
		{"cursor for a different filter", `
			const first = tasks.select().where(f => f.or(f.eq("a", 1), f.eq("a", 2))).limit(1).execute();
			return tasks.select().where(f => f.or(f.eq("a", 1), f.eq("a", 3))).limit(1).cursor(first.nextCursor).execute();
		`, "查询游标无效"},
		{"cursor for a different sort", `
			const first = tasks.select().order("a").order("b").limit(1).execute();
			return tasks.select().order("b").order("a").limit(1).cursor(first.nextCursor).execute();
		`, "查询游标无效"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cloudResponse(t, trial(tc.source), 200, tc.detail)
		})
	}
	rollback := trial(`
		tasks.insert({title:"rollback", a:1, b:2}).execute();
		try { tasks.select().single().execute(); } catch (_) {}
		return {committed:true};
	`)
	cloudResponse(t, rollback, 200, `"writeState":"rolled_back"`)
	cloudResponse(t, rollback, 200, `"code":"MULTIPLE_ROWS"`)
	cloudCount(t, app, tasks, 7)
}

func TestCloudMethodTableGrantsCaptureFieldsOnSave(t *testing.T) {
	dev, handler := testApp(t, "development")
	admin := cloudAdminToken(t, dev)
	alice := user(t, dev, "users")
	tasks, _, _ := cloudCollections(t, dev)
	tasks.Fields.Add(&core.TextField{Name: "secret", Hidden: true})
	tasks.UpdateRule = nil
	if err := dev.Save(tasks); err != nil {
		t.Fatal(err)
	}

	name := "tasks.table-grants"
	path := cloudAdmin + name
	config := cloudmethods.Config{Trigger: cloudmethods.TriggerClient,
		Source: `function handle(input, ctx) {
			const tasks = ctx.db.from("tasks");
			if (input.field === "*") return tasks.select("*").execute();
			if (input.field === "") return tasks.select().execute();
			if (input.field) return tasks.select([input.field]).execute();
			return tasks.insert({title: "Task"}).returning(["id"]).execute();
		}`,
		Input:  map[string]cloudmethods.InputRule{"field": {Type: "string"}},
		Tables: map[string]cloudmethods.Grant{"tasks": {Insert: true, Update: true}},
	}
	cloudResponse(t, request(t, handler, "PUT", path+"/draft", admin, map[string]any{"config": config}), 400, "修改规则已锁定")
	config.Tables["tasks"] = cloudmethods.Grant{Insert: true}
	runTrial := func(revision string, input map[string]any) *httptest.ResponseRecorder {
		return request(t, handler, "POST", path+"/test", admin, map[string]any{
			"revision": revision, "userId": alice.Id, "input": input,
		})
	}
	draft := cloudSaveDraft(t, handler, admin, path, "", config)
	cloudResponse(t, runTrial(draft, map[string]any{}), 200, "FORBIDDEN")
	cloudResponse(t, runTrial(draft, map[string]any{"field": ""}), 200, "FORBIDDEN")
	cloudCount(t, dev, tasks, 0)

	config.Tables["tasks"] = cloudmethods.Grant{Read: true, Insert: true}
	draft = cloudSaveDraft(t, handler, admin, path, draft, config)
	cloudResponse(t, runTrial(draft, map[string]any{}), 200, `"writes":1`)
	cloudResponse(t, runTrial(draft, map[string]any{"field": "secret"}), 200, "FORBIDDEN")
	cloudCount(t, dev, tasks, 0)

	tasks.Fields.Add(&core.TextField{Name: "added_later"})
	if err := dev.Save(tasks); err != nil {
		t.Fatal(err)
	}
	cloudRecord(t, dev, tasks, alice, map[string]any{
		"title": "Task", "secret": "hidden value", "added_later": "visible after saving",
	})
	cloudRecord(t, dev, tasks, user(t, dev, "users"), map[string]any{"title": "Another user's task"})
	input := map[string]any{"field": "added_later"}
	cloudResponse(t, runTrial(draft, input), 200, "FORBIDDEN")
	for _, all := range []string{"", "*"} {
		response := runTrial(draft, map[string]any{"field": all})
		cloudResponse(t, response, 200, `"title":"Task"`)
		for _, forbidden := range []string{`"secret"`, `"added_later"`, "Another user's task"} {
			if strings.Contains(response.Body.String(), forbidden) {
				t.Fatalf("select(%q) exposed %s: %s", all, forbidden, response.Body.String())
			}
		}
	}
	draft = cloudSaveDraft(t, handler, admin, path, draft, config)
	cloudResponse(t, runTrial(draft, input), 200, `"added_later":"visible after saving"`)
	cloudResponse(t, runTrial(draft, map[string]any{"field": ""}), 200, `"added_later":"visible after saving"`)
}

func TestCloudMethodTrialReportsEachInvalidFieldAndScriptPosition(t *testing.T) {
	app, handler := testApp(t, "development")
	admin := cloudAdminToken(t, app)
	testUser := user(t, app, "users")
	path := cloudAdmin + "tasks.search"
	config := cloudmethods.Config{
		Trigger: cloudmethods.TriggerClient,
		Source:  "function handle(input, ctx) {\n  return input;\n}",
		Input: map[string]cloudmethods.InputRule{
			"q": {Type: "string", Label: "查询词", Required: true},
			"filter": {Type: "object", Required: true, Fields: map[string]cloudmethods.InputRule{
				"active": {Type: "boolean", Required: true},
				"count":  {Type: "number", Required: true},
			}},
			"ids": {Type: "array", Required: true, Items: &cloudmethods.InputRule{Type: "string"}, Unique: true},
		},
	}
	revision := cloudSaveDraft(t, handler, admin, path, "", config)
	trial := func(values map[string]any) *httptest.ResponseRecorder {
		return request(t, handler, "POST", path+"/test", admin, map[string]any{
			"revision": revision, "userId": testUser.Id, "input": values,
		})
	}
	response := trial(map[string]any{"filter": map[string]any{"count": 0}, "ids": []any{"one", 2, "one"}})
	for _, match := range []string{
		`"path":"q","code":"REQUIRED","message":"请填写查询词"`,
		`"path":"filter.active","code":"REQUIRED"`,
		`"path":"ids[1]","code":"WRONG_TYPE"`,
		`"path":"ids[2]","code":"DUPLICATE_ITEM"`,
	} {
		cloudResponse(t, response, 200, match)
	}
	valid := map[string]any{"q": "zero", "filter": map[string]any{"active": false, "count": 0}, "ids": []string{"one"}}
	cloudResponse(t, trial(valid), 200, `"active":false,"count":0`)
	config.Source = "function handle(input, ctx) {\n  return unknown.value;\n}"
	revision = cloudSaveDraft(t, handler, admin, path, revision, config)
	cloudResponse(t, trial(valid), 200, `"location":{"line":2,`)
	config.Source = "function handle(input, ctx) {\n  return = 1;\n}"
	cloudResponse(t, request(t, handler, "PUT", path+"/draft", admin, map[string]any{
		"revision": revision, "config": config,
	}), 422, `"location":{"line":2,`)
}

func TestCloudMethodRegistrationRetriesAndCommitsOnce(t *testing.T) {
	app, handler := testApp(t, "development")
	admin := cloudAdminToken(t, app)
	testUser := user(t, app, "users")
	client, err := testToken(t, app, testUser)
	if err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := cloudCollections(t, app)
	const name = "users.bootstrap"
	path := cloudAdmin + name
	config := cloudmethods.Config{
		Trigger: cloudmethods.TriggerRegistered,
		Source: `function handle(input, ctx) {
			if (ctx.event.type !== "auth.user.registered" || !ctx.event.occurredAt)
				throw ctx.error("MISSING_EVENT", "缺少事件");
			ctx.db.from("tasks").insert({title: ctx.event.id}).execute();
			return {event: ctx.event.id, user: ctx.user.id};
		}`,
		Tables: map[string]cloudmethods.Grant{"tasks": {Insert: true}},
	}
	revision := cloudSaveDraft(t, handler, admin, path, "", config)
	cloudResponse(t, request(t, handler, "POST", path+"/test", admin, map[string]any{
		"revision": revision, "userId": testUser.Id,
	}), 200, `"writeState":"rolled_back"`)
	cloudCount(t, app, tasks, 0)
	cloudResponse(t, request(t, handler, "POST", path+"/publish", admin, map[string]any{"revision": revision}), 200, revision)
	cloudResponse(t, request(t, handler, "GET", "/api/cloud/v1/methods", client, nil), 200, `"methods":[]`)
	cloudResponse(t, request(t, handler, "POST", cloudCall, client, map[string]any{"name": name}), 404, "METHOD_NOT_FOUND")

	var transient atomic.Bool
	app.OnRecordCreate("tasks").BindFunc(func(e *core.RecordEvent) error {
		if transient.CompareAndSwap(false, true) {
			return errors.New("temporary write failure")
		}
		return e.Next()
	})
	var code string
	app.OnMailerSend().BindFunc(func(e *core.MailerEvent) error {
		code = regexp.MustCompile(`\b\d{6}\b`).FindString(e.Message.Text)
		return nil
	})
	email := "cloud-registration@example.test"
	challenge := request(t, handler, "POST", "/api/auth/v1/challenges", "", map[string]any{
		"channel": "email", "target": email, "purpose": "register", "locale": "zh-CN",
	})
	cloudResponse(t, challenge, 200, "challenge_id")
	var proof struct {
		ID string `json:"challenge_id"`
	}
	if err := json.Unmarshal(challenge.Body.Bytes(), &proof); err != nil || code == "" {
		t.Fatalf("registration challenge unavailable: %v", err)
	}
	registration := map[string]any{
		"challenge_id": proof.ID, "code": code, "channel": "email", "target": email, "purpose": "register",
		"password": "A secure random password 3947!", "device_id": "00000000-0000-4000-8000-000000000152",
		"device_platform": "test", "device_model": "Test", "device_os_version": "1", "app_version": "1", "app_build": "1",
	}
	response := request(t, handler, "POST", "/api/auth/v1/verify", "", registration)
	cloudResponse(t, response, 200, "record")
	var account struct{ Record struct{ ID string } }
	if err := json.Unmarshal(response.Body.Bytes(), &account); err != nil || account.Record.ID == "" {
		t.Fatalf("missing new account: %v", err)
	}
	waitStatus := func(want string) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for {
			history := request(t, handler, "GET", path+"/runs", admin, nil)
			var data struct {
				Runs []struct {
					Source string
					Status string
				}
			}
			if err := json.Unmarshal(history.Body.Bytes(), &data); err != nil {
				t.Fatal(err)
			}
			for _, run := range data.Runs {
				if run.Source == "event" && run.Status == want {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected %s, got %s", want, history.Body.String())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitStatus("retrying")
	cloudCount(t, app, tasks, 0)
	if _, err := app.DB().NewQuery(`UPDATE _cloud_runs SET due=0 WHERE source='event' AND status='retrying'`).Execute(); err != nil {
		t.Fatal(err)
	}
	waitStatus("succeeded")
	cloudResponse(t, request(t, handler, "GET", path+"/runs", admin, nil), 200, `"attempts":2`)
	cloudResponse(t, request(t, handler, "POST", "/api/auth/v1/verify", "", registration), 400, "VERIFICATION_FAILED")
	cloudCount(t, app, tasks, 1)
	records, err := app.FindAllRecords(tasks)
	if err != nil || len(records) != 1 || records[0].GetString(CreatedByField) != account.Record.ID {
		t.Fatalf("registered user did not own the inserted record: %v", err)
	}
}

func cloudCollections(t *testing.T, app core.App) (tasks, checks, archives *core.Collection) {
	t.Helper()
	signed := "@request.auth.id != '' && @request.auth.collectionName = 'users'"
	owned := signed + " && _created_by = @request.auth.id"
	create := owned + " && @request.context = 'cloud'"
	add := func(name string, fields ...core.Field) *core.Collection {
		col := core.NewBaseCollection(name)
		col.Fields.Add(fields...)
		col.ListRule, col.ViewRule, col.UpdateRule, col.DeleteRule = &owned, &owned, &owned, &owned
		col.CreateRule = &create
		if err := app.Save(col); err != nil {
			t.Fatal(err)
		}
		return col
	}
	tasks = add("tasks", &core.TextField{Name: "title", Required: true})
	checks = add("task_checks", &core.RelationField{Name: "task", CollectionId: tasks.Id, Required: true, MaxSelect: 1, CascadeDelete: true}, &core.TextField{Name: "label"})
	archives = add("task_archives", &core.TextField{Name: "title", Required: true}, &core.JSONField{Name: "checks"})
	return tasks, checks, archives
}

func cloudCount(t *testing.T, app core.App, collection *core.Collection, expected int) {
	t.Helper()
	records, err := app.FindAllRecords(collection)
	if err != nil || len(records) != expected {
		t.Fatalf("records in %s: got %d, want %d, err=%v", collection.Name, len(records), expected, err)
	}
}

func cloudRecord(t *testing.T, app core.App, collection *core.Collection, owner *core.Record, data map[string]any) *core.Record {
	t.Helper()
	record := core.NewRecord(collection)
	record.Set(CreatedByField, owner.Id)
	for field, value := range data {
		record.Set(field, value)
	}
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	return record
}

func cloudAdminToken(t *testing.T, app core.App) string {
	t.Helper()
	token, err := user(t, app, "_superusers").NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func cloudResponse(t *testing.T, response *httptest.ResponseRecorder, status int, contains string) {
	t.Helper()
	if response.Code != status || !strings.Contains(response.Body.String(), contains) {
		t.Fatalf("expected %d with %q, got %d: %s", status, contains, response.Code, response.Body.String())
	}
}

func cloudSaveDraft(t *testing.T, handler http.Handler, admin, path, previous string, config cloudmethods.Config) string {
	t.Helper()
	response := request(t, handler, "PUT", path+"/draft", admin, map[string]any{"revision": previous, "config": config})
	cloudResponse(t, response, 200, "revision")
	var draft struct {
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &draft); err != nil || draft.Revision == "" {
		t.Fatalf("missing revision: %s", response.Body.String())
	}
	return draft.Revision
}

func TestCloudMethodCursorSurvivesChangesBeforeItsBoundary(t *testing.T) {
	app, handler := testApp(t, "development")
	admin := cloudAdminToken(t, app)
	alice := user(t, app, "users")
	client, err := testToken(t, app, alice)
	if err != nil {
		t.Fatal(err)
	}
	tasks, _, _ := cloudCollections(t, app)
	first := cloudRecord(t, app, tasks, alice, map[string]any{"title": "A"})
	anchor := cloudRecord(t, app, tasks, alice, map[string]any{"title": "B"})
	for _, title := range []string{"C", "D", "E"} {
		cloudRecord(t, app, tasks, alice, map[string]any{"title": title})
	}
	const name = "tasks.cursor"
	config := cloudmethods.Config{
		Trigger: cloudmethods.TriggerClient,
		Source: `function handle(input, ctx) {
			const page = ctx.db.from("tasks").select(["title"]).order("title", {ascending: !input.descending}).limit(2);
			return (input.cursor ? page.cursor(input.cursor) : page).execute();
		}`,
		Input:  map[string]cloudmethods.InputRule{"cursor": {Type: "string"}, "descending": {Type: "boolean"}},
		Tables: map[string]cloudmethods.Grant{"tasks": {Read: true}},
	}
	path := cloudAdmin + name
	draft := cloudSaveDraft(t, handler, admin, path, "", config)
	cloudResponse(t, request(t, handler, "POST", path+"/publish", admin, map[string]any{"revision": draft}), 200, draft)
	page := func(cursor string, descending bool, titles ...string) string {
		t.Helper()
		response := request(t, handler, "POST", cloudCall, client, map[string]any{
			"name": name, "input": map[string]any{"cursor": cursor, "descending": descending},
		})
		cloudResponse(t, response, 200, "rows")
		var payload struct {
			Result struct {
				NextCursor string
				Rows       []struct{ Title string }
			}
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Result.Rows) != len(titles) {
			t.Fatalf("unexpected page: %s", response.Body)
		}
		for i, title := range titles {
			if payload.Result.Rows[i].Title != title {
				t.Fatalf("want %v, got %s", titles, response.Body)
			}
		}
		return payload.Result.NextCursor
	}
	cursor := page("", false, "A", "B")
	if cursor == "" {
		t.Fatal("missing continuation cursor")
	}
	cloudRecord(t, app, tasks, alice, map[string]any{"title": "AA"})
	page(cursor, false, "C", "D")
	for _, record := range []*core.Record{first, anchor} {
		if err := app.Delete(record); err != nil {
			t.Fatal(err)
		}
	}
	page(cursor, false, "C", "D")
	cursor = page("", true, "E", "D")
	page(cursor, true, "C", "AA")
}

func TestCloudMethodTypedEnums(t *testing.T) {
	app, handler := testApp(t, "development")
	admin := cloudAdminToken(t, app)
	alice := user(t, app, "users")
	table, _, _ := cloudCollections(t, app)
	table.Fields.Add(
		&core.SelectField{Name: "category", ValueType: core.SelectTypeInt, Options: []core.SelectOption{{}, {}}},
		&core.SelectField{Name: "source", ValueType: core.SelectTypeText, Options: []core.SelectOption{{Code: "001"}, {Code: "none"}}},
		&core.SelectField{Name: "tags", ValueType: core.SelectTypeInt, MaxSelect: 2, Options: []core.SelectOption{{}, {}}},
	)
	if err := app.Save(table); err != nil {
		t.Fatal(err)
	}
	path := cloudAdmin + "tasks.typed_enums"
	config := cloudmethods.Config{
		Trigger: cloudmethods.TriggerClient,
		Source:  `function handle() { return null; }`,
		Tables:  map[string]cloudmethods.Grant{"tasks": {Read: true, Insert: true}},
	}
	revision := cloudSaveDraft(t, handler, admin, path, "", config)
	trial := map[string]any{"revision": revision, "userId": alice.Id, "input": map[string]any{}}
	trial["source"] = `function handle(input, ctx) {
		const tasks = ctx.db.from("tasks");
		tasks.insert([
			{title: "a", category: 0, source: "001", tags: [0, 1]},
			{title: "b", category: 1, source: "none", tags: [0]}
		]).execute();
		return tasks.select(["category", "source", "tags"])
			.where(f => f.and(f.eq("category", 0), f.hasAll("tags", [0, 1])))
			.hasAny("tags", [0]).has("tags", 1).execute();
	}`
	cloudResponse(t, request(t, handler, "POST", path+"/test", admin, trial), 200,
		`"rows":[{"category":0,"source":"001","tags":[0,1]}]`)
	trial["source"] = `function handle(input, ctx) {
		return ctx.db.from("tasks").insert({title: "bad", category: "0"}).execute();
	}`
	cloudResponse(t, request(t, handler, "POST", path+"/test", admin, trial), 200, "安全整数")

	recordsPath := "/api/collections/tasks/records"
	cloudResponse(t, request(t, handler, "POST", recordsPath, admin, map[string]any{
		"title": "via Web API", "category": 0, "source": "001", "tags": []int{0, 1},
	}), 200, `"category":0`)
	cloudResponse(t, request(t, handler, "GET", recordsPath+"?filter=category%3D0%26%26tags%3Aeach%3F%3D1", admin, nil),
		200, `"totalItems":1`)
	cloudResponse(t, request(t, handler, "POST", recordsPath, admin, map[string]any{
		"title": "wrong code type", "category": "0",
	}), 400, "安全整数")
}

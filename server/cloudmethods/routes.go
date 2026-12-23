package cloudmethods

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/router"
	"github.com/pebble/pebble/tools/security"
	"github.com/pocketbase/dbx"

	"pebble/server/auth"
)

func Bind(e *core.ServeEvent, authService *auth.Service, mode string, production core.App) {
	admin := e.Router.Group(adminPath).Bind(apis.RequireSuperuserAuth())
	admin.GET("", func(re *core.RequestEvent) error {
		methods, err := listMethods(re.Request.Context(), re.App)
		return respond(re, map[string]any{"methods": methods}, err)
	})
	admin.GET("/_collections", catalog)
	admin.GET("/{name}", func(re *core.RequestEvent) error {
		result, err := details(re.Request.Context(), re.App, re.Request.PathValue("name"))
		return respond(re, result, err)
	})
	admin.DELETE("/{name}", func(re *core.RequestEvent) error {
		if err := deleteMethod(re.Request.Context(), re.App, re.Request.PathValue("name")); err != nil {
			return respond(re, nil, err)
		}
		return re.NoContent(http.StatusNoContent)
	})
	admin.GET("/{name}/runs", func(re *core.RequestEvent) error {
		result, err := runHistory(re.Request.Context(), re.App, re.Request.PathValue("name"))
		return respond(re, map[string]any{"runs": result}, err)
	})
	admin.GET("/{name}/versions/{version}", func(re *core.RequestEvent) error {
		result, err := getVersion(re.Request.Context(), re.App, re.Request.PathValue("name"), re.Request.PathValue("version"))
		return respond(re, result, err)
	})
	admin.POST("/{name}/activate", func(re *core.RequestEvent) error {
		body, err := readBody[struct {
			Version string `json:"version"`
		}](re, 4096)
		if err != nil {
			return respond(re, nil, err)
		}
		name := re.Request.PathValue("name")
		if !validName(name) {
			return respond(re, nil, missing())
		}
		ctx := re.Request.Context()
		action := "disable"
		release := version{Name: name}
		if body.Version != "" {
			action = "activate"
			release, err = getVersion(ctx, re.App, name, body.Version)
			if err != nil {
				return respond(re, nil, err)
			}
		}
		return respond(re, map[string]string{"activeVersion": release.ID}, activate(ctx, re.App, release, re.Auth.Id, action, ""))
	})
	if mode == "development" {
		bindDevelopment(admin, production)
	}

	e.Router.GET("/api/cloud/v1/methods", func(re *core.RequestEvent) error {
		methods, err := publishedMethods(re.Request.Context(), re.App)
		return respond(re, map[string]any{"methods": methods}, err)
	}).Bind(authService.Middleware(false))
	e.Router.POST("/api/cloud/v1/call", func(re *core.RequestEvent) error {
		body, err := readBody[struct {
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}](re, maxInput+1024)
		if err != nil {
			return respond(re, nil, err)
		}
		result, err := call(re.Request.Context(), re.App, mode, body.Name, re.Auth, body.Input)
		return respond(re, map[string]json.RawMessage{"result": result}, err)
	}).Bind(authService.MiddlewareWithBodyLimit(false, maxInput+1024))
}

func bindDevelopment(admin *router.RouterGroup[*core.RequestEvent], production core.App) {
	admin.GET("/_test-users", testUsers)
	admin.PUT("/{name}/draft", func(re *core.RequestEvent) error {
		body, err := readBody[struct {
			Revision string `json:"revision"`
			Config   Config `json:"config"`
		}](re, maxWire)
		if err != nil {
			return respond(re, nil, err)
		}
		result, err := saveDraft(re.Request.Context(), re.App, re.Request.PathValue("name"), body.Revision, body.Config)
		return respond(re, result, err)
	})
	admin.POST("/{name}/test", testDraft)
	admin.POST("/{name}/publish", func(re *core.RequestEvent) error {
		body, err := readBody[struct {
			Revision string `json:"revision"`
		}](re, 4096)
		if err != nil {
			return respond(re, nil, err)
		}
		name, ctx := re.Request.PathValue("name"), re.Request.Context()
		release, err := publishDraft(ctx, re.App, name, body.Revision, re.Auth.Id)
		return respond(re, map[string]string{"version": release.ID}, err)
	})
	if production != nil {
		admin.POST("/{name}/promote", func(re *core.RequestEvent) error {
			body, err := readBody[struct {
				Version string `json:"version"`
			}](re, 4096)
			if err != nil {
				return respond(re, nil, err)
			}
			if body.Version == "" {
				return respond(re, nil, invalid("请选择已发布到开发环境的版本"))
			}
			ctx := re.Request.Context()
			release, err := getVersion(ctx, re.App, re.Request.PathValue("name"), body.Version)
			if err != nil {
				return respond(re, nil, err)
			}
			err = activate(ctx, production, release, re.Auth.Id, "promote", "")
			return respond(re, map[string]string{"version": release.ID}, err)
		})
	}
}

func testUsers(re *core.RequestEvent) error {
	type testUser struct {
		ID   string `db:"id" json:"id"`
		Name string `db:"name" json:"name"`
	}
	query := re.Request.URL.Query()
	name := strings.TrimSpace(query.Get("q"))
	if len(name) > 254 {
		return respond(re, nil, invalid("搜索词过长"))
	}
	items := []testUser{}
	err := re.App.DB().NewQuery(`SELECT u.id,COALESCE(u.name,'') AS name FROM users u
		WHERE u.status='active' AND ({:registered}=0 OR u.account_type='registered')
		AND ({:search}='' OR instr(lower(u.name), lower({:search}))>0 OR instr(u.id,{:search})>0
			OR EXISTS (SELECT 1 FROM _auth_identities i WHERE i.user_id=u.id AND i.provider='email'
			AND i.disabled_at IS NULL AND i.subject_normalized=lower({:search})))
		ORDER BY CASE WHEN u.id={:search} THEN 0 ELSE 1 END, u.name,u.id LIMIT 15`).
		WithContext(re.Request.Context()).Bind(dbx.Params{"search": name, "registered": query.Get("registered") == "1"}).All(&items)
	return respond(re, map[string]any{"items": items}, err)
}

func testDraft(re *core.RequestEvent) error {
	body, err := readBody[struct {
		Revision string          `json:"revision"`
		UserID   string          `json:"userId"`
		Input    json.RawMessage `json:"input"`
		Commit   bool            `json:"commit"`
		Source   *string         `json:"source"`
	}](re, maxWire)
	if err != nil {
		return respond(re, nil, err)
	}
	ctx, name := re.Request.Context(), re.Request.PathValue("name")
	draft, err := readDraft(ctx, re.App, name)
	if err != nil {
		return respond(re, nil, err)
	}
	if draft == nil {
		return respond(re, nil, missing())
	}
	if draft.Revision != body.Revision {
		return respond(re, nil, reject(409, "DRAFT_CHANGED", "草稿已被修改，请重新载入"))
	}
	config := draft.Config
	if body.Source != nil {
		if body.Commit {
			return respond(re, nil, invalid("本地源码试跑仅支持回滚"))
		}
		config.Source = *body.Source
		if err := config.validate(); err != nil {
			return respond(re, nil, err)
		}
	}
	user, err := re.App.FindRecordById("users", body.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return respond(re, nil, reject(404, "USER_UNAVAILABLE", "请选择当前环境的有效用户"))
	}
	if err != nil {
		return respond(re, nil, err)
	}
	if err := config.validateSchema(re.App); err != nil {
		return respond(re, nil, err)
	}
	input, err := parseInput(body.Input)
	if err != nil {
		return respond(re, nil, err)
	}
	options := invocation{preview: !body.Commit, begin: func(ctx context.Context, tx core.App) error {
		var revision string
		err := tx.DB().NewQuery(`SELECT revision FROM _cloud_drafts WHERE name={:name}`).
			WithContext(ctx).Bind(dbx.Params{"name": name}).Row(&revision)
		if errors.Is(err, sql.ErrNoRows) {
			return missing()
		}
		if err == nil && revision != draft.Revision {
			return reject(409, "DRAFT_CHANGED", "草稿已被修改，请重新载入")
		}
		return err
	}}
	if config.Trigger == TriggerRegistered {
		if user.GetString("account_type") != "registered" {
			return respond(re, nil, reject(400, "TEST_USER_TYPE", "请选择正式账号模拟用户注册"))
		}
		if len(input) > 0 {
			return respond(re, nil, invalid("注册事件使用系统提供的参数"))
		}
		options.event = &eventContext{ID: "trial-" + security.RandomString(24), Type: TriggerRegistered,
			OccurredAt: time.Now().UTC().Format(time.RFC3339)}
	} else if body.Commit && config.writes() {
		if _, exists := input["requestId"]; !exists {
			input["requestId"] = security.RandomString(24)
		}
		options.receiptName = name + ":test"
	}
	execution, err := execute(ctx, re.App, "development", name, config, user, input, options)
	if body.Source == nil {
		recordRun(re.App, name, draft.Revision, user.Id, "trial", execution, err)
	}
	result := struct {
		Execution
		Error *clientError  `json:"error,omitempty"`
		Event *eventContext `json:"event,omitempty"`
	}{Execution: execution, Event: options.event}
	if err != nil {
		result.Error = fault(err)
		if result.Diagnostic == "" && result.Error.Status == 500 {
			re.App.Logger().Error("Cloud trial failed", "method", name, "error", err)
		}
	}
	return re.JSON(http.StatusOK, result)
}

func catalog(re *core.RequestEvent) error {
	type fieldDescription struct {
		Name      string              `json:"name"`
		Type      string              `json:"type"`
		Multiple  bool                `json:"multiple,omitempty"`
		Writable  bool                `json:"writable,omitempty"`
		ValueType string              `json:"valueType,omitempty"`
		Options   []core.SelectOption `json:"options,omitempty"`
	}
	type relationDescription struct {
		Name       string `json:"name"`
		Collection string `json:"collection"`
		Multiple   bool   `json:"multiple"`
	}
	type tableDescription struct {
		Name      string                `json:"name"`
		Fields    []fieldDescription    `json:"fields"`
		Relations []relationDescription `json:"relations"`
		List      bool                  `json:"list"`
		View      bool                  `json:"view"`
		Grant
	}
	collections, err := re.App.FindAllCollections()
	if err != nil {
		return respond(re, nil, err)
	}
	result := []*tableDescription{}
	byID := make(map[string]*tableDescription)
	fieldsByID := make(map[string]core.FieldsList)
	for _, table := range collections {
		if !allowedCollection(table) {
			continue
		}
		description := &tableDescription{
			Name:      table.Name,
			Fields:    []fieldDescription{},
			Relations: []relationDescription{},
			List:      table.ListRule != nil,
			View:      table.ViewRule != nil,
			Grant: Grant{Read: table.ListRule != nil || table.ViewRule != nil, Insert: table.CreateRule != nil,
				Update: table.UpdateRule != nil, Delete: table.DeleteRule != nil},
		}
		for _, field := range table.Fields {
			if !availableField(field, false) {
				continue
			}
			multi, _ := field.(core.MultiValuer)
			item := fieldDescription{
				Name: field.GetName(), Type: field.Type(), Multiple: multi != nil && multi.IsMultiple(),
				Writable: availableField(field, true),
			}
			if enum, ok := field.(*core.SelectField); ok {
				item.ValueType, item.Options = enum.ValueType, enum.Options
			}
			description.Fields = append(description.Fields, item)
		}
		result = append(result, description)
		byID[table.Id] = description
		fieldsByID[table.Id] = table.Fields
	}
	for _, table := range collections {
		source := byID[table.Id]
		if source == nil {
			continue
		}
		for _, field := range table.Fields {
			relation, ok := field.(*core.RelationField)
			if !ok || !availableField(field, false) {
				continue
			}
			target := byID[relation.CollectionId]
			if target == nil {
				continue
			}
			source.Relations = append(source.Relations, relationDescription{
				Name: relation.Name, Collection: target.Name, Multiple: relation.IsMultiple(),
			})
			reverse := source.Name + backRelation + relation.Name
			if !strings.Contains(relation.Name, backRelation) && fieldsByID[relation.CollectionId].GetByName(reverse) == nil {
				target.Relations = append(target.Relations, relationDescription{
					Name: reverse, Collection: source.Name, Multiple: backRelationMultiple(table, relation.Name),
				})
			}
		}
	}
	return re.JSON(http.StatusOK, result)
}

func readBody[T any](re *core.RequestEvent, limit int64) (T, error) {
	var empty T
	data, err := io.ReadAll(http.MaxBytesReader(re.Response, re.Request.Body, limit))
	if err != nil {
		return empty, invalid("请求体超出大小限制")
	}
	body, err := decodeValue[T](data)
	if err != nil {
		return empty, invalid("请求 JSON 格式无效")
	}
	return body, nil
}

func fault(err error) *clientError {
	var failure *clientError
	switch {
	case errors.As(err, &failure):
		return failure
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return &clientError{Status: http.StatusGatewayTimeout, Code: "CLOUD_METHOD_TIMEOUT", Message: "云方法执行超时"}
	default:
		return &clientError{Status: http.StatusInternalServerError, Code: "CLOUD_METHOD_FAILED", Message: "云方法执行失败"}
	}
}

func respond(re *core.RequestEvent, result any, err error) error {
	if err == nil {
		return re.JSON(http.StatusOK, result)
	}
	failure := fault(err)
	if failure.Status == http.StatusInternalServerError {
		re.App.Logger().Error("Cloud methods request failed", "error", err)
	}
	return re.JSON(failure.Status, failure)
}

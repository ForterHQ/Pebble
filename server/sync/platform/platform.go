package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/pebble/pebble/core"

	"pebble/server/auth"
	"pebble/server/cloudmethods"
	"pebble/server/modules"
	"pebble/server/sync/server"
)

type Options struct {
	Mode            string
	Extensions      *modules.Platform
	SyncConfig      []byte
	CloudProduction core.App
}

func validateUsersExtensionSchema(app core.App, incoming *core.Collection) error {
	current, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		return err
	}
	if incoming.Id != current.Id || incoming.Name != current.Name || incoming.Type != current.Type || !incoming.System ||
		!sameOptionalString(incoming.ListRule, current.ListRule) || !sameOptionalString(incoming.ViewRule, current.ViewRule) ||
		!sameOptionalString(incoming.CreateRule, current.CreateRule) || !sameOptionalString(incoming.UpdateRule, current.UpdateRule) ||
		!sameOptionalString(incoming.DeleteRule, current.DeleteRule) || strings.Join(incoming.Indexes, "\x00") != strings.Join(current.Indexes, "\x00") {
		return errors.New("用户集合的名称、类型、规则和索引均为内置配置")
	}
	for _, field := range incoming.Fields {
		old := current.Fields.GetById(field.GetId())
		if old == nil {
			if field.GetSystem() {
				return errors.New("新增字段不能标记为系统字段")
			}
			continue
		}
		if old.GetSystem() && !sameFieldSchema(old, field) {
			return fmt.Errorf("用户内置字段 %q 只能查看，不能修改", old.GetName())
		}
	}
	for _, old := range current.Fields {
		if !old.GetSystem() {
			continue
		}
		field := incoming.Fields.GetById(old.GetId())
		if field == nil {
			return fmt.Errorf("用户内置字段 %q 不能删除", old.GetName())
		}
	}
	return nil
}
func sameOptionalString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
func sameFieldSchema(a, b core.Field) bool {
	left, err1 := json.Marshal(a)
	right, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(left, right)
}

func Install(app core.App, opts Options) error {
	if opts.Mode != "development" && opts.Mode != "production" {
		return errors.New("运行环境必须是 development 或 production")
	}
	moduleRegistry := opts.Extensions
	if moduleRegistry == nil {
		moduleRegistry = modules.NewPlatform()
	}
	authService, err := auth.InstallWithExtensions(app, opts.Mode, moduleRegistry)
	if err != nil {
		return err
	}
	authService.QueueUserRegistered = cloudmethods.BindEvents(app, opts.Mode)
	app.OnRecordCreateRequest().BindFunc(func(e *core.RecordRequestEvent) error {
		field := e.Collection.Fields.GetByName(CreatedByField)
		if field == nil || !field.GetSystem() {
			return e.Next()
		}
		requestInfo, err := e.RequestInfo()
		if err != nil {
			return err
		}
		if requestInfo.Auth == nil || requestInfo.Auth.Id == "" {
			return errors.New("创建同步记录需要有效的登录身份")
		}
		// The incoming body may contain a forged value. Always replace it with
		// the identity verified by Pebble's authentication middleware.
		e.Record.Set(CreatedByField, requestInfo.Auth.Id)
		return e.Next()
	})
	app.OnRecordUpdateRequest().BindFunc(func(e *core.RecordRequestEvent) error {
		field := e.Collection.Fields.GetByName(CreatedByField)
		if field == nil || !field.GetSystem() {
			return e.Next()
		}
		e.Record.Set(CreatedByField, e.Record.Original().GetString(CreatedByField))
		return e.Next()
	})
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		users, err := e.App.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		if !users.IsBase() || users.Fields.GetByName("account_type") == nil {
			return errors.New("检测到旧版 users 数据结构，请指定新的空数据目录（例如 --dir=./auth_dev_data）；不会转换或覆盖旧数据")
		}
		return cloudmethods.Init(e.App)
	})
	// Production schema changes must use the reviewed deployment endpoint.
	// In development, the built-in users collection allows only additions or
	// edits to non-system extension fields; core fields and collection settings stay locked.
	denyCollection := func(e *core.CollectionRequestEvent) error {
		if e.Collection.Name == "users" {
			if opts.Mode == "production" {
				return e.ForbiddenError("线上用户字段请通过 Schema 部署发布", nil)
			}
			if e.Request.Method != http.MethodPatch && e.Request.Method != http.MethodPut {
				return e.ForbiddenError("用户内置集合不可新建或删除", nil)
			}
			if err := validateUsersExtensionSchema(e.App, e.Collection); err != nil {
				return e.ForbiddenError(err.Error(), err)
			}
			return e.Next()
		}
		if e.Request.Method == http.MethodPatch || e.Request.Method == http.MethodPut {
			if err := validateCreatedByFieldUpdate(e.App, e.Collection); err != nil {
				return e.BadRequestError(err.Error(), err)
			}
		}
		if opts.Mode == "production" {
			return e.ForbiddenError("线上 Schema 只能通过中文部署后台发布", nil)
		}
		return e.Next()
	}
	app.OnCollectionCreateRequest().BindFunc(denyCollection)
	app.OnCollectionUpdateRequest().BindFunc(denyCollection)
	app.OnCollectionScaffoldsRequest().BindFunc(func(e *core.CollectionScaffoldsRequestEvent) error {
		e.Scaffolds[core.CollectionTypeBase].Fields.Add(managedCreatedByField())
		return e.Next()
	})
	app.OnCollectionValidate().BindFunc(func(e *core.CollectionEvent) error {
		if hasManagedCreatedBy(e.Collection) {
			ensureCreatedByField(e.Collection)
		}
		return e.Next()
	})
	app.OnCollectionDeleteRequest().BindFunc(denyCollection)
	app.OnCollectionsImportRequest().BindFunc(func(e *core.CollectionsImportRequestEvent) error {
		if opts.Mode == "production" {
			return e.ForbiddenError("线上 Schema 请使用部署后台", nil)
		}
		return e.Next()
	})
	app.OnCollectionsImport().BindFunc(func(e *core.CollectionsImportEvent) error {
		existingByID := make(map[string]*core.Collection, len(e.Existing))
		for _, existing := range e.Existing {
			existingByID[existing.Id] = existing
		}
		for _, incoming := range e.Collections {
			if !e.DeleteMissing {
				mergeImportedCollectionIndexes(existingByID[incoming.Id], incoming)
			}
			if incoming.Name == "users" {
				if err := validateUsersExtensionSchema(e.App, incoming); err != nil {
					return fmt.Errorf("用户集合：%w", err)
				}
			}
			if hasManagedCreatedBy(incoming) {
				if err := validateCreatedByFieldUpdate(e.App, incoming); err != nil {
					return err
				}
				ensureCreatedByField(incoming)
			}
		}
		return e.Next()
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := ensureExistingCreatedByFields(e.App); err != nil {
			return err
		}
		if err := syncserver.Bind(e, authService, opts.SyncConfig); err != nil {
			return err
		}
		e.Router.GET("/admin", func(re *core.RequestEvent) error {
			return re.Redirect(http.StatusTemporaryRedirect, "/_/#/settings/sync-platform")
		})
		e.Router.GET("/api/sync/v1/status", func(re *core.RequestEvent) error { return re.JSON(200, map[string]string{"mode": opts.Mode}) })
		cloudmethods.Bind(e, authService, opts.Mode, opts.CloudProduction)
		// Bulk import bypasses per-collection request hooks; block it explicitly.
		if opts.Mode == "production" {
			e.Router.BindFunc(func(re *core.RequestEvent) error {
				if (re.Request.Method == http.MethodPut && strings.TrimRight(re.Request.URL.Path, "/") == "/api/collections/import") || strings.TrimRight(re.Request.URL.Path, "/") == "/api/sql" {
					return re.ForbiddenError("线上 Schema 请使用部署后台", nil)
				}
				return re.Next()
			})
		}
		return e.Next()
	})
	return nil
}
func decode(e *core.RequestEvent, dst any) error {
	e.Request.Body = http.MaxBytesReader(e.Response, e.Request.Body, 2<<20)
	raw, err := io.ReadAll(e.Request.Body)
	if err != nil {
		return err
	}
	e.Request.Body = io.NopCloser(bytes.NewReader(raw))
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("请求必须只包含一个 JSON 对象")
	}
	return nil
}

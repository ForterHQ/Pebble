package syncserver

import (
	"database/sql"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
)

type configDiagnostics struct {
	Valid    bool     `json:"valid"`
	Errors   []string `json:"errors,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

type configDescription struct {
	configDiagnostics
	SlotName string `json:"slot_name"`
	Content  string `json:"content"`
}

func configInput(re *core.RequestEvent) ([]byte, *clientSchema, error) {
	kind, _, _ := mime.ParseMediaType(re.Request.Header.Get("Content-Type"))
	if kind == "application/yaml" {
		content, err := io.ReadAll(http.MaxBytesReader(re.Response, re.Request.Body, 2<<20))
		return content, nil, err
	}
	var payload struct {
		Content      *string       `json:"content"`
		ClientSchema *clientSchema `json:"client_schema"`
	}
	if err := decodeBody(re, &payload, true); err != nil {
		return nil, nil, err
	}
	if payload.Content == nil {
		return nil, nil, errors.New("content must be a string")
	}
	return []byte(*payload.Content), payload.ClientSchema, nil
}

func configError(re *core.RequestEvent, status int, code, description, details string) error {
	body := map[string]string{"code": code, "description": description}
	if details != "" {
		body["details"] = details
	}
	return re.JSON(status, body)
}

func configDeployResult(re *core.RequestEvent, config syncConfig, err error) error {
	var invalid *configValidationError
	switch {
	case err == nil:
		return re.JSON(http.StatusOK, map[string]string{"slot_name": config.slotName()})
	case errors.As(err, &invalid):
		return configError(re, http.StatusUnprocessableEntity, "SYNC_CONFIG_INVALID", "Sync config validation failed", invalid.Error())
	case errors.Is(err, errConfigBusy):
		return configError(re, http.StatusConflict, "SYNC_CONFIG_BUSY", err.Error(), "")
	case errors.Is(err, errNoActiveConfig):
		return configError(re, http.StatusUnprocessableEntity, "SYNC_CONFIG_MISSING", err.Error(), "")
	default:
		return re.InternalServerError("Sync config operation failed", err)
	}
}

func (s *Store) bindConfigRoutes(e *core.ServeEvent, input []byte, configuredErr error) {
	s.bindCollectionCreate(e.App, input != nil)
	admin := apis.RequireSuperuserAuth()
	collectionRules := func(re *core.RequestEvent) error {
		return s.collectionSyncRule(re, input != nil)
	}
	e.Router.GET("/api/sync-rules/v1/collections/{collection}", collectionRules).Bind(admin)
	e.Router.PUT("/api/sync-rules/v1/collections/{collection}", collectionRules).Bind(admin)
	e.Router.POST("/api/admin/v1/schema", s.getSourceSchema).Bind(admin)
	e.Router.GET("/api/sync-rules/v1/client-schema", s.getClientSchema).Bind(admin)
	e.Router.POST("/api/admin/v1/compact", s.compactStorage).Bind(admin)
	e.Router.POST("/api/admin/v1/diagnostics", func(re *core.RequestEvent) error {
		return s.getDiagnostics(re, input, configuredErr)
	}).Bind(admin)
	e.Router.POST("/api/sync-rules/v1/deploy", func(re *core.RequestEvent) error {
		if input != nil {
			return configError(re, http.StatusUnprocessableEntity, "SYNC_CONFIG_DISABLED", "同步规则由服务端配置文件管理", "在服务端修改配置文件后重新部署")
		}
		input, schema, err := configInput(re)
		if err != nil {
			return re.BadRequestError("Invalid sync config submission", err)
		}
		config, err := s.stageConfigWithSchema(re.Request.Context(), input, false, schema)
		return configDeployResult(re, config, err)
	}).Bind(admin)
	e.Router.POST("/api/sync-rules/v1/validate", func(re *core.RequestEvent) error {
		input, schema, err := configInput(re)
		if err != nil {
			return re.BadRequestError("Invalid sync config submission", err)
		}
		ctx := re.Request.Context()
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		plan, err := compileConfig(ctx, tx, input)
		if err != nil {
			return re.JSON(http.StatusOK, configDiagnostics{Errors: []string{err.Error()}})
		}
		if err := validateClientSchema(ctx, tx, plan, schema); err != nil {
			return re.JSON(http.StatusOK, configDiagnostics{Errors: []string{err.Error()}, Warnings: plan.Warnings})
		}
		return re.JSON(http.StatusOK, configDiagnostics{Valid: true, Warnings: plan.Warnings})
	}).Bind(admin)
	e.Router.GET("/api/sync-rules/v1/current", func(re *core.RequestEvent) error {
		ctx := re.Request.Context()
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		describe := func(status configStatus) (*configDescription, error) {
			config, err := readConfig(ctx, tx, status)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			plan, err := s.planForConfig(config, status)
			if err != nil {
				return nil, err
			}
			return &configDescription{SlotName: config.slotName(), Content: config.Content,
				configDiagnostics: configDiagnostics{Valid: true, Warnings: slices.Clone(plan.Warnings)}}, nil
		}
		current, err := describe(active)
		if err != nil {
			return err
		}
		if current == nil {
			return configDeployResult(re, syncConfig{}, errNoActiveConfig)
		}
		next, err := describe(processing)
		if err != nil {
			return err
		}
		return re.JSON(http.StatusOK, map[string]any{"data": map[string]*configDescription{"current": current, "next": next}})
	}).Bind(admin)
	reprocess := func(re *core.RequestEvent) error {
		if configuredErr != nil {
			return configDeployResult(re, syncConfig{}, configuredErr)
		}
		config, err := s.stageConfig(re.Request.Context(), nil, true)
		return configDeployResult(re, config, err)
	}
	e.Router.POST("/api/sync-rules/v1/reprocess", reprocess).Bind(admin)
	e.Router.POST("/api/admin/v1/reprocess", reprocess).Bind(admin)
}

func (s *Store) compactStorage(re *core.RequestEvent) error {
	var input struct {
		Buckets []string `json:"buckets"`
	}
	if err := decodeBody(re, &input, true); err != nil {
		return re.BadRequestError("Invalid bucket compaction request", err)
	}
	for _, name := range input.Buckets {
		if !strings.Contains(name, "[") {
			return re.BadRequestError("Pass full bucket names, for example global[]", nil)
		}
	}
	if err := s.Compact(re.Request.Context(), input.Buckets); err != nil {
		return re.InternalServerError("Bucket compaction failed", err)
	}
	return re.JSON(http.StatusOK, map[string]bool{"ok": true})
}

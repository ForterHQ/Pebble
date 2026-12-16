package cloudmethods

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/security"
	"github.com/pocketbase/dbx"
)

const adminPath = "/api/admin/v1/cloud-methods"

type draft struct {
	Name     string `db:"name" json:"name"`
	Revision string `db:"revision" json:"revision"`
	Updated  string `db:"updated" json:"updated"`
	Config   Config `db:"-" json:"config"`
	Raw      string `db:"config" json:"-"`
}

type version struct {
	Name      string `db:"name" json:"name"`
	ID        string `db:"id" json:"id"`
	Publisher string `db:"publisher" json:"publisher"`
	Created   string `db:"created" json:"created"`
	Config    Config `db:"-" json:"config"`
	Raw       string `db:"config" json:"-"`
}

type methodSummary struct {
	Name        string `db:"name" json:"name"`
	Description string `db:"description" json:"description"`
	Trigger     string `db:"trigger" json:"trigger"`
	HasVersions bool   `db:"has_versions" json:"hasVersions"`
	Draft       string `db:"draft" json:"draftRevision,omitempty"`
	Active      string `db:"active" json:"activeVersion,omitempty"`
	Updated     string `db:"updated" json:"updated"`
}

type versionSummary struct {
	ID        string `db:"id" json:"id"`
	Created   string `db:"created" json:"created"`
	Publisher string `db:"publisher" json:"publisher"`
}

type releaseEvent struct {
	Version string `db:"version" json:"version"`
	Action  string `db:"action" json:"action"`
	Actor   string `db:"actor" json:"actor"`
	Created string `db:"created" json:"created"`
}

type methodDetails struct {
	Name         string           `json:"name"`
	Active       string           `json:"activeVersion"`
	ActiveConfig *Config          `json:"activeConfig,omitempty"`
	Draft        *draft           `json:"draft"`
	History      []versionSummary `json:"versions"`
	Events       []releaseEvent   `json:"events"`
}

func Init(app core.App) error {
	return app.RunInTransaction(func(tx core.App) error {
		for _, statement := range []string{
			runSchema, runHistoryIndex, runQueueIndex,
			`CREATE TABLE IF NOT EXISTS _cloud_drafts (
				name TEXT PRIMARY KEY, revision TEXT NOT NULL, config TEXT NOT NULL,
				updated TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
			`CREATE TABLE IF NOT EXISTS _cloud_versions (
				name TEXT NOT NULL, id TEXT NOT NULL, config TEXT NOT NULL, publisher TEXT NOT NULL,
				created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, PRIMARY KEY(name,id))`,
			`CREATE TABLE IF NOT EXISTS _cloud_active (
				name TEXT PRIMARY KEY, version TEXT NOT NULL, updated TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
			`CREATE TABLE IF NOT EXISTS _cloud_releases (
				id INTEGER PRIMARY KEY, name TEXT NOT NULL, version TEXT NOT NULL, action TEXT NOT NULL,
				actor TEXT NOT NULL, created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
			`CREATE INDEX IF NOT EXISTS _cloud_releases_name ON _cloud_releases(name,id DESC)`,
			`CREATE TABLE IF NOT EXISTS _cloud_receipts (
				name TEXT NOT NULL, user_id TEXT NOT NULL, request_id TEXT NOT NULL,
				digest TEXT NOT NULL, result TEXT, PRIMARY KEY(name,user_id,request_id))`,
		} {
			if _, err := tx.DB().NewQuery(statement).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
}

func missing() error {
	return reject(http.StatusNotFound, "METHOD_NOT_FOUND", "云方法或版本不存在")
}

func listMethods(ctx context.Context, app core.App) ([]methodSummary, error) {
	rows := []methodSummary{}
	err := app.DB().NewQuery(`WITH names AS (
		SELECT name FROM _cloud_drafts UNION SELECT name FROM _cloud_versions
	)
	SELECT n.name, COALESCE(d.revision,'') AS draft, COALESCE(a.version,'') AS active,
		COALESCE(json_extract(d.config,'$.description'),json_extract(v.config,'$.description'),'') AS description,
		COALESCE(json_extract(d.config,'$.trigger'),json_extract(v.config,'$.trigger'),'') AS trigger,
		v.id IS NOT NULL AS has_versions,
		MAX(COALESCE(a.updated,''),COALESCE(d.updated,''),COALESCE(v.created,'')) AS updated
	FROM names n
	LEFT JOIN _cloud_drafts d ON d.name=n.name
	LEFT JOIN _cloud_active a ON a.name=n.name
	LEFT JOIN _cloud_versions v ON v.name=n.name AND v.id=COALESCE(NULLIF(a.version,''),
		(SELECT id FROM _cloud_versions WHERE name=n.name ORDER BY created DESC,id DESC LIMIT 1))
	ORDER BY n.name`).WithContext(ctx).All(&rows)
	return rows, err
}

func readDraft(ctx context.Context, app core.App, name string) (*draft, error) {
	var row draft
	err := app.DB().NewQuery(`SELECT name,revision,updated,config FROM _cloud_drafts WHERE name={:name}`).
		WithContext(ctx).Bind(dbx.Params{"name": name}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err == nil {
		row.Config, err = decodeConfig(row.Raw)
	}
	return &row, err
}

func getVersion(ctx context.Context, app core.App, name, id string) (version, error) {
	var row version
	query := `SELECT v.name,v.id,v.config,v.publisher,v.created FROM _cloud_versions v WHERE v.name={:name} AND v.id={:id}`
	if id == "" {
		query = `SELECT v.name,v.id,v.config,v.publisher,v.created FROM _cloud_active a
			JOIN _cloud_versions v ON v.name=a.name AND v.id=a.version WHERE a.name={:name}`
	}
	err := app.DB().NewQuery(query).WithContext(ctx).Bind(dbx.Params{"name": name, "id": id}).One(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return row, missing()
	}
	if err == nil {
		row.Config, err = decodeConfig(row.Raw)
	}
	return row, err
}

func details(ctx context.Context, app core.App, name string) (methodDetails, error) {
	result := methodDetails{Name: name, History: []versionSummary{}, Events: []releaseEvent{}}
	params := dbx.Params{"name": name}
	err := app.RunInTransactionWithContext(ctx, func(tx core.App) error {
		var err error
		result.Draft, err = readDraft(ctx, tx, name)
		if err != nil {
			return err
		}
		err = tx.DB().NewQuery(`SELECT version FROM _cloud_active WHERE name={:name}`).
			WithContext(ctx).Bind(params).Row(&result.Active)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if result.Active != "" {
			active, err := getVersion(ctx, tx, name, result.Active)
			if err != nil {
				return err
			}
			result.ActiveConfig = &active.Config
		}
		if err := tx.DB().NewQuery(`SELECT id,created,publisher FROM _cloud_versions WHERE name={:name} ORDER BY created DESC,id DESC`).
			WithContext(ctx).Bind(params).All(&result.History); err != nil {
			return err
		}
		if result.Draft == nil && len(result.History) == 0 {
			return missing()
		}
		return tx.DB().NewQuery(`SELECT version,action,actor,created FROM _cloud_releases WHERE name={:name} ORDER BY id DESC LIMIT 100`).
			WithContext(ctx).Bind(params).All(&result.Events)
	})
	return result, err
}

func deleteMethod(ctx context.Context, app core.App, name string) error {
	if !validName(name) {
		return missing()
	}
	params := dbx.Params{"name": name, "trial": name + ":test"}
	return app.RunInTransactionWithContext(ctx, func(tx core.App) error {
		var exists int
		err := tx.DB().NewQuery(`SELECT EXISTS(SELECT 1 FROM _cloud_drafts WHERE name={:name})
			OR EXISTS(SELECT 1 FROM _cloud_versions WHERE name={:name})`).WithContext(ctx).Bind(params).Row(&exists)
		if err != nil {
			return err
		}
		if exists == 0 {
			return missing()
		}
		for _, query := range []string{
			`DELETE FROM _cloud_active WHERE name={:name}`,
			`DELETE FROM _cloud_drafts WHERE name={:name}`,
			`DELETE FROM _cloud_versions WHERE name={:name}`,
			`DELETE FROM _cloud_releases WHERE name={:name}`,
			`DELETE FROM _cloud_runs WHERE name={:name}`,
			`DELETE FROM _cloud_receipts WHERE name IN ({:name},{:trial})`,
		} {
			if _, err := tx.DB().NewQuery(query).WithContext(ctx).Bind(params).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
}

func requireVersion(ctx context.Context, app core.App, name, version string) error {
	var id string
	err := app.DB().NewQuery(`SELECT id FROM _cloud_versions WHERE name={:name} AND id={:version}`).
		WithContext(ctx).Bind(dbx.Params{"name": name, "version": version}).Row(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return missing()
	}
	return err
}

func saveDraft(ctx context.Context, app core.App, name, previous string, config Config) (*draft, error) {
	if !validName(name) {
		return nil, invalid("方法名使用小写字母开头，可包含数字、短横线、下划线和点")
	}
	if err := config.validate(); err != nil {
		return nil, err
	}
	if err := checkScript(ctx, name, config.Source); err != nil {
		return nil, err
	}
	revision := security.RandomString(24)
	query := `INSERT INTO _cloud_drafts(name,revision,config) VALUES ({:name},{:revision},{:config}) ON CONFLICT(name) DO NOTHING`
	if previous != "" {
		query = `UPDATE _cloud_drafts SET revision={:revision}, config={:config}, updated=CURRENT_TIMESTAMP
			WHERE name={:name} AND revision={:previous}`
	}
	var result *draft
	err := app.RunInTransactionWithContext(ctx, func(tx core.App) error {
		fields, err := config.snapshotFields(tx)
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(storedConfig{Config: config, Fields: fields})
		if err != nil {
			return err
		}
		params := dbx.Params{"name": name, "revision": revision, "config": string(encoded), "previous": previous}
		execution, err := tx.DB().NewQuery(query).WithContext(ctx).Bind(params).Execute()
		if err != nil {
			return err
		}
		count, err := execution.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return reject(http.StatusConflict, "DRAFT_CHANGED", "草稿已存在或已被修改，请重新载入")
		}
		result, err = readDraft(ctx, tx, name)
		return err
	})
	return result, err
}

func publishDraft(ctx context.Context, app core.App, name, revision, admin string) (version, error) {
	draft, err := readDraft(ctx, app, name)
	if err != nil {
		return version{}, err
	}
	if draft == nil {
		return version{}, missing()
	}
	if draft.Revision != revision {
		return version{}, reject(http.StatusConflict, "DRAFT_CHANGED", "草稿已被修改，请重新载入")
	}
	release := version{Name: name, ID: revision, Config: draft.Config, Raw: draft.Raw}
	err = activate(ctx, app, release, admin, "publish", revision)
	return release, err
}

func activate(ctx context.Context, app core.App, release version, admin, action, draftRevision string) error {
	if release.ID != "" {
		if err := release.Config.validateSchema(app); err != nil {
			return err
		}
		if err := checkScript(ctx, release.Name, release.Config.Source); err != nil {
			return err
		}
	}
	params := dbx.Params{"name": release.Name, "version": release.ID, "config": release.Raw, "actor": admin, "action": action, "now": time.Now().UnixMilli()}
	return app.RunInTransactionWithContext(ctx, func(tx core.App) error {
		if draftRevision != "" {
			current, err := readDraft(ctx, tx, release.Name)
			if err != nil {
				return err
			}
			if current == nil || current.Revision != draftRevision {
				return reject(409, "DRAFT_CHANGED", "草稿已被修改，请重新载入")
			}
		}
		switch {
		case action == "activate":
			if err := requireVersion(ctx, tx, release.Name, release.ID); err != nil {
				return err
			}
		case release.ID != "":
			_, err := tx.DB().NewQuery(`INSERT INTO _cloud_versions(name,id,config,publisher)
				VALUES ({:name},{:version},{:config},{:actor}) ON CONFLICT(name,id) DO NOTHING`).
				WithContext(ctx).Bind(params).Execute()
			if err != nil {
				return err
			}
		default:
			var latest string
			err := tx.DB().NewQuery(`SELECT id FROM _cloud_versions WHERE name={:name} LIMIT 1`).
				WithContext(ctx).Bind(params).Row(&latest)
			if errors.Is(err, sql.ErrNoRows) {
				return missing()
			}
			if err != nil {
				return err
			}
		}
		if release.ID != "" {
			// Check again inside the transaction in case the schema changed.
			if err := release.Config.validateSchema(tx); err != nil {
				return err
			}
		}
		_, err := tx.DB().NewQuery(`INSERT INTO _cloud_active(name,version) VALUES ({:name},{:version})
			ON CONFLICT(name) DO UPDATE SET version=excluded.version, updated=CURRENT_TIMESTAMP`).
			WithContext(ctx).Bind(params).Execute()
		if err != nil {
			return err
		}
		if release.ID == "" || release.Config.Trigger != TriggerRegistered {
			if _, err := tx.DB().NewQuery(`UPDATE _cloud_runs SET status='canceled',due=0,updated={:now}
				WHERE name={:name} AND event_id IS NOT NULL AND status IN ('pending','retrying')`).
				WithContext(ctx).Bind(params).Execute(); err != nil {
				return err
			}
		}
		_, err = tx.DB().NewQuery(`INSERT INTO _cloud_releases(name,version,action,actor)
			VALUES ({:name},{:version},{:action},{:actor})`).WithContext(ctx).Bind(params).Execute()
		return err
	})
}

func publishedMethods(ctx context.Context, app core.App) ([]map[string]string, error) {
	rows := []struct {
		Name        string `db:"name"`
		Description string `db:"description"`
	}{}
	err := app.DB().NewQuery(`SELECT v.name, COALESCE(json_extract(v.config,'$.description'),'') AS description
		FROM _cloud_active a JOIN _cloud_versions v ON v.name=a.name AND v.id=a.version
		WHERE json_extract(v.config,'$.trigger') = 'client' ORDER BY v.name`).
		WithContext(ctx).All(&rows)
	if err != nil {
		return nil, err
	}
	result := make([]map[string]string, 0, len(rows))
	for _, row := range rows {
		module, _, _ := strings.Cut(row.Name, ".")
		result = append(result, map[string]string{
			"name": row.Name, "description": row.Description, "auth": "required", "module": module,
		})
	}
	return result, nil
}

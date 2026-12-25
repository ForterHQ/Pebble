package syncserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/gabriel-vasile/mimetype"
	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/filesystem"
	"github.com/pocketbase/dbx"
)

const assetTable = "_pebble_assets"
const assetExpiry = 24 * time.Hour
const assetRetention = 7 * 24 * time.Hour

// The deletion job lives on the asset itself. Claiming it and releasing a
// reference never require a distributed transaction with the object store.
const assetDDL = `CREATE TABLE IF NOT EXISTS _pebble_assets (
    id TEXT PRIMARY KEY, collection_id TEXT NOT NULL, record_id TEXT NOT NULL,
    field_id TEXT NOT NULL, owner TEXT NOT NULL, name TEXT NOT NULL,
    size INTEGER NOT NULL, checksum TEXT NOT NULL, mime TEXT NOT NULL DEFAULT '',
    metadata TEXT NOT NULL DEFAULT '{}', created_at INTEGER NOT NULL,
    status TEXT NOT NULL, due INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT ''
)`

var assetPattern = regexp.MustCompile(`^pa_[0-9a-f]{32}$`)

type asset struct {
	ID         string `db:"id" json:"id"`
	Collection string `db:"collection_id" json:"collection_id"`
	Record     string `db:"record_id" json:"record_id"`
	Field      string `db:"field_id" json:"field_id"`
	Owner      string `db:"owner" json:"-"`
	Name       string `db:"name" json:"name"`
	Size       int64  `db:"size" json:"size"`
	Checksum   string `db:"checksum" json:"checksum"`
	Mime       string `db:"mime" json:"mime_type"`
	Metadata   string `db:"metadata" json:"-"`
	Created    int64  `db:"created_at" json:"created_at"`
	Status     string `db:"status" json:"-"`
	Due        int64  `db:"due" json:"-"`
}

const assetColumns = "id,collection_id,record_id,field_id,owner,name,size,checksum,mime,metadata,created_at,status,due"

func readAsset(app core.App, id string) (asset, error) {
	var a asset
	err := app.DB().NewQuery("SELECT " + assetColumns + " FROM _pebble_assets WHERE id={:id}").Bind(dbx.Params{"id": id}).One(&a)
	return a, err
}

func (a asset) insert(app core.App) error {
	_, err := app.DB().NewQuery("INSERT INTO _pebble_assets (" + assetColumns + ") VALUES ({:id},{:c},{:r},{:f},{:o},{:n},{:s},{:h},{:m},{:j},{:t},{:status},{:due})").
		Bind(dbx.Params{"id": a.ID, "c": a.Collection, "r": a.Record, "f": a.Field, "o": a.Owner, "n": a.Name, "s": a.Size, "h": a.Checksum, "m": a.Mime, "j": a.Metadata, "t": a.Created, "status": a.Status, "due": a.Due}).Execute()
	return err
}

var errAssetQuota = errors.New("asset staging quota exceeded")

// Insert first to take the writer lock. Concurrent probes for different
// files of the same account cannot both reserve the last available space.
func reserveAsset(app core.App, a asset) error {
	return app.RunInTransaction(func(tx core.App) error {
		if err := a.insert(tx); err != nil {
			return err
		}
		var count, size int64
		err := tx.DB().NewQuery(`SELECT COUNT(*),SUM(size) FROM _pebble_assets
            WHERE owner={:owner} AND status IN ('uploading','uploaded')`).
			Bind(dbx.Params{"owner": a.Owner}).Row(&count, &size)
		if err != nil {
			return err
		}
		// Always allow one object within the configured field size.
		if count > 1024 || (count > 1 && size > 1<<30) {
			return errAssetQuota
		}
		return nil
	})
}

func inspectAsset(file *filesystem.File) (checksum, mime, metadata string, err error) {
	reader, err := file.Reader.Open()
	if err != nil {
		return "", "", "", err
	}
	defer reader.Close()
	kind, err := mimetype.DetectReader(reader)
	if err != nil {
		return "", "", "", err
	}
	if _, err = reader.Seek(0, io.SeekStart); err != nil {
		return "", "", "", err
	}
	hash := sha256.New()
	if _, err = io.Copy(hash, reader); err != nil {
		return "", "", "", err
	}
	metadata = "{}"
	if _, err = reader.Seek(0, io.SeekStart); err != nil {
		return "", "", "", err
	}
	if config, _, err := image.DecodeConfig(io.LimitReader(reader, 2<<20)); err == nil {
		metadata = fmt.Sprintf(`{"width":%d,"height":%d}`, config.Width, config.Height)
	}
	return hex.EncodeToString(hash.Sum(nil)), kind.String(), metadata, nil
}

func assetKey(id string) string { return core.FileDirectory("", id) + "/" + id }
func partialFile(app core.App, id string) string {
	return filepath.Join(app.DataDir(), "asset-uploads", id)
}

func fileLimit(f *core.FileField) int64 {
	if f.MaxSize > 0 {
		return f.MaxSize
	}
	return core.DefaultFileFieldMaxSize
}

func allowedMime(f *core.FileField, mime string) bool {
	if len(f.MimeTypes) == 0 {
		return true
	}
	return slices.ContainsFunc(f.MimeTypes, func(allowed string) bool { return mimetype.EqualsAny(mime, allowed) })
}

// Check the original references for a replacement. Appends and removals
// are rebased on the current list while holding the transaction's writer lock.
func prepareAssets(app core.App, r *core.Record, owner string, data map[string]any, previous json.RawMessage) error {
	var edits map[string]struct {
		Base   []string `json:"base"`
		Action string   `json:"action"`
		IDs    []string `json:"ids"`
	}
	if len(previous) > 0 && json.Unmarshal(previous, &edits) != nil {
		return rejectedUpload("INVALID_FIELD", "附件操作无效")
	}
	for name, value := range data {
		f, ok := r.Collection().Fields.GetByName(name).(*core.FileField)
		if !ok {
			continue
		}
		old := r.GetStringSlice(name)
		var ids []string
		switch v := value.(type) {
		case []string:
			ids = v
		case string:
			if v != "" {
				ids = []string{v}
			}
		case nil:
		default:
			return rejectedUpload("INVALID_FIELD", "附件引用无效")
		}
		edit, has := edits[name]
		if !r.IsNew() && !has {
			return rejectedUpload("ASSET_CONFLICT", "缺少文件字段的原始版本")
		}
		switch edit.Action {
		case "append":
			if !f.IsMultiple() {
				return rejectedUpload("INVALID_FIELD", "仅多文件字段支持追加")
			}
			ids = slices.Clone(old)
			for _, id := range edit.IDs {
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		case "remove":
			if !f.IsMultiple() {
				return rejectedUpload("INVALID_FIELD", "仅多文件字段支持移除")
			}
			ids = slices.DeleteFunc(slices.Clone(old), func(id string) bool { return slices.Contains(edit.IDs, id) })
		case "", "replace":
			if !slices.Equal(old, edit.Base) {
				return rejectedUpload("ASSET_CONFLICT", "文件已被其他设备修改")
			}
		default:
			return rejectedUpload("INVALID_FIELD", "附件操作无效")
		}
		if len(ids) > max(1, f.MaxSelect) {
			return rejectedUpload("ASSET_COUNT", "超过文件数量限制")
		}
		for i, id := range ids {
			if !assetPattern.MatchString(id) || slices.Contains(ids[:i], id) {
				return rejectedUpload("INVALID_FIELD", "附件 ID 无效或重复")
			}
			if slices.Contains(old, id) {
				continue
			}
			a, err := readAsset(app, id)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err != nil || a.Owner != owner || a.Collection != r.Collection().Id || a.Record != r.Id || a.Field != f.Id || a.Status != "uploaded" || a.Due <= time.Now().Unix() {
				return rejectedUpload("ASSET_UNAVAILABLE", "附件未上传或已过期")
			}
			if a.Size > fileLimit(f) || !allowedMime(f, a.Mime) {
				return rejectedUpload("INVALID_FIELD", "附件不符合当前字段限制")
			}
			if _, err := app.DB().NewQuery("UPDATE _pebble_assets SET status='attached',due=0 WHERE id={:id}").Bind(dbx.Params{"id": id}).Execute(); err != nil {
				return err
			}
		}
		f.AcceptUploadedAssets(r, ids)
		if f.IsMultiple() {
			data[name] = ids
		} else if len(ids) == 0 {
			data[name] = ""
		} else {
			data[name] = ids[0]
		}
	}
	return nil
}

func detachAsset(app core.App, id string) error {
	_, err := app.DB().NewQuery("UPDATE _pebble_assets SET status='detached',due={:due} WHERE id={:id} AND status='attached'").
		Bind(dbx.Params{"due": time.Now().Add(assetRetention).Unix(), "id": id}).Execute()
	return err
}

// Run inside the same database transaction for sync, dashboard and cascade writes.
func trackAssets(e *core.RecordEvent, deleting bool) error {
	r := e.Record
	if !syncCollection(r.Collection()) {
		return e.Next()
	}
	var fields []*core.FileField
	for _, field := range r.Collection().Fields {
		if f, ok := field.(*core.FileField); ok {
			fields = append(fields, f)
		}
	}
	if len(fields) == 0 && !deleting {
		return e.Next()
	}
	app := e.App
	return app.RunInTransaction(func(tx core.App) error {
		e.App = tx
		defer func() { e.App = app }()
		var fresh []asset
		if !deleting {
			for _, f := range fields {
				files := r.GetUnsavedFiles(f.Name)
				for _, file := range files {
					hash, mime, meta, err := inspectAsset(file)
					if err != nil {
						return err
					}
					var id [16]byte
					if _, err := rand.Read(id[:]); err != nil {
						return err
					}
					file.Name = "pa_" + hex.EncodeToString(id[:])
					if err := journalAsset(tx, file.Name); err != nil {
						return err
					}
					fresh = append(fresh, asset{
						ID: file.Name, Collection: r.Collection().Id, Field: f.Id,
						Owner: r.GetString(CreatedByField), Name: file.OriginalName,
						Size: file.Size, Checksum: hash, Mime: mime, Metadata: meta,
						Created: time.Now().Unix(), Status: "attached",
					})
				}
			}
		}
		if err := e.Next(); err != nil {
			return err
		}
		for _, a := range fresh {
			a.Record = r.Id
			if err := a.insert(tx); err != nil {
				return err
			}
		}
		var refs []struct {
			ID    string `db:"id"`
			Field string `db:"field_id"`
		}
		err := tx.DB().NewQuery("SELECT id,field_id FROM _pebble_assets WHERE collection_id={:c} AND record_id={:r} AND status='attached'").Bind(dbx.Params{"c": r.Collection().Id, "r": r.Id}).All(&refs)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			field := r.Collection().Fields.GetById(ref.Field)
			if deleting || field == nil || !slices.Contains(r.GetStringSlice(field.GetName()), ref.ID) {
				if err := detachAsset(tx, ref.ID); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func trackAssetFields(e *core.CollectionEvent, deleting bool) error {
	if !syncCollection(e.Collection) {
		return e.Next()
	}
	app := e.App
	old, err := app.FindCollectionByNameOrId(e.Collection.Id)
	if err != nil {
		return err
	}
	var affected []string
	for _, field := range old.Fields {
		if _, ok := field.(*core.FileField); !ok {
			continue
		}
		if _, retained := e.Collection.Fields.GetById(field.GetId()).(*core.FileField); deleting || !retained {
			affected = append(affected, field.GetId())
		}
	}
	if len(affected) == 0 {
		return e.Next()
	}
	return app.RunInTransaction(func(tx core.App) error {
		e.App = tx
		defer func() { e.App = app }()
		if err := e.Next(); err != nil {
			return err
		}
		for _, field := range affected {
			_, err := tx.DB().NewQuery("UPDATE _pebble_assets SET status='detached',due={:due} WHERE collection_id={:c} AND field_id={:f} AND status='attached'").Bind(dbx.Params{"due": time.Now().Add(assetRetention).Unix(), "c": old.Id, "f": field}).Execute()
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// Dashboard uploads write objects before the surrounding database transaction
// commits. Keep an environment-local marker across rollbacks and crashes so
// recovery never needs to enumerate or delete unrelated objects in a shared bucket.
func journalAsset(tx core.App, id string) error {
	dir := filepath.Join(tx.DataDir(), "asset-journal")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	marker := filepath.Join(dir, id)
	file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	tx.TxInfo().OnComplete(func(txErr error) error {
		if txErr == nil {
			if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
				tx.Logger().Warn("附件日志清理失败", "error", err)
			}
		}
		return nil
	})
	return nil
}

func recoverAssetJournal(ctx context.Context, app core.App, cutoff time.Time) error {
	dir := filepath.Join(app.DataDir(), "asset-journal")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !entry.Type().IsRegular() || !assetPattern.MatchString(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.ModTime().After(cutoff) {
			continue
		}
		// A crash between COMMIT and marker removal must preserve the live row.
		_, err = app.DB().NewQuery(`INSERT INTO _pebble_assets
            (id,collection_id,record_id,field_id,owner,name,size,checksum,created_at,status,due)
            VALUES ({:id},'','','','','',0,'',{:created},'deleting',1)
            ON CONFLICT(id) DO NOTHING`).Bind(dbx.Params{"id": entry.Name(), "created": info.ModTime().Unix()}).Execute()
		if err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func cleanupAssets(ctx context.Context, app core.App) error {
	if err := recoverAssetJournal(ctx, app, time.Now().Add(-assetExpiry)); err != nil {
		app.Logger().Error("附件日志恢复失败", "error", err)
	}
	var jobs []struct {
		ID       string `db:"id"`
		Attempts int    `db:"attempts"`
	}
	now := time.Now().Unix()
	err := app.DB().NewQuery("SELECT id,attempts FROM _pebble_assets WHERE due>0 AND due<={:now} ORDER BY due LIMIT 100").Bind(dbx.Params{"now": now}).All(&jobs)
	if err != nil || len(jobs) == 0 {
		return err
	}
	fs, err := app.NewFilesystem()
	if err != nil {
		return err
	}
	defer fs.Close()
	fs.SetContext(ctx)
	for _, job := range jobs {
		if !assetPattern.MatchString(job.ID) {
			continue
		}
		p := dbx.Params{"id": job.ID, "now": now, "lease": now + 600}
		res, err := app.DB().NewQuery("UPDATE _pebble_assets SET status='deleting',due={:lease} WHERE id={:id} AND status!='attached' AND due>0 AND due<={:now}").Bind(p).Execute()
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			continue
		}
		failure := errors.Join(fs.DeletePrefix(core.FileDirectory("", job.ID) + "/")...)
		if err := os.Remove(partialFile(app, job.ID)); err != nil && !os.IsNotExist(err) {
			failure = errors.Join(failure, err)
		}
		if failure != nil {
			_, err = app.DB().NewQuery("UPDATE _pebble_assets SET attempts=attempts+1,last_error={:error},due={:retry} WHERE id={:id}").Bind(dbx.Params{"id": job.ID, "error": failure.Error(), "retry": now + (60 << min(job.Attempts, 10))}).Execute()
		} else {
			_, err = app.DB().NewQuery("DELETE FROM _pebble_assets WHERE id={:id} AND status='deleting'").Bind(dbx.Params{"id": job.ID}).Execute()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

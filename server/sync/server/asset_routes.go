package syncserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/filesystem"
	"github.com/pocketbase/dbx"
	"pebble/server/auth"
)

type assetAPI struct {
	store *Store
	auth  *auth.Service
	locks [64]sync.Mutex
}

func bindAssets(ctx context.Context, wg *sync.WaitGroup, e *core.ServeEvent, authentication *auth.Service, store *Store) {
	api := &assetAPI{auth: authentication, store: store}
	e.Router.POST("/sync/asset", api.upload).Bind(authentication.Middleware(true))
	e.Router.POST("/sync/asset-urls", api.urls).Bind(authentication.Middleware(false))
	e.Router.GET("/api/assets/v1/{id}", api.download)
	save := func(event *core.RecordEvent) error { return trackAssets(event, false) }
	e.App.OnRecordCreateExecute().BindFunc(save)
	e.App.OnRecordUpdateExecute().BindFunc(save)
	e.App.OnRecordDeleteExecute().BindFunc(func(event *core.RecordEvent) error { return trackAssets(event, true) })
	e.App.OnCollectionDeleteExecute().BindFunc(func(event *core.CollectionEvent) error { return trackAssetFields(event, true) })
	e.App.OnCollectionUpdateExecute().BindFunc(func(event *core.CollectionEvent) error { return trackAssetFields(event, false) })
	wg.Go(func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			if err := cleanupAssets(ctx, e.App); err != nil {
				e.App.Logger().Error("附件回收失败", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

type chunkHeader struct {
	ID         string `json:"id"`
	Collection string `json:"collection"`
	Record     string `json:"record"`
	Field      string `json:"field"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	Checksum   string `json:"checksum"`
	Offset     int64  `json:"offset"`
}

func (h chunkHeader) valid() bool {
	if !assetPattern.MatchString(h.ID) || h.Size < 1 || h.Offset < 0 || h.Offset > h.Size ||
		len(h.Name) > 255 || h.Name == "" || strings.ContainsAny(h.Name, "/\\\r\n\x00") ||
		h.Record == "" || len(h.Record) > 255 || len(h.Checksum) != 64 {
		return false
	}
	_, err := hex.DecodeString(h.Checksum)
	return err == nil
}

// A new upload must target a writable, synchronized collection. Rules that
// depend on other submitted fields can only be evaluated at record commit.
func (api *assetAPI) authorizeUpload(e *core.RequestEvent, col *core.Collection, h chunkHeader) error {
	plan, err := api.store.uploadPlan(e.App)
	if err != nil {
		return err
	}
	if !syncWritesEnabled(plan, col.Name) {
		return rejectedUpload("SYNC_DISABLED", "集合未启用同步")
	}
	r, err := e.App.FindRecordById(col, h.Record)
	if errors.Is(err, sql.ErrNoRows) {
		if col.CreateRule == nil {
			return rejectedUpload("FORBIDDEN", "集合禁止创建")
		}
		return nil
	}
	if err != nil {
		return err
	}
	if col.UpdateRule != nil && strings.Contains(*col.UpdateRule, "@request.body") {
		return nil
	}
	info := &core.RequestInfo{Auth: e.Auth, Method: http.MethodPatch}
	allowed, err := e.App.CanAccessRecord(r, info, col.UpdateRule)
	if err != nil {
		return err
	}
	if !allowed {
		return rejectedUpload("FORBIDDEN", "集合禁止修改")
	}
	return nil
}

func assetError(e *core.RequestEvent, code, message string) error {
	return e.JSON(422, map[string]string{"code": code, "message": message})
}

// Each signed request contains one JSON header line followed by a raw chunk.
// An empty chunk probes the durable offset after a lost response or restart.
func (api *assetAPI) upload(e *core.RequestEvent) error {
	raw, err := io.ReadAll(http.MaxBytesReader(e.Response, e.Request.Body, 2<<20))
	if err != nil {
		return err
	}
	head, body, ok := bytes.Cut(raw, []byte{'\n'})
	var h chunkHeader
	if !ok || len(head) > 4096 || json.Unmarshal(head, &h) != nil || !h.valid() {
		return assetError(e, "INVALID_ASSET", "附件参数无效")
	}
	col, err := e.App.FindCollectionByNameOrId(h.Collection)
	if err != nil || !syncCollection(col) || col.Name != h.Collection {
		return assetError(e, "INVALID_COLLECTION", "集合不可用")
	}
	f, ok := col.Fields.GetByName(h.Field).(*core.FileField)
	if !ok || f.Hidden || h.Size > fileLimit(f) {
		return assetError(e, "INVALID_ASSET", "附件字段无效或超出大小限制")
	}
	lock := &api.locks[h.ID[3]%64]
	lock.Lock()
	defer lock.Unlock()
	reply := func(n int64) error { return e.JSON(200, map[string]int64{"offset": n}) }
	a, err := readAsset(e.App, h.ID)
	now := time.Now()
	due := now.Add(assetExpiry).Unix()
	if errors.Is(err, sql.ErrNoRows) {
		if err := api.authorizeUpload(e, col, h); err != nil {
			var rejection *MutationError
			if errors.As(err, &rejection) {
				return assetError(e, rejection.Code, rejection.Message)
			}
			return err
		}
		a = asset{ID: h.ID, Collection: col.Id, Record: h.Record, Field: f.Id, Name: h.Name, Size: h.Size, Checksum: h.Checksum, Owner: e.Auth.Id, Metadata: "{}", Created: now.Unix(), Status: "uploading", Due: due}
		if err := reserveAsset(e.App, a); err != nil {
			if errors.Is(err, errAssetQuota) {
				return assetError(e, "ASSET_QUOTA", "超出当前账号的附件暂存限额")
			}
			return err
		}
	} else if err != nil {
		return err
	}
	if a.Owner != e.Auth.Id || a.Collection != col.Id || a.Record != h.Record || a.Field != f.Id || a.Checksum != h.Checksum || a.Size != h.Size || a.Name != h.Name {
		return assetError(e, "ASSET_CONFLICT", "附件标识已被使用")
	}
	if a.Status == "attached" || a.Status == "detached" {
		return reply(a.Size)
	}
	if a.Status == "deleting" {
		return e.JSON(503, map[string]string{"code": "ASSET_BUSY"})
	}
	result, err := e.App.DB().NewQuery("UPDATE _pebble_assets SET due={:due} WHERE id={:id} AND status IN ('uploading','uploaded')").Bind(dbx.Params{"id": a.ID, "due": due}).Execute()
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return e.JSON(503, map[string]string{"code": "ASSET_BUSY"})
	}
	if a.Status == "uploaded" {
		return reply(a.Size)
	}
	path := partialFile(e.App, h.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	n, err := writeChunk(path, h, body)
	if err != nil {
		return err
	}
	if n < h.Size {
		return reply(n)
	}
	file, err := filesystem.NewFileFromPath(path)
	if err != nil {
		return err
	}
	file.Name, file.OriginalName = a.ID, a.Name
	hash, kind, metadata, err := inspectAsset(file)
	if err != nil {
		return err
	}
	if hash != a.Checksum || !allowedMime(f, kind) {
		if err := os.Remove(path); err != nil {
			return err
		}
		return assetError(e, "INVALID_ASSET", "附件校验失败或 MIME 类型不符合要求")
	}
	fs, err := e.App.NewFilesystem()
	if err != nil {
		return err
	}
	defer fs.Close()
	fs.SetContext(e.Request.Context())
	if err := fs.UploadFile(file, assetKey(a.ID)); err != nil {
		return err
	}
	_, err = e.App.DB().NewQuery("UPDATE _pebble_assets SET status='uploaded',mime={:mime},metadata={:meta} WHERE id={:id} AND status='uploading'").Bind(dbx.Params{"id": a.ID, "mime": kind, "meta": metadata}).Execute()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		e.App.Logger().Warn("暂存文件清理失败", "error", err)
	}
	return reply(n)
}

func writeChunk(path string, h chunkHeader, chunk []byte) (int64, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if stat.Size() != h.Offset || len(chunk) == 0 {
		return stat.Size(), nil
	}
	if int64(len(chunk)) > h.Size-h.Offset {
		return 0, fmt.Errorf("asset chunk beyond declared size")
	}
	n, err := file.WriteAt(chunk, h.Offset)
	if err != nil {
		return 0, err
	}
	return h.Offset + int64(n), file.Sync()
}

func accessibleAsset(e *core.RequestEvent, id string, user *core.Record) (asset, bool, bool) {
	a, err := readAsset(e.App, id)
	if err != nil || a.Status != "attached" {
		return asset{}, false, false
	}
	r, err := e.App.FindRecordById(a.Collection, a.Record)
	if err != nil {
		return asset{}, false, false
	}
	f, ok := r.Collection().Fields.GetById(a.Field).(*core.FileField)
	if !ok || f.Hidden || !slices.Contains(r.GetStringSlice(f.Name), id) {
		return asset{}, false, false
	}
	if f.Protected {
		if user == nil {
			return asset{}, false, false
		}
		info := &core.RequestInfo{Auth: user, Method: http.MethodGet, Context: core.RequestInfoContextProtectedFile}
		if allowed, err := e.App.CanAccessRecord(r, info, r.Collection().ViewRule); err != nil || !allowed {
			return asset{}, false, false
		}
	}
	return a, f.Protected, true
}

func (api *assetAPI) urls(e *core.RequestEvent) error {
	var ids []string
	if err := decode(e, &ids); err != nil || len(ids) > 100 {
		return assetError(e, "INVALID_ASSET", "每次最多获取 100 个地址")
	}
	result := map[string]string{}
	for _, id := range ids {
		if !assetPattern.MatchString(id) {
			return e.NotFoundError("", nil)
		}
		_, private, ok := accessibleAsset(e, id, e.Auth)
		if !ok {
			return e.NotFoundError("", nil)
		}
		if private {
			result[id] = api.auth.AssetQuery(e.Get("authSession").(auth.Session), id)
		} else {
			result[id] = ""
		}
	}
	return e.JSON(200, result)
}

func (api *assetAPI) download(e *core.RequestEvent) error {
	id := e.Request.PathValue("id")
	if !assetPattern.MatchString(id) {
		return e.NotFoundError("", nil)
	}
	a, _, ok := accessibleAsset(e, id, api.auth.AssetActor(e, id))
	if !ok {
		return e.NotFoundError("", nil)
	}
	fs, err := e.App.NewFilesystem()
	if err != nil {
		return err
	}
	defer fs.Close()
	e.Response.Header().Set("Cache-Control", "private, no-store")
	e.Response.Header().Set("X-Content-Type-Options", "nosniff")
	disposition := "attachment"
	if strings.HasPrefix(a.Mime, "image/") || strings.HasPrefix(a.Mime, "audio/") || strings.HasPrefix(a.Mime, "video/") {
		disposition = "inline"
	}
	e.Response.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": a.Name}))
	if err := fs.Serve(e.Response, e.Request, assetKey(id), id); err != nil {
		return e.NotFoundError("", err)
	}
	return nil
}

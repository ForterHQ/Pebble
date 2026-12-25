package syncserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"pebble/server/auth"
	"pebble/server/storage/tursodb"
	"pebble/server/sync/protocol"
	"pebble/server/sync/streams"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/forms"
	"github.com/pebble/pebble/tools/types"
	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
)

var clientIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

const CreatedByField = "_created_by"

type MutationError struct {
	Code    string
	Message string
	Fields  []mutationIssue
}

type mutationIssue struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *MutationError) Error() string { return e.Message }

func principal(info *core.RequestInfo) string {
	return info.Auth.Collection().Id + ":" + info.Auth.Id
}

func digest(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func decode(e *core.RequestEvent, dst any) error {
	return decodeBody(e, dst, false)
}

func decodeBody(e *core.RequestEvent, dst any, allowAdditional bool) error {
	raw, err := io.ReadAll(http.MaxBytesReader(e.Response, e.Request.Body, syncproto.MaxUploadBytes))
	if err != nil {
		return err
	}
	e.Request.Body = io.NopCloser(bytes.NewReader(raw))
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if !allowAdditional {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("请求必须只包含一个 JSON 对象")
	}
	return nil
}

func Bind(e *core.ServeEvent, authentication *auth.Service, input []byte) error {
	path := filepath.Join(e.App.DataDir(), "data.db")
	db, err := tursodb.OpenInternal(path)
	if err != nil {
		return err
	}
	store := Store{DB: db}
	if err := store.Init(context.Background()); err != nil {
		db.Close()
		return err
	}
	configuredErr, err := store.initializeConfig(context.Background(), e.App.Logger(), input)
	if err != nil {
		db.Close()
		return err
	}
	snapshotDB, err := tursodb.OpenInternal(path)
	if err != nil {
		db.Close()
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	bindAssets(ctx, &workers, e, authentication, &store)
	wakeRecord := func(e *core.RecordEvent) error {
		if syncCollection(e.Record.Collection()) {
			store.notifySource()
		}
		return e.Next()
	}
	wakeCollection := func(e *core.CollectionEvent) error {
		store.notifySource()
		return e.Next()
	}
	e.App.OnRecordAfterCreateSuccess().BindFunc(wakeRecord)
	e.App.OnRecordAfterUpdateSuccess().BindFunc(wakeRecord)
	e.App.OnRecordAfterDeleteSuccess().BindFunc(wakeRecord)
	e.App.OnCollectionAfterCreateSuccess().BindFunc(wakeCollection)
	e.App.OnCollectionAfterUpdateSuccess().BindFunc(wakeCollection)
	e.App.OnCollectionAfterDeleteSuccess().BindFunc(wakeCollection)
	for _, r := range []Replicator{
		{store: &store, status: active},
		{store: &store, status: processing, source: snapshotDB},
	} {
		workers.Go(func() { r.run(ctx, e.App.Logger()) })
	}
	workers.Go(func() { store.runMaintenance(ctx, e.App.Logger(), time.Minute) })
	e.App.OnTerminate().BindFunc(func(te *core.TerminateEvent) error {
		cancel()
		workers.Wait()
		return errors.Join(snapshotDB.Close(), db.Close(), te.Next())
	})
	store.bindConfigRoutes(e, input, configuredErr)

	e.Router.POST("/sync/stream", func(re *core.RequestEvent) error {
		var request struct {
			syncproto.Request
			ClientSchema *clientSchema `json:"client_schema"`
		}
		if err := decode(re, &request); err != nil || (request.ClientID != "" && !clientIDPattern.MatchString(request.ClientID)) {
			return re.BadRequestError("同步请求无效", nil)
		}
		for _, bucket := range request.Buckets {
			if bucket.After < 0 || len(bucket.Bucket) > 16384 {
				return re.BadRequestError("桶游标无效", nil)
			}
		}
		for _, sub := range request.Streams.Subscriptions {
			if sub.Priority != nil && (*sub.Priority < 0 || *sub.Priority > 3) {
				return re.BadRequestError("同步流优先级无效", nil)
			}
		}
		info, err := re.RequestInfo()
		if err != nil {
			return err
		}
		if err := store.checkPublishedSchema(re.Request.Context(), request.ClientSchema); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return configError(re, http.StatusServiceUnavailable, "SYNC_CONFIG_UNAVAILABLE", "当前环境的同步规则尚未发布", "")
			}
			return re.JSON(http.StatusUnprocessableEntity, map[string]string{"code": "SYNC_SCHEMA_MISMATCH", "message": err.Error()})
		}
		session := re.Get("authSession").(auth.Session)
		err = store.Stream(re.Request.Context(), principal(info), request.Request, func() (map[string]any, int64, error) {
			claims, expiry, err := authentication.SyncClaims(re.App, re.Request.Header.Get("Authorization"), session.KeyID)
			if err != nil {
				return nil, 0, err
			}
			if claims == nil {
				return nil, 0, ErrSessionEnded
			}
			return claims, expiry, nil
		}, re.Response, streamContentType(strings.Join(re.Request.Header.Values("Accept"), ",")),
			streamEncoding(strings.Join(re.Request.Header.Values("Accept-Encoding"), ",")))
		if errors.Is(err, ErrSessionEnded) && !re.Written() {
			return re.UnauthorizedError("登录会话已结束", nil)
		}
		if errors.Is(err, errReplicaUnavailable) && !re.Written() {
			return configError(re, http.StatusInternalServerError, "SYNC_CONFIG_UNAVAILABLE", "当前环境的同步数据尚未就绪", "")
		}
		var lookupLimit streams.ParameterLookupLimitError
		if !re.Written() && (errors.Is(err, streams.ErrTooManyBuckets) ||
			errors.Is(err, streams.ErrTooManyParameterResults) || errors.As(err, &lookupLimit)) {
			return configError(re, http.StatusBadRequest, "SYNC_REQUEST_INVALID", err.Error(), "")
		}
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, ErrSessionEnded) {
			re.App.Logger().Warn("同步流异常结束", "error", err.Error())
			if !re.Written() {
				return re.InternalServerError("同步流暂不可用", nil)
			}
		}
		return nil
	}).Bind(authentication.Middleware(false))

	e.Router.POST("/sync/checkpoint-request", func(re *core.RequestEvent) error {
		var request syncproto.CheckpointRequest
		if err := decode(re, &request); err != nil || request.ID <= 0 || !clientIDPattern.MatchString(request.ClientID) {
			return re.BadRequestError("写检查点请求无效", nil)
		}
		info, err := re.RequestInfo()
		if err != nil {
			return err
		}
		request.ID, err = store.RequestCheckpoint(re.Request.Context(), principal(info), request.ClientID, request.ID)
		if err != nil {
			if re.Request.Context().Err() == nil {
				re.App.Logger().Warn("申请写入检查点失败", "error", err)
			}
			return re.InternalServerError("无法创建写检查点", err)
		}
		return re.JSON(http.StatusOK, syncproto.CheckpointResponse{Data: syncproto.CheckpointAcceptance{ID: request.ID}})
	}).Bind(authentication.Middleware(false))

	e.Router.POST("/sync/upload", func(re *core.RequestEvent) error {
		var upload syncproto.Upload
		err := decode(re, &upload)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return re.JSON(http.StatusRequestEntityTooLarge, map[string]string{"code": "TRANSACTION_TOO_LARGE", "message": syncproto.ErrUploadTooLarge.Error()})
		}
		if err != nil || !clientIDPattern.MatchString(upload.ClientID) ||
			upload.TxID <= 0 || len(upload.Entries) == 0 {
			return re.BadRequestError("上传事务无效", nil)
		}
		info, err := re.RequestInfo()
		if err != nil {
			return err
		}
		err = store.uploadCRUD(re.App, info, upload)
		var rejected *MutationError
		switch {
		case errors.As(err, &rejected):
			return re.JSON(http.StatusUnprocessableEntity, map[string]any{"code": rejected.Code, "message": rejected.Message, "fields": rejected.Fields})
		case err != nil:
			re.App.Logger().Error("同步上传失败", "error", err.Error())
			return re.InternalServerError("上传事务暂不可用", nil)
		default:
			return re.NoContent(http.StatusNoContent)
		}
	}).Bind(authentication.MiddlewareWithBodyLimit(true, syncproto.MaxUploadBytes))
	return nil
}

func streamContentType(accept string) string {
	type preference struct {
		quality     float64
		specificity int
		position    int
	}
	contentTypes := []string{syncproto.NDJSONContentType, syncproto.BSONContentType}
	best := []preference{{specificity: -1}, {specificity: -1}}
	for position, part := range strings.Split(accept, ",") {
		mediaType, parameters, err := mime.ParseMediaType(part)
		if err != nil {
			continue
		}
		quality := 1.0
		if q, exists := parameters["q"]; exists {
			quality, err = strconv.ParseFloat(q, 64)
			if err != nil || !(quality >= 0 && quality <= 1) {
				continue
			}
		}
		for i, contentType := range contentTypes {
			specificity := 2
			switch mediaType {
			case "*/*":
				specificity = 0
			case "application/*":
				specificity = 1
			case contentType:
			default:
				continue
			}
			current := best[i]
			if specificity > current.specificity || (specificity == current.specificity && quality > current.quality) {
				best[i] = preference{quality: quality, specificity: specificity, position: position}
			}
		}
	}
	ndjson, bson := best[0], best[1]
	if bson.quality > 0 && (bson.quality > ndjson.quality || (bson.quality == ndjson.quality &&
		(bson.specificity > ndjson.specificity || (bson.specificity == ndjson.specificity && bson.position < ndjson.position)))) {
		return syncproto.BSONContentType
	}
	return syncproto.NDJSONContentType
}

func syncCollection(col *core.Collection) bool {
	return col != nil && col.IsBase() && !col.System && col.Name != "users" &&
		!strings.HasPrefix(col.Name, "_") && !strings.HasPrefix(col.Name, "sync_")
}

func (s *Store) uploadPlan(app core.App) (*streams.Plan, error) {
	var config syncConfig
	err := app.DB().NewQuery("SELECT id,status,digest,content,rule_mapping FROM _pebble_sync_sync_configs WHERE status IN ('ACTIVE','ERRORED')").One(&config)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, rejectedUpload("SYNC_DISABLED", "当前环境尚未启用同步")
	}
	if err != nil {
		return nil, err
	}
	return s.planForConfig(config, active)
}

func (s *Store) uploadCRUD(app core.App, info *core.RequestInfo, batch syncproto.Upload) error {
	return app.RunInTransaction(func(tx core.App) error {
		values := dbx.Params{"principal": principal(info), "client": batch.ClientID, "tx": batch.TxID, "digest": digest(batch.Entries)}
		// Claim the receipt before reading collection rules or records so the
		// transaction starts as a writer. A rejection rolls back the receipt
		// together with the uploaded mutations.
		result, err := tx.DB().NewQuery(`INSERT INTO _pebble_sync_uploads VALUES ({:principal},{:client},{:tx},{:digest})
			ON CONFLICT(principal,client_id,tx_id) DO NOTHING`).Bind(values).Execute()
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if inserted == 0 {
			var receipt string
			if err := tx.DB().NewQuery(`SELECT digest FROM _pebble_sync_uploads WHERE principal={:principal} AND client_id={:client} AND tx_id={:tx}`).Bind(values).Row(&receipt); err != nil {
				return err
			}
			if receipt != values["digest"] {
				return rejectedUpload("TRANSACTION_REUSED", "上传事务 ID 已用于其他记录")
			}
			return nil
		}
		plan, err := s.uploadPlan(tx)
		if err != nil {
			return err
		}
		for index, entry := range batch.Entries {
			var err error
			if !syncWritesEnabled(plan, entry.Table) {
				err = rejectedUpload("SYNC_DISABLED", "集合未启用同步："+entry.Table)
			} else {
				err = applyCRUD(tx, info, entry)
			}
			var rejection *MutationError
			if errors.As(err, &rejection) {
				path := fmt.Sprintf("mutations[%d]", index)
				if len(rejection.Fields) == 0 {
					rejection.Fields = []mutationIssue{{Path: path, Code: rejection.Code, Message: rejection.Message}}
				} else {
					for i := range rejection.Fields {
						rejection.Fields[i].Path = path + "." + rejection.Fields[i].Path
					}
				}
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func syncWritesEnabled(plan *streams.Plan, table string) bool {
	for pattern, queries := range plan.Tables {
		if !matchesSyncTable(pattern, table) {
			continue
		}
		for _, query := range queries {
			if projectsTable(query, table) {
				return true
			}
		}
	}
	return false
}

func rejectedUpload(code, message string) error { return &MutationError{Code: code, Message: message} }

// The mobile SDKs store structured values as SQLite TEXT. Preserve raw JSON tokens
// for JSONField, which also accepts strings from multipart forms.
func decodeUploadField(field core.Field, value json.RawMessage) (any, error) {
	if enum, ok := field.(*core.SelectField); ok {
		decoder := json.NewDecoder(bytes.NewReader(value))
		decoder.UseNumber()
		var input any
		if err := decoder.Decode(&input); err != nil {
			return nil, err
		}
		if enum.IsMultiple() && input == nil {
			return nil, errors.New("应提交枚举编码数组，使用 [] 清空")
		}
		return enum.PrepareValue(nil, input)
	}
	multi, _ := field.(core.MultiValuer)
	multiple := multi != nil && multi.IsMultiple()
	if field.Type() == core.FieldTypeJSON || field.Type() == core.FieldTypeGeoPoint || multiple {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, nil
		}
		var document string
		if err := json.Unmarshal(value, &document); err != nil || !json.Valid([]byte(document)) {
			return nil, errors.New("应提交合法的 JSON 文本")
		}
		document = strings.TrimSpace(document)
		switch {
		case multiple:
			var items []string
			if document[0] != '[' || json.Unmarshal([]byte(document), &items) != nil {
				return nil, errors.New("应提交字符串数组")
			}
			for _, item := range items {
				if item == "" {
					return nil, errors.New("字符串数组不能包含空值")
				}
			}
			return items, nil
		case field.Type() == core.FieldTypeGeoPoint:
			var point struct {
				Lon *float64 `json:"lon"`
				Lat *float64 `json:"lat"`
			}
			if err := json.Unmarshal([]byte(document), &point); err != nil || point.Lon == nil || point.Lat == nil {
				return nil, errors.New("应提交包含 lon 和 lat 的对象")
			}
			return types.GeoPoint{Lon: *point.Lon, Lat: *point.Lat}, nil
		default:
			return types.JSONRaw(document), nil
		}
	}
	var decoded any
	err := json.Unmarshal(value, &decoded)
	return decoded, err
}

func applyCRUD(app core.App, info *core.RequestInfo, entry syncproto.Entry) error {
	if entry.ID == "" || len(entry.ID) > 255 || (entry.Op != "PUT" && entry.Op != "PATCH" && entry.Op != "DELETE" && entry.Op != "INSERT" && entry.Op != "UPSERT" && entry.Op != "UPDATE") ||
		(entry.Op == "DELETE" && len(entry.Data) != 0) {
		return rejectedUpload("INVALID_CRUD", "CRUD 操作无效")
	}
	col, err := app.FindCollectionByNameOrId(entry.Table)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (!syncCollection(col) || col.Name != entry.Table)) {
		return rejectedUpload("INVALID_COLLECTION", "无效的同步集合")
	}
	if err != nil {
		return err
	}
	data := make(map[string]any, len(entry.Data))
	for name, value := range entry.Data {
		f := col.Fields.GetByName(name)
		if f == nil || name == "id" || name == CreatedByField || f.GetHidden() || f.Type() == "password" || f.Type() == "autodate" {
			return &MutationError{Code: "INVALID_FIELD", Message: "不允许写入字段：" + name, Fields: []mutationIssue{{Path: "values." + name, Code: "INVALID_FIELD", Message: "不允许写入该字段"}}}
		}
		if number, ok := f.(*core.NumberField); ok && number.RelationCount {
			return rejectedUpload("INVALID_FIELD", "关联计数为只读字段："+name)
		}
		decoded, err := decodeUploadField(f, value)
		if err != nil {
			return &MutationError{Code: "INVALID_FIELD", Message: fmt.Sprintf("字段 %s：%v", name, err), Fields: []mutationIssue{{Path: "values." + name, Code: "INVALID_VALUE", Message: err.Error()}}}
		}
		data[name] = decoded
	}
	r, err := app.FindRecordById(col, entry.ID)
	create := errors.Is(err, sql.ErrNoRows)
	if err != nil && !create {
		return err
	}
	if !create && entry.Op == "INSERT" {
		return rejectedUpload("RECORD_CONFLICT", "新增记录的 ID 已存在")
	}
	if create && entry.Op == "UPDATE" {
		return rejectedUpload("RECORD_UNAVAILABLE", "要更新的记录不存在或已删除")
	}
	if (create && entry.Op != "PUT" && entry.Op != "INSERT" && entry.Op != "UPSERT") ||
		((entry.Op == "PATCH" || entry.Op == "UPDATE") && len(data) == 0) {
		return nil
	}
	req := *info
	req.Body = data
	rule := col.UpdateRule
	req.Method = http.MethodPatch
	if entry.Op == "DELETE" {
		rule = col.DeleteRule
		req.Method = http.MethodDelete
	}
	if create {
		rule = col.CreateRule
		req.Method = http.MethodPost
		r = core.NewRecord(col)
		r.Id = entry.ID
		r.Set(CreatedByField, info.Auth.Id)
	}
	if !create {
		allowed, err := app.CanAccessRecord(r, &req, rule)
		if err != nil {
			return err
		}
		if !allowed {
			return rejectedUpload("FORBIDDEN", "集合规则拒绝修改")
		}
	} else if rule == nil && !info.HasSuperuserAuth() {
		return rejectedUpload("FORBIDDEN", "集合规则拒绝创建")
	}
	if len(entry.MergeRelations) > 0 {
		if create || entry.Op != "UPDATE" {
			return rejectedUpload("INVALID_FIELD", "只有更新操作可以合并关联")
		}
		if err := mergeRelations(r, entry, data); err != nil {
			return err
		}
	}
	if !create && len(entry.Preconditions) > 0 {
		if err := checkModelFields(r, entry, data); err != nil {
			return err
		}
	}
	if entry.Op == "DELETE" {
		return app.Delete(r)
	}
	if err := prepareAssets(app, r, info.Auth.Id, data, entry.Old); err != nil {
		return err
	}
	// Append/remove resolves against the latest list. A rule on the body must
	// also allow that resolved value, even if the client sent a stale list.
	if !create && (len(entry.Old) > 0 || len(entry.MergeRelations) > 0) && rule != nil && strings.Contains(*rule, "@request.body") {
		allowed, err := app.CanAccessRecord(r, &req, rule)
		if err != nil {
			return err
		}
		if !allowed {
			return rejectedUpload("FORBIDDEN", "集合规则拒绝修改")
		}
	}
	form := forms.NewRecordUpsert(app, r)
	form.Load(data)
	if err := form.Submit(); err != nil {
		var rejected validation.Errors
		if errors.As(err, &rejected) {
			fields := make([]mutationIssue, 0, len(rejected))
			for field, issue := range rejected {
				code := "VALIDATION_FAILED"
				var coded validation.Error
				if errors.As(issue, &coded) {
					code = coded.Code()
				}
				fields = append(fields, mutationIssue{Path: "values." + field, Code: code, Message: issue.Error()})
			}
			sort.Slice(fields, func(i, j int) bool { return fields[i].Path < fields[j].Path })
			return &MutationError{Code: "VALIDATION_FAILED", Message: err.Error(), Fields: fields}
		}
		return err
	}
	if create {
		allowed, err := app.CanAccessRecord(r, &req, rule)
		if err != nil {
			return err
		}
		if !allowed {
			return rejectedUpload("FORBIDDEN", fmt.Sprintf("集合 %s 的规则拒绝创建", col.Name))
		}
	}
	return nil
}

// Use the same field normalization for the baseline, current record and edit.
// This also compares writes made through the dashboard, REST and cloud methods.
// 对显式的追加和移除操作按集合差合并，整列替换仍走字段版本校验。
func mergeRelations(record *core.Record, entry syncproto.Entry, data map[string]any) error {
	for _, name := range entry.MergeRelations {
		field, ok := record.Collection().Fields.GetByName(name).(*core.RelationField)
		raw, hasBase := entry.Preconditions[name]
		desired, hasValue := data[name].([]string)
		if !ok || !field.IsMultiple() || !hasBase || !hasValue {
			return rejectedUpload("INVALID_FIELD", "无效的多关联修改："+name)
		}
		original, err := decodeUploadField(field, raw)
		base, ok := original.([]string)
		if err != nil || !ok {
			return rejectedUpload("INVALID_FIELD", "无效的多关联版本："+name)
		}
		retained := make(map[string]bool, len(desired))
		for _, id := range desired {
			retained[id] = true
		}
		existed := make(map[string]bool, len(base))
		for _, id := range base {
			existed[id] = true
		}
		current := record.GetStringSlice(name)
		seen := make(map[string]bool, len(current))
		merged := make([]string, 0, len(current))
		for _, id := range current {
			if !existed[id] || retained[id] {
				seen[id] = true
				merged = append(merged, id)
			}
		}
		for _, id := range desired {
			if !existed[id] && !seen[id] {
				merged = append(merged, id)
				seen[id] = true
			}
		}
		data[name] = merged
		delete(entry.Preconditions, name)
	}
	return nil
}

func checkModelFields(record *core.Record, entry syncproto.Entry, data map[string]any) error {
	var conflicts []mutationIssue
	for name, raw := range entry.Preconditions {
		field := record.Collection().Fields.GetByName(name)
		next, changing := data[name]
		if field == nil || field.GetHidden() || field.Type() == "password" || field.Type() == "file" || (!changing && entry.Op != "DELETE") {
			return rejectedUpload("INVALID_FIELD", "无效的字段版本："+name)
		}
		base, err := decodeUploadField(field, raw)
		if err != nil {
			return rejectedUpload("INVALID_FIELD", "无法解析字段版本："+name)
		}
		current := record.GetRaw(name)
		if sameModelValue(field, record, current, base) || (changing && sameModelValue(field, record, current, next)) {
			continue
		}
		conflicts = append(conflicts, mutationIssue{Path: "values." + name, Code: "FIELD_CONFLICT", Message: "该字段已修改，请重新加载后合并"})
	}
	if len(conflicts) == 0 {
		return nil
	}
	sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].Path < conflicts[j].Path })
	return &MutationError{Code: "FIELD_CONFLICT", Message: "其他操作已修改同一字段", Fields: conflicts}
}

func sameModelValue(field core.Field, record *core.Record, current, candidate any) bool {
	next, err := field.PrepareValue(record, candidate)
	if err != nil {
		return false
	}
	a, err := json.Marshal(current)
	if err != nil {
		return false
	}
	b, err := json.Marshal(next)
	if err != nil {
		return false
	}
	if bytes.Equal(a, b) {
		return true
	}
	if field.Type() != core.FieldTypeJSON && field.Type() != core.FieldTypeGeoPoint {
		return false
	}
	normalize := func(raw []byte) []byte {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var value any
		if d.Decode(&value) != nil {
			return raw
		}
		result, _ := json.Marshal(value)
		return result
	}
	return bytes.Equal(normalize(a), normalize(b))
}

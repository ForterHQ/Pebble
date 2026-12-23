package cloudmethods

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/forms"
	"github.com/pebble/pebble/tools/search"
	"github.com/pebble/pebble/tools/security"
	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
)

type dbFilter struct {
	Op       string          `json:"op"`
	Field    string          `json:"field,omitempty"`
	Value    json.RawMessage `json:"value,omitempty"`
	Children []dbFilter      `json:"children,omitempty"`
}

type dbChange struct {
	ID    string         `json:"id"`
	Patch map[string]any `json:"patch"`
}

type dbRequest struct {
	Table     string           `json:"table"`
	Op        string           `json:"op"`
	Fields    []string         `json:"fields"`
	Filters   []dbFilter       `json:"filters"`
	Rows      []map[string]any `json:"rows"`
	Patch     map[string]any   `json:"patch"`
	Changes   []dbChange       `json:"changes"`
	Returning []string         `json:"returning"`
	Order     []dbOrder        `json:"order,omitempty"`
	Limit     int              `json:"limit"`
	Cursor    string           `json:"cursor"`
	Expands   []dbExpand       `json:"expands,omitempty"`
}

type mutationResult struct {
	Affected int              `json:"affected"`
	Rows     []map[string]any `json:"rows,omitempty"`
}

type database struct {
	ctx    context.Context
	tx     core.App
	user   *core.Record
	grants map[string]Grant
	fields map[string]tableFields
	calls  int
	reads  int
	writes int
}

type databaseFailure struct {
	Table     string `json:"table"`
	Operation string `json:"operation"`
	Item      int    `json:"item,omitempty"`
	Field     string `json:"field,omitempty"`
	Filter    string `json:"filter,omitempty"`
	Relation  string `json:"relation,omitempty"`
	cause     error
}

func (e *databaseFailure) Error() string { return e.cause.Error() }
func (e *databaseFailure) Unwrap() error { return e.cause }

func (d *database) execute(raw json.RawMessage) (result any, err error) {
	if err := d.ctx.Err(); err != nil {
		return nil, err
	}
	d.calls++
	request, err := decodeValue[dbRequest](raw)
	if err != nil {
		return nil, invalid("无效的数据库操作参数")
	}
	defer func() {
		var located *databaseFailure
		if err != nil && !errors.As(err, &located) {
			err = &databaseFailure{Table: limitString(request.Table, 80), Operation: limitString(request.Op, 24), cause: err}
		}
	}()
	if d.calls > maxCalls {
		return nil, tooLarge()
	}
	grant, exists := d.grants[request.Table]
	if !exists {
		return nil, forbidden()
	}
	table, err := lookupCollection(d.tx, request.Table)
	if err != nil {
		return nil, err
	}
	switch request.Op {
	case "select", "count", "single", "maybeSingle":
		if !grant.Read || table.ListRule == nil {
			return nil, forbidden()
		}
		return d.read(table, d.fields[request.Table].Read, request)
	case "insert", "update", "updateMany", "delete":
		return d.mutate(table, grant, request)
	default:
		return nil, invalid("未知数据库操作")
	}
}

func columnsAllowed(table *core.Collection, requested, granted []string) bool {
	for _, name := range requested {
		if !slices.Contains(granted, name) || !availableField(table.Fields.GetByName(name), false) {
			return false
		}
	}
	return true
}

func (d *database) info(method string, body map[string]any) *core.RequestInfo {
	return &core.RequestInfo{Context: "cloud", Method: method, Body: body, Auth: d.user}
}

func applyRule(app core.App, table *core.Collection, query *dbx.SelectQuery, info *core.RequestInfo, rule string) error {
	if rule == "" {
		return nil
	}
	resolver := core.NewRecordFieldResolver(app, table, info, true)
	expression, err := search.FilterData(rule).BuildExpr(resolver)
	if err != nil {
		return err
	}
	query.AndWhere(expression)
	return resolver.UpdateQuery(query)
}

func (d *database) rowAllowed(table *core.Collection, id string, rule *string, info *core.RequestInfo) (bool, error) {
	if rule == nil {
		return false, nil
	}
	if *rule == "" {
		return true, nil
	}
	query := d.tx.RecordQuery(table).WithContext(d.ctx).
		Select("1").AndWhere(dbx.HashExp{table.Name + ".id": id})
	if err := applyRule(d.tx, table, query, info, *rule); err != nil {
		return false, err
	}
	return rowExists(query)
}

func rowExists(query *dbx.SelectQuery) (bool, error) {
	var exists int
	err := query.Limit(1).Row(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return exists != 0, err
}

func mutationIDs(request dbRequest) ([]string, error) {
	switch request.Op {
	case "insert":
		if len(request.Filters) == 0 {
			return nil, nil
		}
	case "updateMany":
		if len(request.Filters) == 0 {
			ids := make([]string, 0, len(request.Changes))
			for _, change := range request.Changes {
				ids = append(ids, change.ID)
			}
			return ids, validateIDs(ids)
		}
	case "update", "delete":
		if len(request.Filters) == 1 && request.Filters[0].Field == "id" && len(request.Filters[0].Children) == 0 {
			filter := request.Filters[0]
			var ids []string
			switch filter.Op {
			case "eq":
				id, _ := decodeValue[string](filter.Value)
				ids = []string{id}
			case "in":
				ids, _ = decodeValue[[]string](filter.Value)
			}
			return ids, validateIDs(ids)
		}
	}
	return nil, invalid("写入需要明确的记录 ID")
}

func validateIDs(ids []string) error {
	if len(ids) == 0 || len(ids) > maxWrites {
		return invalid("需要 1 至 100 个不同的记录 ID")
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || len(id) > 255 || seen[id] {
			return invalid("记录 ID 无效或重复")
		}
		seen[id] = true
	}
	return nil
}

func (d *database) mutate(table *core.Collection, grant Grant, request dbRequest) (mutationResult, error) {
	result := mutationResult{}
	fields := d.fields[request.Table]
	if len(request.Returning) > 0 && (request.Op == "delete" || !grant.Read ||
		table.ViewRule == nil || !columnsAllowed(table, request.Returning, fields.Read)) {
		return result, forbidden()
	}
	if request.Limit != 0 || len(request.Order) != 0 || request.Cursor != "" || len(request.Expands) != 0 {
		return result, invalid("写入按明确 ID 执行，无需分页")
	}
	ids, err := mutationIDs(request)
	if err != nil {
		return result, err
	}

	count := len(ids)
	switch request.Op {
	case "insert":
		if !grant.Insert || table.CreateRule == nil {
			return result, forbidden()
		}
		count = len(request.Rows)
	case "update", "updateMany":
		if !grant.Update || table.UpdateRule == nil {
			return result, forbidden()
		}
	case "delete":
		if !grant.Delete || table.DeleteRule == nil {
			return result, forbidden()
		}
	}
	if count == 0 {
		return result, invalid("至少需要一条记录")
	}
	if d.writes+count > maxWrites {
		return result, tooLarge()
	}
	records, err := d.fetchTargets(table, ids)
	if err != nil {
		return result, err
	}
	for i := 0; i < count; i++ {
		var record *core.Record
		switch request.Op {
		case "insert":
			record, err = d.insert(table, fields.Write, request.Rows[i])
		case "update":
			record = records[i]
			err = d.update(table, record, fields.Write, request.Patch)
		case "updateMany":
			record = records[i]
			err = d.update(table, record, fields.Write, request.Changes[i].Patch)
		case "delete":
			err = d.remove(table, records[i])
		}
		if err != nil {
			failure := &databaseFailure{Table: table.Name, Operation: request.Op, Item: i + 1, cause: err}
			var fields validation.Errors
			if errors.As(err, &fields) {
				if len(fields) == 1 {
					for field := range fields {
						failure.Field = field
					}
				}
				failure.cause = reject(422, "VALIDATION_FAILED", limitString(fields.Error(), 512))
			}
			return result, failure
		}
		d.writes++
		if len(request.Returning) > 0 {
			allowed, err := d.rowAllowed(table, record.Id, table.ViewRule, d.info(http.MethodGet, nil))
			if err != nil {
				return result, err
			}
			if !allowed {
				return result, forbidden()
			}
			result.Rows = append(result.Rows, project(record, request.Returning))
		}
	}
	result.Affected = count
	return result, nil
}

func (d *database) fetchTargets(table *core.Collection, ids []string) ([]*core.Record, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	values := make([]any, len(ids))
	for i, id := range ids {
		values[i] = id
	}
	var rows []*core.Record
	err := d.tx.RecordQuery(table).WithContext(d.ctx).AndWhere(dbx.In(table.Name+".id", values...)).All(&rows)
	if err != nil {
		return nil, err
	}
	if len(rows) != len(ids) {
		return nil, unavailable()
	}
	index := make(map[string]*core.Record, len(rows))
	for _, record := range rows {
		index[record.Id] = record
	}
	for i, id := range ids {
		rows[i] = index[id]
	}
	return rows, nil
}

func (d *database) newForm(record *core.Record, allowed []string, data map[string]any) (*forms.RecordUpsert, error) {
	if len(data) == 0 {
		return nil, invalid("记录字段不能为空")
	}
	body := make(map[string]any, len(data))
	for name, value := range data {
		field := record.Collection().Fields.GetByName(name)
		if !slices.Contains(allowed, name) || !availableField(field, true) {
			return nil, forbidden()
		}
		if field.Type() == core.FieldTypeJSON {
			encoded, err := json.Marshal(value)
			if err != nil {
				return nil, err
			}
			value = json.RawMessage(encoded)
		}
		body[name] = value
	}
	form := forms.NewRecordUpsert(d.tx, record)
	form.SetContext(d.ctx)
	form.Load(body)
	return form, nil
}

func (d *database) insert(table *core.Collection, allowed []string, data map[string]any) (*core.Record, error) {
	record := core.NewRecord(table)
	form, err := d.newForm(record, allowed, data)
	if err != nil {
		return nil, err
	}
	if table.Fields.GetByName(ownerField) != nil {
		record.Set(ownerField, d.user.Id)
	}
	if field, ok := table.Fields.GetByName("id").(*core.TextField); ok && field.AutogeneratePattern != "" {
		id, err := security.RandomStringByRegex(field.AutogeneratePattern)
		if err != nil {
			return nil, err
		}
		record.Id = id
	}
	allowedRow, err := d.allowCreate(record, d.info(http.MethodPost, data), *table.CreateRule)
	if err != nil {
		return nil, err
	}
	if !allowedRow {
		return nil, forbidden()
	}
	return record, form.Submit()
}

// Evaluate the Create Rule against an in-memory candidate represented by a
// single-row CTE, as the record HTTP API does before saving the record.
func (d *database) allowCreate(record *core.Record, info *core.RequestInfo, rule string) (bool, error) {
	if rule == "" {
		return true, nil
	}
	fields, err := record.DBExport(d.tx)
	if err != nil {
		return false, err
	}
	params := make(dbx.Params, len(fields))
	selected := make([]string, 0, len(fields))
	for name, value := range fields {
		param := "cloud_candidate_" + strconv.Itoa(len(selected))
		params[param] = value
		selected = append(selected, "{:"+param+"} AS "+d.tx.DB().QuoteSimpleColumnName(name))
	}
	table := *record.Collection()
	suffix := "_cloud_candidate_" + security.PseudorandomString(8)
	table.Name += suffix
	table.Id += suffix
	cte := "WITH " + d.tx.DB().QuoteSimpleColumnName(table.Name) + " AS (SELECT " + strings.Join(selected, ",") + ")"
	query := d.tx.DB().Select("1").WithContext(d.ctx).PreFragment(cte).From(table.Name).AndBind(params)
	if err := applyRule(d.tx, &table, query, info, rule); err != nil {
		return false, err
	}
	return rowExists(query)
}

func (d *database) update(table *core.Collection, record *core.Record, allowed []string, patch map[string]any) error {
	form, err := d.newForm(record, allowed, patch)
	if err != nil {
		return err
	}
	allowedRow, err := d.rowAllowed(table, record.Id, table.UpdateRule, d.info(http.MethodPatch, patch))
	if err != nil {
		return err
	}
	if !allowedRow {
		return unavailable()
	}
	return form.Submit()
}

func (d *database) remove(table *core.Collection, record *core.Record) error {
	allowed, err := d.rowAllowed(table, record.Id, table.DeleteRule, d.info(http.MethodDelete, nil))
	if err != nil {
		return err
	}
	if !allowed {
		return unavailable()
	}
	err = core.DeleteRecordWithoutReferenceChanges(d.ctx, d.tx, record)
	if errors.Is(err, core.ErrRecordReferenced) {
		return reject(409, "RELATED_RECORDS", "目标记录仍有关联，请先处理关联记录")
	}
	return err
}

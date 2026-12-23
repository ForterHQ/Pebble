package cloudmethods

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

const (
	maxFilters     = 8
	maxFilterDepth = 8
	maxSortFields  = 8
)

type dbOrder struct {
	Field      string `json:"field"`
	Descending bool   `json:"descending,omitempty"`
}

type queryResult struct {
	Rows       []map[string]any `json:"rows"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

func (d *database) read(table *core.Collection, fields []string, request dbRequest) (any, error) {
	query := d.tx.RecordQuery(table).WithContext(d.ctx)
	if err := applyRule(d.tx, table, query, d.info(http.MethodGet, nil), *table.ListRule); err != nil {
		return nil, err
	}
	if len(request.Filters) != 0 {
		compiler := filterCompiler{table: table, fields: fields, operation: request.Op}
		filter, err := compiler.group("and", request.Filters, "", 0)
		if err != nil {
			return nil, err
		}
		query.AndWhere(filter)
	}

	if request.Op != "select" && (request.Limit != 0 || request.Cursor != "") {
		return nil, invalid("单条查询与计数无需设置 limit 或 cursor")
	}
	if request.Op == "count" {
		if len(request.Order) != 0 || request.Fields != nil || len(request.Expands) != 0 {
			return nil, invalid("计数无需设置返回字段或排序")
		}
		var count int64
		// List rules using joins can produce multiple matches for the same record.
		err := query.Distinct(false).Select("COUNT(DISTINCT [[" + table.Name + ".id]])").Row(&count)
		return map[string]int64{"count": count}, err
	}
	var expands *expansion
	var err error
	if len(request.Expands) != 0 {
		expands, err = d.planExpansion(table, request.Op, request.Expands)
		if err != nil {
			return nil, err
		}
	}
	request.Fields, err = readableProjection(table, request.Fields, fields)
	if err != nil {
		return nil, err
	}
	order, err := orderColumns(table, fields, &request)
	if err != nil {
		return nil, err
	}
	query.OrderBy(order...)
	if request.Op != "select" {
		return d.readOne(query, request, expands)
	}
	return d.readPage(table, query, request, expands)
}

func readableProjection(table *core.Collection, requested, granted []string) ([]string, error) {
	if requested == nil {
		for _, name := range granted {
			if availableField(table.Fields.GetByName(name), false) {
				requested = append(requested, name)
			}
		}
	}
	if len(requested) == 0 || !columnsAllowed(table, requested, granted) {
		return nil, forbidden()
	}
	return requested, nil
}

func orderColumns(table *core.Collection, fields []string, request *dbRequest) ([]string, error) {
	if len(request.Order) > maxSortFields {
		return nil, invalid("最多支持 8 个排序字段")
	}
	order := make([]string, 0, len(request.Order)+1)
	seen := make(map[string]bool, len(request.Order))
	for _, item := range request.Order {
		failure := func(err error) error {
			return &databaseFailure{Table: table.Name, Operation: request.Op, Field: limitString(item.Field, 80), cause: err}
		}
		if item.Field != "id" && !columnsAllowed(table, []string{item.Field}, fields) {
			return nil, failure(forbidden())
		}
		if seen[item.Field] {
			return nil, failure(invalid("排序字段重复"))
		}
		seen[item.Field] = true
		direction := " ASC"
		if item.Descending {
			direction = " DESC"
		}
		order = append(order, table.Name+"."+item.Field+direction)
	}
	if !seen["id"] {
		request.Order = append(request.Order, dbOrder{Field: "id"})
		order = append(order, table.Name+".id ASC")
	}
	return order, nil
}

func (d *database) readOne(query *dbx.SelectQuery, request dbRequest, expands *expansion) (map[string]any, error) {
	rows, err := d.loadRows(query.Limit(2))
	if err != nil {
		return nil, err
	}
	switch len(rows) {
	case 0:
		if request.Op == "maybeSingle" {
			return map[string]any{"row": nil}, nil
		}
		return nil, reject(404, "ROW_NOT_FOUND", "查询未返回可见记录")
	case 1:
		projected, err := d.projectRows(rows, request.Fields, expands, request.Op)
		if err != nil {
			return nil, err
		}
		return map[string]any{"row": projected[0]}, nil
	default:
		return nil, reject(409, "MULTIPLE_ROWS", "查询返回多条记录，请缩小筛选范围")
	}
}

const maxCursorSize = 32 * 1024

type pageCursor struct {
	Query string `json:"q"`
	Keys  []any  `json:"k"`
}

func (d *database) readPage(table *core.Collection, query *dbx.SelectQuery, request dbRequest, expands *expansion) (queryResult, error) {
	result := queryResult{Rows: []map[string]any{}}
	if request.Limit == 0 {
		request.Limit = 50
	}
	if request.Limit < 1 || request.Limit > maxPage {
		return result, invalid("查询页大小必须为 1 至 100")
	}
	cursor := request.Cursor
	request.Cursor = ""
	spec, err := json.Marshal(request)
	if err != nil {
		return result, err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(spec))
	if cursor != "" {
		filter, err := cursorFilter(table, request.Order, cursor, fingerprint)
		if err != nil {
			return result, err
		}
		query.AndWhere(filter)
	}
	var rows []*core.Record
	if err := query.Limit(int64(request.Limit + 1)).All(&rows); err != nil {
		return result, err
	}
	more := len(rows) > request.Limit
	if more {
		rows = rows[:request.Limit]
	}
	if err := d.consumeReads(len(rows)); err != nil {
		return result, err
	}
	if more {
		result.NextCursor, err = d.encodeCursor(table, request.Order, rows[len(rows)-1].Id, fingerprint)
		if err != nil {
			return result, err
		}
	}
	result.Rows, err = d.projectRows(rows, request.Fields, expands, request.Op)
	return result, err
}

func (d *database) loadRows(query *dbx.SelectQuery) ([]*core.Record, error) {
	var rows []*core.Record
	if err := query.All(&rows); err != nil {
		return nil, err
	}
	return rows, d.consumeReads(len(rows))
}

func (d *database) consumeReads(count int) error {
	d.reads += count
	if d.reads > maxReads {
		return tooLarge()
	}
	return nil
}

func (d *database) encodeCursor(table *core.Collection, order []dbOrder, id, fingerprint string) (string, error) {
	// Read the stored SQL values so that normalization of records does not
	// change ordering, particularly for NULL, dates and JSON text.
	keys := make([]any, len(order))
	destinations := make([]any, len(order))
	columns := make([]string, len(order))
	for i, item := range order {
		columns[i] = item.Field
		destinations[i] = &keys[i]
	}
	err := d.tx.DB().Select(columns...).From(table.Name).WithContext(d.ctx).
		Where(dbx.HashExp{"id": id}).Row(destinations...)
	if err != nil {
		return "", err
	}
	for i, key := range keys {
		if blob, ok := key.([]byte); ok {
			keys[i] = map[string][]byte{"blob": blob}
		}
	}
	raw, err := json.Marshal(pageCursor{Query: fingerprint, Keys: keys})
	if err != nil {
		return "", err
	}
	if base64.RawURLEncoding.EncodedLen(len(raw)) > maxCursorSize {
		return "", invalid("排序字段值过长，请改用较短的字段分页")
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func cursorFilter(table *core.Collection, order []dbOrder, token, fingerprint string) (dbx.Expression, error) {
	invalidCursor := func() error { return invalid("查询游标无效，请从第一页重新查询") }
	if len(token) > maxCursorSize {
		return nil, invalidCursor()
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, invalidCursor()
	}
	cursor, err := decodeValue[pageCursor](raw)
	if err != nil || cursor.Query != fingerprint || len(cursor.Keys) != len(order) {
		return nil, invalidCursor()
	}
	// (a after A) OR (a = A AND b after B) OR ... followed by the unique ID.
	params := dbx.Params{}
	prefix := make([]string, 0, len(order))
	branches := make([]string, 0, len(order))
	for i, item := range order {
		key := cursor.Keys[i]
		switch value := key.(type) {
		case json.Number:
			if integer, err := value.Int64(); err == nil {
				key = integer
			} else if number, err := value.Float64(); err == nil {
				key = number
			} else {
				return nil, invalidCursor()
			}
		case map[string]any:
			blob, ok := value["blob"].(string)
			decoded, err := base64.StdEncoding.DecodeString(blob)
			if len(value) != 1 || !ok || err != nil {
				return nil, invalidCursor()
			}
			key = decoded
		case nil, string, bool:
		default:
			return nil, invalidCursor()
		}
		column := "[[" + table.Name + "." + item.Field + "]]"
		name := "cloud_cursor_" + strconv.Itoa(i)
		bound := "{:" + name + "}"
		after := column + " > " + bound
		if item.Descending {
			after = "(" + column + " < " + bound + " OR " + column + " IS NULL)"
		}
		if key == nil {
			if !item.Descending {
				branches = append(branches, "("+strings.Join(append(prefix, column+" IS NOT NULL"), " AND ")+")")
			}
			prefix = append(prefix, column+" IS NULL")
			continue
		}
		params[name] = key
		branches = append(branches, "("+strings.Join(append(prefix, after), " AND ")+")")
		prefix = append(prefix, column+" = "+bound)
	}
	if len(branches) == 0 {
		return nil, invalidCursor()
	}
	return dbx.NewExp("("+strings.Join(branches, " OR ")+")", params), nil
}

func project(record *core.Record, fields []string) map[string]any {
	result := make(map[string]any, len(fields))
	for _, field := range fields {
		result[field] = record.Get(field)
	}
	return result
}

type filterCompiler struct {
	table     *core.Collection
	fields    []string
	operation string
	leaves    int
}

func (c *filterCompiler) group(op string, children []dbFilter, path string, depth int) (dbx.Expression, error) {
	if len(children) > maxFilters || depth > maxFilterDepth {
		return nil, c.failure(path, "", invalid("筛选最多支持 8 个条件、8 层嵌套"))
	}
	expressions := make([]dbx.Expression, 0, len(children))
	for i, child := range children {
		index := strconv.Itoa(i + 1)
		if path != "" {
			index = path + "." + index
		}
		expr, err := c.compile(child, index, depth)
		if err != nil {
			return nil, err
		}
		expressions = append(expressions, expr)
	}
	switch op {
	case "not":
		return dbx.Not(expressions[0]), nil
	case "or":
		return dbx.Or(expressions...), nil
	default:
		return dbx.And(expressions...), nil
	}
}

func (c *filterCompiler) compile(filter dbFilter, path string, depth int) (dbx.Expression, error) {
	switch filter.Op {
	case "and", "or", "not":
		if filter.Field != "" || len(filter.Value) != 0 || len(filter.Children) == 0 {
			return nil, c.failure(path, "", invalid("筛选分组至少需要一个条件"))
		}
		if filter.Op == "not" && len(filter.Children) != 1 {
			return nil, c.failure(path, "", invalid("not 只接受一个条件或分组"))
		}
		return c.group(filter.Op, filter.Children, path, depth+1)
	}
	c.leaves++
	if c.leaves > maxFilters {
		return nil, c.failure(path, filter.Field, invalid("筛选最多支持 8 个条件"))
	}
	if filter.Op == "" || filter.Field == "" || len(filter.Children) != 0 {
		return nil, c.failure(path, filter.Field, invalid("请填写筛选字段和条件"))
	}
	if !columnsAllowed(c.table, []string{filter.Field}, c.fields) {
		return nil, c.failure(path, filter.Field, forbidden())
	}
	value, err := decodeValue[any](filter.Value)
	if err != nil {
		return nil, c.failure(path, filter.Field, invalid("请填写筛选值"))
	}
	column := c.table.Name + "." + filter.Field
	field := c.table.Fields.GetByName(filter.Field)
	expr, err := filterExpression(filter.Op, field, column, value, c.leaves)
	if err != nil {
		return nil, c.failure(path, filter.Field, err)
	}
	return expr, nil
}

func (c *filterCompiler) failure(path, field string, cause error) error {
	return &databaseFailure{
		Table: c.table.Name, Operation: c.operation, Filter: path, Field: limitString(field, 80), cause: cause,
	}
}

func filterExpression(op string, field core.Field, column string, input any, index int) (dbx.Expression, error) {
	if enum, ok := field.(*core.SelectField); ok {
		if enum.IsMultiple() {
			return enumMembership(op, enum, column, input, index)
		}
		if op == "containsText" || op == "has" || op == "hasAny" || op == "hasAll" {
			return nil, invalid("单选枚举应按编码比较")
		}
	}
	if op == "has" || op == "hasAny" || op == "hasAll" {
		return nil, invalid("has、hasAny 和 hasAll 需要多选枚举字段")
	}

	if op == "is" {
		if input != nil {
			return nil, invalid("is 只接受 null")
		}
		return dbx.HashExp{column: nil}, nil
	}
	if op == "in" || op == "notIn" {
		items, ok := input.([]any)
		if !ok || len(items) == 0 || len(items) > maxPage {
			return nil, invalid("列表筛选需要 1 至 100 个值")
		}
		values := make([]any, len(items))
		for i, item := range items {
			values[i], ok = filterValue(field, item)
			if !ok || item == nil {
				return nil, invalid("列表筛选值必须与字段类型一致，且不能为空")
			}
		}
		if op == "notIn" {
			return dbx.NotIn(column, values...), nil
		}
		return dbx.In(column, values...), nil
	}
	value, ok := filterValue(field, input)
	if !ok {
		return nil, invalid("筛选值必须与字段类型一致")
	}
	if op == "eq" {
		return dbx.HashExp{column: value}, nil
	}
	if op == "neq" {
		return dbx.Not(dbx.HashExp{column: value}), nil
	}
	param := "cloud_filter_" + strconv.Itoa(index)
	quotedColumn := "[[" + column + "]]"
	placeholder := "{:" + param + "}"
	if op == "containsText" {
		text, ok := value.(string)
		if !ok || text == "" || !textFilterField(field) {
			return nil, invalid("containsText 需要文本字段和非空关键词")
		}
		return dbx.NewExp("instr("+quotedColumn+", "+placeholder+") > 0", dbx.Params{param: text}), nil
	}
	operators := map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}
	operator, ok := operators[op]
	if !ok || value == nil {
		return nil, invalid("无效的比较条件")
	}
	return dbx.NewExp(quotedColumn+" "+operator+" "+placeholder, dbx.Params{param: value}), nil
}

func enumMembership(op string, field *core.SelectField, column string, input any, index int) (dbx.Expression, error) {
	var items []any
	switch op {
	case "has":
		items = []any{input}
	case "hasAny", "hasAll":
		items, _ = input.([]any)
		if len(items) == 0 || len(items) > maxPage {
			return nil, invalid("枚举筛选需要 1 至 100 个编码")
		}
	default:
		return nil, invalid("多选枚举使用 has、hasAny 或 hasAll 筛选")
	}
	params := dbx.Params{}
	values := make([]string, 0, len(items))
	seen := make(map[any]bool, len(items))
	for i, item := range items {
		code, err := field.NormalizeCode(item)
		if err != nil {
			return nil, invalid(fmt.Sprintf("枚举筛选值 [%d]：%v", i, err))
		}
		if seen[code] {
			continue
		}
		seen[code] = true
		key := fmt.Sprintf("cloud_filter_%d_%d", index, i)
		params[key] = code
		values = append(values, "{:"+key+"}")
	}
	condition := "FROM json_each([[" + column + "]]) WHERE value IN (" + strings.Join(values, ",") + ")"
	if op == "hasAll" {
		return dbx.NewExp(fmt.Sprintf("(SELECT COUNT(DISTINCT value) %s) = %d", condition, len(values)), params), nil
	}
	return dbx.NewExp("EXISTS (SELECT 1 "+condition+")", params), nil
}

func filterValue(field core.Field, value any) (any, bool) {
	if enum, ok := field.(*core.SelectField); ok && value != nil {
		code, err := enum.NormalizeCode(value)
		return code, err == nil
	}

	switch value := value.(type) {
	case nil:
		return nil, true
	case string:
		return value, field.Type() != core.FieldTypeBool && field.Type() != core.FieldTypeNumber
	case bool:
		return value, field.Type() == core.FieldTypeBool
	case json.Number:
		if field.Type() != core.FieldTypeNumber {
			return nil, false
		}
		number, err := value.Float64()
		return number, err == nil
	default:
		return nil, false
	}
}

func textFilterField(field core.Field) bool {
	switch field.Type() {
	case core.FieldTypeText, core.FieldTypeEditor, core.FieldTypeEmail, core.FieldTypeURL:
		return true
	default:
		return false
	}
}

package cloudmethods

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/dbutils"
	"github.com/pocketbase/dbx"
)

const (
	maxExpandDepth = 6
	maxExpands     = 16
	backRelation   = "_via_"
)

type dbExpand struct {
	Path   string   `json:"path"`
	Fields []string `json:"fields,omitempty"`
	Alias  *string  `json:"as,omitempty"`
}

type expansion struct {
	children []*relationExpansion
}

type relationExpansion struct {
	expansion
	path       string
	name       string
	key        string
	table      *core.Collection
	field      *core.RelationField
	reverse    bool
	multiple   bool
	configured bool
	fields     []string
}

func relationFailure(table, operation, path string, cause error) error {
	return &databaseFailure{Table: table, Operation: operation, Relation: limitString(path, 320), cause: cause}
}

func (d *database) planExpansion(table *core.Collection, operation string, requests []dbExpand) (*expansion, error) {
	if len(requests) > maxExpands {
		return nil, invalid("每次查询最多配置 16 条关联路径")
	}
	root := &expansion{}
	for _, request := range requests {
		parts := strings.Split(request.Path, ".")
		fail := func(err error) error { return relationFailure(table.Name, operation, request.Path, err) }
		if len(request.Path) > 320 || len(parts) > maxExpandDepth {
			return nil, fail(invalid("关联路径最多支持 6 层、320 个字符"))
		}
		parent, current := root, table
		for i, part := range parts {
			if !fieldName.MatchString(part) {
				return nil, fail(invalid("关联路径包含无效字段名"))
			}
			var link *relationExpansion
			for _, child := range parent.children {
				if child.name == part {
					link = child
					break
				}
			}
			if link == nil {
				path := strings.Join(parts[:i+1], ".")
				var err error
				link, err = d.resolveRelation(current, part, path)
				if err != nil {
					return nil, relationFailure(table.Name, operation, path, err)
				}
				parent.children = append(parent.children, link)
			}
			if i == len(parts)-1 {
				if link.configured {
					return nil, fail(invalid("同一关联路径只能配置一次"))
				}
				link.configured = true
				if request.Alias != nil {
					if len(*request.Alias) > 80 || !fieldName.MatchString(*request.Alias) {
						return nil, fail(invalid("关联别名必须是有效字段名，最多 80 个字符"))
					}
					link.key = *request.Alias
				}
				if request.Fields != nil {
					var err error
					link.fields, err = readableProjection(link.table, request.Fields, d.fields[link.table.Name].Read)
					if err != nil {
						return nil, fail(err)
					}
				}
			}
			parent, current = &link.expansion, link.table
		}
	}
	return root, root.validateKeys(table, table.Name, operation)
}

func (d *database) resolveRelation(source *core.Collection, name, path string) (*relationExpansion, error) {
	link := &relationExpansion{name: name, key: name, path: path}
	if field := source.Fields.GetByName(name); field != nil {
		link.field, _ = field.(*core.RelationField)
		if link.field == nil {
			return nil, invalid("字段 " + name + " 不是关联字段")
		}
		if !columnsAllowed(source, []string{name}, d.fields[source.Name].Read) {
			return nil, forbidden()
		}
		target, err := d.tx.FindCollectionByNameOrId(link.field.CollectionId)
		if err != nil {
			return nil, err
		}
		link.table, link.multiple = target, link.field.IsMultiple()
	} else {
		separator := strings.LastIndex(name, backRelation)
		if separator <= 0 || separator+len(backRelation) == len(name) {
			return nil, invalid("集合 " + source.Name + " 没有关联 " + name)
		}
		target, err := lookupCollection(d.tx, name[:separator])
		if err != nil {
			return nil, err
		}
		field := name[separator+len(backRelation):]
		link.field, _ = target.Fields.GetByName(field).(*core.RelationField)
		if link.field == nil || link.field.CollectionId != source.Id {
			return nil, invalid("集合 " + target.Name + " 没有指向 " + source.Name + " 的关联字段 " + field)
		}
		if !columnsAllowed(target, []string{field}, d.fields[target.Name].Read) {
			return nil, forbidden()
		}
		link.table, link.reverse = target, true
		link.multiple = backRelationMultiple(target, field)
	}
	if !allowedCollection(link.table) || !d.grants[link.table.Name].Read {
		return nil, forbidden()
	}
	if link.table.ViewRule == nil {
		return nil, reject(http.StatusForbidden, "FORBIDDEN", "关联集合 "+link.table.Name+" 的查看规则已锁定")
	}
	var err error
	link.fields, err = readableProjection(link.table, nil, d.fields[link.table.Name].Read)
	return link, err
}

func backRelationMultiple(table *core.Collection, field string) bool {
	_, unique := dbutils.FindSingleColumnUniqueIndex(table.Indexes, field)
	return !unique
}

func (e *expansion) validateKeys(table *core.Collection, root, operation string) error {
	keys := make(map[string]bool, len(e.children))
	for _, link := range e.children {
		takesOwnColumn := !link.reverse && link.key == link.name
		if keys[link.key] || (!takesOwnColumn && table.Fields.GetByName(link.key) != nil) {
			return relationFailure(root, operation, link.path, invalid("关联结果键 "+link.key+" 与字段或其他关联冲突"))
		}
		keys[link.key] = true
		if err := link.validateKeys(link.table, root, operation); err != nil {
			return err
		}
	}
	return nil
}

func (d *database) projectRows(rows []*core.Record, fields []string, expands *expansion, operation string) ([]map[string]any, error) {
	result := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		result = append(result, project(row, fields))
	}
	if expands != nil && len(rows) != 0 {
		if err := d.attachRelations(rows, result, expands, rows[0].Collection().Name, operation); err != nil {
			return nil, err
		}
		if err := checkExpandedSize(result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// Shared related rows can appear many times in the response. Check their
// serialized size before marshaling the whole result, counting repeats.
func checkExpandedSize(rows []map[string]any) error {
	sizes := make(map[*map[string]any]int)
	var rowSize func(*map[string]any) (int, error)
	rowSize = func(row *map[string]any) (int, error) {
		if size, ok := sizes[row]; ok {
			return size, nil
		}
		size := 2
		for key, value := range *row {
			encodedKey, _ := json.Marshal(key)
			if size > 2 {
				size++ // comma
			}
			size += len(encodedKey) + 1
			switch value := value.(type) {
			case *map[string]any:
				bytes, err := rowSize(value)
				if err != nil {
					return 0, err
				}
				size += bytes
			case []*map[string]any:
				size += 2
				for i, child := range value {
					bytes, err := rowSize(child)
					if err != nil {
						return 0, err
					}
					size += bytes
					if i > 0 {
						size++
					}
					if size > maxResult {
						return 0, tooLarge()
					}
				}
			default:
				encoded, err := json.Marshal(value)
				if err != nil {
					return 0, err
				}
				size += len(encoded)
			}
			if size > maxResult {
				return 0, tooLarge()
			}
		}
		sizes[row] = size
		return size, nil
	}
	size := 2
	for i := range rows {
		bytes, err := rowSize(&rows[i])
		if err != nil {
			return err
		}
		size += bytes
		if i > 0 {
			size++
		}
		if size > maxResult {
			return tooLarge()
		}
	}
	return nil
}

func (d *database) attachRelations(rows []*core.Record, result []map[string]any, expands *expansion, root, operation string) error {
	for _, link := range expands.children {
		related, err := d.fetchRelated(rows, link)
		if err != nil {
			return relationFailure(root, operation, link.path, err)
		}
		projected := make([]map[string]any, len(related))
		for i, row := range related {
			projected[i] = project(row, link.fields)
		}
		if len(related) != 0 {
			if err := d.attachRelations(related, projected, &link.expansion, root, operation); err != nil {
				return err
			}
		}
		index := make(map[string][]*map[string]any)
		parentIDs := make(map[string]bool, len(rows))
		if link.reverse {
			for _, row := range rows {
				parentIDs[row.Id] = true
			}
		}
		for i, row := range related {
			if link.reverse {
				for _, id := range row.GetStringSlice(link.field.Name) {
					if parentIDs[id] {
						index[id] = append(index[id], &projected[i])
					}
				}
			} else {
				index[row.Id] = []*map[string]any{&projected[i]}
			}
		}
		for i, row := range rows {
			matches := make([]*map[string]any, 0)
			if link.reverse {
				matches = append(matches, index[row.Id]...)
			} else {
				for _, id := range row.GetStringSlice(link.field.Name) {
					matches = append(matches, index[id]...)
				}
			}
			if link.multiple {
				result[i][link.key] = matches
			} else if len(matches) > 0 {
				result[i][link.key] = matches[0]
			} else {
				result[i][link.key] = nil
			}
		}
	}
	return nil
}

func (d *database) fetchRelated(rows []*core.Record, link *relationExpansion) ([]*core.Record, error) {
	ids := make([]string, 0, len(rows))
	seen := make(map[string]bool)
	for _, row := range rows {
		if link.reverse {
			ids = append(ids, row.Id)
			continue
		}
		for _, id := range row.GetStringSlice(link.field.Name) {
			if id != "" && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	// Bind the IDs as one parameter so a large multi-relation does not hit SQLite's variable limit.
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	column := link.table.Name + ".id"
	if link.reverse {
		column = link.table.Name + "." + link.field.Name
	}
	condition := "[[" + column + "]] IN (SELECT value FROM json_each({:cloud_relation_ids}))"
	if link.reverse && link.field.IsMultiple() {
		condition = "EXISTS (SELECT 1 FROM " + dbutils.JSONEach(column) +
			" AS cloud_relation WHERE cloud_relation.value IN (SELECT value FROM json_each({:cloud_relation_ids})))"
	}

	query := d.tx.RecordQuery(link.table).WithContext(d.ctx).
		AndWhere(dbx.NewExp(condition, dbx.Params{"cloud_relation_ids": string(encoded)})).
		OrderBy(link.table.Name + ".id ASC")
	info := d.info(http.MethodGet, nil)
	info.Context = core.RequestInfoContextExpand
	if err := applyRule(d.tx, link.table, query, info, *link.table.ViewRule); err != nil {
		return nil, err
	}
	return d.loadRows(query.Limit(int64(maxReads - d.reads + 1)))
}

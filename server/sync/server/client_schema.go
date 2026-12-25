package syncserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/pebble/pebble/core"

	"pebble/server/sync/streams"
)

type clientSchema struct {
	Version   int64            `json:"version,omitempty"`
	Digest    string           `json:"digest,omitempty"`
	Tables    []clientTable    `json:"tables"`
	Relations []clientRelation `json:"relations,omitempty"`
	// Local indexes are managed by the SDK.
	Indexes []struct {
		Table   string   `json:"table"`
		Columns []string `json:"columns"`
	} `json:"indexes,omitempty"`
}

type clientRelation struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Field  string `json:"field"`
	Target string `json:"target"`
	Array  bool   `json:"array"`
}

type clientTable struct {
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name"`
	LocalOnly bool           `json:"local_only,omitempty"`
	Columns   []clientColumn `json:"columns"`
}

type clientColumn struct {
	Field       *modelField `json:"field,omitempty"`
	Name        string      `json:"name"`
	Type        string      `json:"type"`
	LogicalType string      `json:"logical_type"`
	Writable    *bool       `json:"writable"`
	Required    *bool       `json:"required,omitempty"`
	Default     any         `json:"default,omitempty"`
}

func projectedClientColumns(ctx context.Context, tx *sql.Tx, plan *streams.Plan) (map[string]map[string][]streams.Column, error) {
	outputs := make(map[string]map[string][]streams.Column)
	for pattern, queries := range plan.Tables {
		tables, err := sourceTables(ctx, tx, pattern)
		if err != nil {
			return nil, err
		}
		for _, table := range tables {
			columns, err := tableColumns(ctx, tx, table)
			if err != nil {
				return nil, err
			}
			if len(columns) == 0 {
				continue
			}
			for _, query := range queries {
				name := query.OutputTableFor(table)
				fields := outputs[name]
				if fields == nil {
					fields = make(map[string][]streams.Column)
					outputs[name] = fields
				}
				for field, column := range query.ProjectedColumns(columns) {
					column.ClientWritable = column.ClientWritable && name == table && field == column.Name
					fields[field] = append(fields[field], column)
				}
			}
		}
	}
	return outputs, nil
}

func clientColumnType(column streams.Column) string {
	switch column.LogicalType {
	case "bool", "enum_int":
		return "integer"
	case "json", "geo", "relation_array", "file_array":
		return "json"
	case "date", "relation", "enum_text", "enum_int_array", "enum_text_array":
		return "text"
	}
	return sqliteType(column)
}

func validateClientSchema(ctx context.Context, tx *sql.Tx, plan *streams.Plan, schema *clientSchema) error {
	if schema == nil || len(schema.Tables) == 0 {
		return nil
	}
	outputs, err := projectedClientColumns(ctx, tx, plan)
	if err != nil {
		return err
	}
	var issues []error
	seen := make(map[string]bool)
	for _, table := range schema.Tables {
		if seen[table.Name] || table.Name == "" {
			issues = append(issues, fmt.Errorf("客户端 Schema 表名无效或重复：%q", table.Name))
		}
		seen[table.Name] = true
		if table.LocalOnly {
			continue
		}
		fields := outputs[table.Name]
		if _, ok := fields["id"]; !ok {
			issues = append(issues, fmt.Errorf("客户端表 %s 缺少带 id 的同步投影", table.Name))
			continue
		}
		for _, column := range table.Columns {
			source, ok := fields[column.Name]
			want := strings.ToLower(column.Type)
			if !ok {
				issues = append(issues, fmt.Errorf("客户端字段 %s.%s 未包含在同步投影中", table.Name, column.Name))
				continue
			}
			for _, actual := range source {
				if actual.Type == "" {
					continue // Expressions do not have a source-column type.
				}
				declared := clientColumnType(actual)
				if declared != want && !(declared == "integer" && want == "real") {
					issues = append(issues, fmt.Errorf("客户端字段 %s.%s 声明为 %s，同步投影类型为 %s",
						table.Name, column.Name, column.Type, declared))
				}
				if (column.LogicalType != "" || strings.HasPrefix(actual.LogicalType, "enum_")) && actual.LogicalType != column.LogicalType {
					issues = append(issues, fmt.Errorf("客户端字段 %s.%s 的逻辑类型应为 %s",
						table.Name, column.Name, actual.LogicalType))
				}
			}
		}
	}
	return errors.Join(issues...)
}

func (s *Store) checkPublishedSchema(ctx context.Context, schema *clientSchema) error {
	if schema == nil || len(schema.Tables) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	config, err := readConfig(ctx, tx, active)
	if err != nil {
		return err
	}
	plan, err := s.planForConfig(config, active)
	if err != nil {
		return err
	}
	return validateClientSchema(ctx, tx, plan, schema)
}

func (s *Store) getClientSchema(re *core.RequestEvent) error {
	ctx := re.Request.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	config, err := readConfig(ctx, tx, active)
	if err != nil {
		return configDeployResult(re, config, err)
	}
	plan, err := s.planForConfig(config, active)
	if err != nil {
		return err
	}
	outputs, err := projectedClientColumns(ctx, tx, plan)
	if err != nil {
		return err
	}
	manifest := clientSchema{Version: config.ID, Digest: config.Digest, Tables: make([]clientTable, 0, len(outputs))}
	for name, fields := range outputs {
		if _, ok := fields["id"]; !ok {
			continue
		}
		table := clientTable{Name: name, Columns: []clientColumn{}}
		var raw string
		specs := map[string]*modelField{}
		err := tx.QueryRowContext(ctx, "SELECT id,fields FROM _collections WHERE name=?", name).Scan(&table.ID, &raw)
		if err == nil {
			var columns []*modelField
			if err := json.Unmarshal([]byte(raw), &columns); err != nil {
				return err
			}
			for _, column := range columns {
				specs[column.Name] = column
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		for field, candidates := range fields {
			if field == "id" || len(candidates) != len(fields["id"]) {
				continue
			}
			kind, logicalType := "", ""
			writable := true
			for _, column := range candidates {
				writable = writable && column.ClientWritable
				if column.Type == "" {
					continue
				}
				next := clientColumnType(column)
				if kind != "" && (kind != next || logicalType != column.LogicalType) {
					return configError(re, http.StatusUnprocessableEntity, "SYNC_SCHEMA_CONFLICT",
						fmt.Sprintf("多条同步规则的字段类型不一致：%s.%s", name, field), "")
				}
				kind, logicalType = next, column.LogicalType
			}
			if kind == "" || kind == "blob" || kind == "numeric" {
				continue
			}
			spec := specs[field]
			if spec != nil && (spec.Hidden || spec.Type == "password") {
				continue
			}
			c := clientColumn{Name: field, Type: kind, LogicalType: logicalType, Writable: &writable, Field: spec}
			if spec != nil {
				required := spec.Required && writable
				c.Required = &required
				c.Default = spec.Default
			}
			table.Columns = append(table.Columns, c)
			if logicalType == "relation" || logicalType == "relation_array" {
				targetID := candidates[0].RelationTarget
				for _, candidate := range candidates[1:] {
					if candidate.RelationTarget != targetID {
						targetID = ""
						break
					}
				}
				if targetID != "" {
					var target string
					err := tx.QueryRowContext(ctx, "SELECT name FROM _collections WHERE id=?", targetID).Scan(&target)
					if err != nil && !errors.Is(err, sql.ErrNoRows) {
						return err
					}
					if _, synced := outputs[target]["id"]; synced {
						manifest.Relations = append(manifest.Relations, clientRelation{
							Name: field, Source: name, Field: field, Target: target, Array: candidates[0].RelationMany,
						})
					}
				}
			}
		}
		sort.Slice(table.Columns, func(i, j int) bool { return table.Columns[i].Name < table.Columns[j].Name })
		manifest.Tables = append(manifest.Tables, table)
	}
	sort.Slice(manifest.Tables, func(i, j int) bool { return manifest.Tables[i].Name < manifest.Tables[j].Name })
	sort.Slice(manifest.Relations, func(i, j int) bool {
		if manifest.Relations[i].Source != manifest.Relations[j].Source {
			return manifest.Relations[i].Source < manifest.Relations[j].Source
		}
		return manifest.Relations[i].Name < manifest.Relations[j].Name
	})
	if language := re.Request.URL.Query().Get("language"); language != "" {
		source, filename, err := generateModels(manifest, language)
		if err != nil {
			return configError(re, http.StatusUnprocessableEntity, "MODEL_GENERATION_FAILED", err.Error(), "")
		}
		return re.JSON(http.StatusOK, map[string]any{"filename": filename, "source": source, "schema": manifest})
	}
	return re.JSON(http.StatusOK, manifest)
}

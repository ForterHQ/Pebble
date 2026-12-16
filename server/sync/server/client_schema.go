package syncserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"pebble/server/sync/streams"
)

// clientSchema reads the managed tables from the SDK's SQLite schema JSON.
// Raw table SQL and local-only tables belong to the application.
type clientSchema struct {
	Tables []struct {
		Name      string `json:"name"`
		LocalOnly bool   `json:"local_only"`
		Columns   []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"columns"`
	} `json:"tables"`
}

func validateClientSchema(ctx context.Context, tx *sql.Tx, plan *streams.Plan, schema *clientSchema) error {
	if schema == nil {
		return nil
	}
	outputs := make(map[string]map[string]map[string]bool)
	for pattern, queries := range plan.Tables {
		tables, err := sourceTables(ctx, tx, pattern)
		if err != nil {
			return err
		}
		for _, table := range tables {
			columns, err := tableColumns(ctx, tx, table)
			if err != nil {
				return err
			}
			if len(columns) == 0 {
				continue
			}
			for _, query := range queries {
				name := query.OutputTableFor(table)
				fields := outputs[name]
				if fields == nil {
					fields = make(map[string]map[string]bool)
					outputs[name] = fields
				}
				for field, column := range query.ProjectedColumns(columns) {
					if fields[field] == nil {
						fields[field] = make(map[string]bool)
					}
					if column.Type != "" {
						fields[field][sqliteType(column)] = true
					}
				}
			}
		}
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
			types, ok := fields[column.Name]
			want := strings.ToLower(column.Type)
			if !ok {
				issues = append(issues, fmt.Errorf("客户端字段 %s.%s 未包含在同步投影中", table.Name, column.Name))
				continue
			}
			for _, declared := range []string{"integer", "real", "text", "blob"} {
				if types[declared] && declared != want && !(declared == "integer" && want == "real") {
					issues = append(issues, fmt.Errorf("客户端字段 %s.%s 声明为 %s，Turso 直接投影类型为 %s",
						table.Name, column.Name, column.Type, declared))
				}
			}
		}
	}
	return errors.Join(issues...)
}

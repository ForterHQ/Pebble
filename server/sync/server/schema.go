package syncserver

import (
	"net/http"
	"strings"

	"github.com/pebble/pebble/core"

	"pebble/server/sync/streams"
)

type sourceColumn struct {
	Name         string `json:"name"`
	SQLiteType   string `json:"sqlite_type"`
	InternalType string `json:"internal_type"`
	Type         string `json:"type"`
	PGType       string `json:"pg_type"`
	LogicalType  string `json:"logical_type,omitempty"`
}

type sourceSchemaTable struct {
	Name    string         `json:"name"`
	Columns []sourceColumn `json:"columns"`
}

func (s *Store) getSourceSchema(re *core.RequestEvent) error {
	if err := decodeBody(re, &struct{}{}, true); err != nil {
		return re.BadRequestError("Invalid schema request", err)
	}
	ctx := re.Request.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	names, err := sourceTables(ctx, tx, "%")
	if err != nil {
		return err
	}
	tables := []sourceSchemaTable{}
	for _, name := range names {
		cols, err := tableColumns(ctx, tx, name)
		if err != nil {
			return err
		}
		table := sourceSchemaTable{Name: name, Columns: []sourceColumn{}}
		for _, col := range cols {
			table.Columns = append(table.Columns, sourceColumn{
				Name: col.Name, SQLiteType: sqliteType(col), InternalType: col.Type, Type: col.Type, PGType: col.Type, LogicalType: col.LogicalType,
			})
		}
		tables = append(tables, table)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return re.JSON(http.StatusOK, map[string]any{
		"defaultConnectionTag": "default",
		"defaultSchema":        "main",
		"connections": []map[string]any{{
			"id": "default", "tag": "default", "schemas": []map[string]any{{"name": "main", "tables": tables}},
		}},
	})
}

func sqliteType(column streams.Column) string {
	declared := strings.ToUpper(column.Type)
	switch {
	case strings.Contains(declared, "INT"):
		return "integer"
	case strings.Contains(declared, "CHAR"), strings.Contains(declared, "CLOB"), strings.Contains(declared, "TEXT"):
		return "text"
	case strings.Contains(declared, "BLOB"), declared == "":
		return "blob"
	case strings.Contains(declared, "REAL"), strings.Contains(declared, "FLOA"), strings.Contains(declared, "DOUB"):
		return "real"
	}
	return "numeric"
}

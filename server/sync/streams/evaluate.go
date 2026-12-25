package streams

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

type Column struct {
	Name           string
	Type           string
	PrimaryKey     int
	RowIDAlias     bool
	LogicalType    string
	ClientWritable bool
	RelationTarget string
	RelationMany   bool
	FileID         string
	FileProtected  bool
}

type Projection struct {
	sql string

	Columns    []Column
	Names      []string
	Keys       int
	Table      string
	enumArrays map[string]bool
}

func quote(identifier string) string { return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"` }

const sourceNameSQL = "\x01"
const sourceSuffixSQL = "\x02"
const sourceSchemaSQL = "\x03"

func quoteValue(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

func instantiateMetadata(value, pattern, table string) string {
	suffix := ""
	if strings.HasSuffix(pattern, "%") {
		suffix = strings.TrimPrefix(table, strings.TrimSuffix(pattern, "%"))
	}
	// Metadata placeholders are distinct from text within SQL literals.
	var out strings.Builder
	var quoted byte
	for i := 0; i < len(value); i++ {
		ch := value[i]
		switch {
		case quoted != 0:
			out.WriteByte(ch)
			if ch == quoted {
				if i+1 < len(value) && value[i+1] == ch {
					i++
					out.WriteByte(ch)
				} else {
					quoted = 0
				}
			}
		case ch == '\'' || ch == '"':
			quoted = ch
			out.WriteByte(ch)
		case ch == sourceNameSQL[0]:
			out.WriteString(quoteValue(table))
		case ch == sourceSuffixSQL[0]:
			out.WriteString(quoteValue(suffix))
		case ch == sourceSchemaSQL[0]:
			out.WriteString("'main'")
		default:
			out.WriteByte(ch)
		}
	}
	return out.String()
}

func (q Query) Projection(table string, columns []Column) Projection {
	p := Projection{Columns: columns, Keys: len(q.partitions), Table: table}
	var expressions []string
	expressions = append(expressions, q.partitions...)
	appendWildcard := func() {
		for _, column := range columns {
			p.Names = append(p.Names, column.Name)
			expressions = append(expressions, quote(q.Alias)+"."+quote(column.Name))
		}
	}
	for i, output := range q.outputs {
		if q.wildcard && q.wildcardAt == i {
			appendWildcard()
		}
		p.Names = append(p.Names, output.name)
		expressions = append(expressions, output.sql)
	}
	if q.wildcard && q.wildcardAt == len(q.outputs) {
		appendWildcard()
	}
	for name, column := range q.ProjectedColumns(columns) {
		if strings.HasSuffix(column.LogicalType, "_array") {
			if p.enumArrays == nil {
				p.enumArrays = make(map[string]bool)
			}
			p.enumArrays[name] = true
		}
	}
	p.prepare(expressions, q.filters, q.functions, q.Alias, q.Table)
	return p
}

// ProjectedColumns reports output names and the declared type of direct
// source columns. Computed expressions have no declared source type.
func (q Query) ProjectedColumns(columns []Column) map[string]Column {
	source := make(map[string]Column, len(columns))
	output := make(map[string]Column)
	for _, column := range columns {
		source[strings.ToLower(column.Name)] = column
	}
	appendWildcard := func() {
		for _, column := range columns {
			output[column.Name] = column
		}
	}
	for i, column := range q.outputs {
		if q.wildcard && q.wildcardAt == i {
			appendWildcard()
		}
		output[column.name] = source[strings.ToLower(column.column)]
	}
	if q.wildcard && q.wildcardAt == len(q.outputs) {
		appendWildcard()
	}
	return output
}

const physicalRowID = "$pebble_rowid"

func (p *Projection) prepare(expressions, filters []string, functions []rowFunction, alias, pattern string) {
	inputs := make([]string, len(p.Columns), len(p.Columns)+1)
	for i, column := range p.Columns {
		inputs[i] = "? AS " + quote(column.Name)
	}
	inputs = append(inputs, "? AS "+quote(physicalRowID))
	expressions = append(expressions, quote(alias)+"."+quote(physicalRowID))
	query := "SELECT " + strings.Join(expressions, ",") + " FROM (SELECT " + strings.Join(inputs, ",") + ") AS " + quote(alias)
	for _, function := range functions {
		query += " CROSS JOIN json_each(" + function.input + ")" + " AS " + quote(function.alias)
	}
	if len(filters) != 0 {
		query += " WHERE (" + strings.Join(filters, ") AND (") + ")"
	}
	p.sql = instantiateMetadata(query, pattern, p.Table)
}

// Evaluate runs a Sync Streams statement using one replicated Turso row image.
func (p Projection) Evaluate(ctx context.Context, values []any) (*sql.Rows, error) {
	return ruleDB.QueryContext(ctx, p.sql, values...)
}

// Validate checks the projection against the source column list without evaluating rows.
func (p Projection) Validate(ctx context.Context) error {
	statement, err := ruleDB.PrepareContext(ctx, p.sql)
	if err != nil {
		return err
	}
	return statement.Close()
}

func (p Projection) Scan(rows *sql.Rows) (key string, id string, data string, err error) {
	values, err := scanValues(rows, p.Keys+len(p.Names)+1)
	if err != nil {
		return "", "", "", err
	}
	key, ok := ParameterKey(values[:p.Keys])
	if !ok {
		return "", "", "", nil
	}
	object := make(map[string]any, len(p.Names))
	for i, name := range p.Names {
		value := values[p.Keys+i]
		if name == "id" {
			if _, blob := value.([]byte); !blob {
				id = expressionText(value)
			}
		}
		if _, binary := value.([]byte); !binary {
			if text, ok := value.(string); ok && p.enumArrays[name] && strings.HasPrefix(text, "[") && json.Valid([]byte(text)) {
				value = json.RawMessage(text)
			}
			object[name] = value
		}
	}
	encoded, err := marshal(object)
	return key, id, string(encoded), err
}

func scanValues(rows *sql.Rows, count int) ([]any, error) {
	values := make([]any, count)
	targets := make([]any, count)
	for i := range values {
		targets[i] = &values[i]
	}
	return values, rows.Scan(targets...)
}

// ParameterKey uses the same representation for numerically equal integer and real values.
func ParameterKey(values []any) (string, bool) {
	normalized := make([]any, len(values))
	for i, value := range values {
		switch v := value.(type) {
		case string, int64:
			normalized[i] = value
		case float64:
			if v == 0 {
				v = 0 // Normalize negative zero.
			}
			normalized[i] = v
		case json.Number:
			if n, err := v.Int64(); err == nil {
				normalized[i] = n
				continue
			}
			n, err := v.Float64()
			if err != nil {
				return "", false
			}
			if n == 0 {
				n = 0
			}
			normalized[i] = n
		case bool:
			normalized[i] = 0
			if v {
				normalized[i] = 1
			}
		default:
			return "", false
		}
	}
	raw, err := marshal(normalized)
	return string(raw), err == nil
}

func marshal(v any) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte{'\n'}), nil
}

func BucketName(version int64, source, key string) string {
	return strconv.FormatInt(version, 10) + "#" + source + key
}

type IndexProjection struct {
	Projection
	Outputs int
}

func (index Index) Projection(table string, columns []Column) IndexProjection {
	expressions := append(slices.Clone(index.node.keys), index.outputs...)
	p := Projection{
		Columns: columns, Table: table, Keys: len(index.node.keys),
	}
	p.prepare(expressions, index.node.filters, index.node.functions, index.node.alias, index.node.table)
	return IndexProjection{Projection: p, Outputs: len(index.outputs)}
}

func (p IndexProjection) Scan(rows *sql.Rows) (key string, value string, err error) {
	values, err := scanValues(rows, p.Keys+p.Outputs+1)
	if err != nil {
		return "", "", err
	}
	key, ok := ParameterKey(values[:p.Keys])
	if !ok {
		return "", "", nil
	}
	value, ok = ParameterKey(values[p.Keys : p.Keys+p.Outputs])
	if !ok {
		return "", "", nil
	}
	return key, value, nil
}

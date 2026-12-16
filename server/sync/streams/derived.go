package streams

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

type derivedColumn struct {
	name       string
	expression []string
}

type scopeSource struct {
	alias   string
	columns []derivedColumn
	qualify bool
}

func parseDerived(tokens []string) (relation, error) {
	end := closingParen(tokens, 0)
	if end < 0 || end+1 >= len(tokens) {
		return relation{}, errors.New("a derived table requires an alias")
	}
	rest := tokens[end+1:]
	if strings.EqualFold(rest[0], "AS") {
		rest = rest[1:]
	}
	if len(rest) == 0 || name(rest[0]) == "" {
		return relation{}, errors.New("a derived table requires an alias")
	}
	r := relation{alias: name(rest[0]), subquery: tokens[1:end]}
	if len(rest) == 1 {
		return r, nil
	}
	if len(rest) < 4 || rest[1] != "(" || closingParen(rest, 1) != len(rest)-1 {
		return relation{}, errors.New("invalid derived table column names")
	}
	for _, column := range splitTop(rest[2:len(rest)-1], ",") {
		if len(column) != 1 || name(column[0]) == "" {
			return relation{}, errors.New("invalid derived table column name")
		}
		r.columnNames = append(r.columnNames, name(column[0]))
	}
	return r, nil
}

func expandDerived(parts selectParts, ctes map[string]string, depth int, prefix string) (selectParts, error) {
	if depth > 16 {
		return selectParts{}, errors.New("too many nested parameter queries or cyclic CTEs")
	}
	visible := make(map[string]scopeSource, len(parts.tables))
	var out selectParts
	for i, table := range parts.tables {
		statement := table.subquery
		if cte, exists := ctes[table.table]; exists && !table.qualified && !table.isFunction() && statement == nil {
			var err error
			statement, err = tokenize(cte)
			if err != nil {
				return selectParts{}, fmt.Errorf("CTE %s: %w", table.table, err)
			}
		}
		if statement == nil {
			exposed := table.alias
			if prefix != "" {
				table.alias = prefix + exposed
			}
			args, err := rewriteReferences(table.functionArgs, visible, soleSource(parts.tables[:i]))
			if err != nil {
				return selectParts{}, err
			}
			table.functionArgs = args
			visible[exposed] = scopeSource{alias: table.alias, qualify: prefix != ""}
			out.tables = append(out.tables, table)
			continue
		}
		inner, err := parseSelect(statement)
		if err != nil {
			return selectParts{}, err
		}
		inner, err = expandDerived(inner, ctes, depth+1, fmt.Sprintf("%s$derived%d$", prefix, i))
		if err != nil {
			return selectParts{}, err
		}
		columns, err := derivedColumns(inner.outputs, table.columnNames)
		if err != nil {
			return selectParts{}, err
		}
		visible[table.alias] = scopeSource{columns: columns}
		out.tables = append(out.tables, inner.tables...)
		out.conditions = append(out.conditions, inner.conditions...)
	}
	for _, projection := range parts.outputs {
		expression, explicit := projectionAlias(projection)
		if len(expression) == 1 && expression[0] == "*" {
			expression = []string{quote(parts.tables[0].alias), ".", "*"}
		}
		if len(expression) == 3 && expression[1] == "." && expression[2] == "*" {
			source := visible[name(expression[0])]
			if source.columns != nil {
				for _, column := range source.columns {
					out.outputs = append(out.outputs, withColumnName(column.expression, column.name))
				}
				continue
			}
		}
		column := explicit
		if column == "" {
			column = directColumnName(expression)
		}
		rewritten, err := rewriteReferences(expression, visible, soleSource(parts.tables))
		if err != nil {
			return selectParts{}, err
		}
		if column != "" {
			rewritten = withColumnName(rewritten, column)
		}
		out.outputs = append(out.outputs, rewritten)
	}
	for _, condition := range parts.conditions {
		expanded, err := rewriteReferences(condition, visible, soleSource(parts.tables))
		if err != nil {
			return selectParts{}, err
		}
		out.conditions = append(out.conditions, expanded)
	}
	return out, nil
}

func soleSource(tables []relation) string {
	if len(tables) == 1 {
		return tables[0].alias
	}
	return ""
}

func projectionAlias(tokens []string) ([]string, string) {
	parts := splitTop(tokens, "AS")
	if len(parts) == 2 && len(parts[1]) == 1 {
		if alias := name(parts[1][0]); alias != "" {
			return parts[0], alias
		}
	}
	return tokens, ""
}

func directColumnName(expression []string) string {
	expression = unwrap(expression)
	if len(expression) == 1 || (len(expression) == 3 && expression[1] == ".") {
		return name(expression[len(expression)-1])
	}
	return ""
}

func withColumnName(expression []string, column string) []string {
	return append(slices.Clone(expression), "AS", quote(column))
}

func derivedColumns(projections [][]string, names []string) ([]derivedColumn, error) {
	if len(names) != 0 && len(names) != len(projections) {
		return nil, fmt.Errorf("expected %d derived columns, got %d", len(names), len(projections))
	}
	columns := make([]derivedColumn, 0, len(projections))
	seen := make(map[string]bool)
	for i, projection := range projections {
		expression, label := projectionAlias(projection)
		if len(expression) == 0 || (len(expression) == 3 && expression[1] == "." && expression[2] == "*") {
			return nil, errors.New("wildcards are not allowed in subqueries or common table expressions")
		}
		if len(names) != 0 {
			label = names[i]
		} else if label == "" {
			label = directColumnName(expression)
		}
		if label == "" || seen[label] {
			return nil, fmt.Errorf("invalid or duplicate derived column %q", label)
		}
		seen[label] = true
		columns = append(columns, derivedColumn{name: label, expression: expression})
	}
	return columns, nil
}

func rewriteReferences(tokens []string, visible map[string]scopeSource, implicit string) ([]string, error) {
	if tokens == nil {
		return nil, nil
	}
	var out []string
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		n := name(token)
		if token == "(" && i+1 < len(tokens) && strings.EqualFold(tokens[i+1], "SELECT") {
			if end := closingParen(tokens, i); end >= 0 {
				out = append(out, tokens[i:end+1]...)
				i = end
				continue
			}
		}
		if n != "" && i+2 < len(tokens) && tokens[i+1] == "." {
			if source, ok := visible[n]; ok {
				column := tokens[i+2]
				if source.columns == nil {
					out = append(out, quote(source.alias), ".", column)
				} else {
					replaced, err := derivedReference(source, n, name(column))
					if err != nil {
						return nil, err
					}
					out = append(out, replaced...)
				}
				i += 2
				continue
			}
			out = append(out, tokens[i:i+3]...)
			i += 2
			continue
		}
		source := visible[implicit]
		if n != "" && (source.columns != nil || source.qualify) && canQualify(tokens, i) {
			if source.qualify {
				out = append(out, quote(source.alias), ".", token)
				continue
			}
			for _, column := range source.columns {
				if column.name == n {
					out = append(out, "(")
					out = append(out, column.expression...)
					token = ")"
					break
				}
			}
		}
		out = append(out, token)
	}
	return out, nil
}

func canQualify(tokens []string, i int) bool {
	if i+1 < len(tokens) && tokens[i+1] == "(" {
		return false
	}
	if i > 0 && slices.Contains([]string{"AS", "IN", "->", "->>"}, strings.ToUpper(tokens[i-1])) {
		return false
	}
	switch strings.ToUpper(tokens[i]) {
	case "AS", "TRUE", "FALSE", "NULL", "CASE", "WHEN", "THEN", "ELSE", "END",
		"BETWEEN", "NOT", "IS", "IN", "AND", "OR", "LIKE", "COLLATE", "FROM", "FOR":
		return false
	}
	return true
}

func derivedReference(source scopeSource, table, column string) ([]string, error) {
	for _, candidate := range source.columns {
		if column == candidate.name {
			result := append([]string{"("}, candidate.expression...)
			return append(result, ")"), nil
		}
	}
	return nil, fmt.Errorf("derived table %q has no column %q", table, column)
}

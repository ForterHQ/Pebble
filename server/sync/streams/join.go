package streams

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

type relation struct {
	table, alias string
	outputName   string
	qualified    bool
	functionArgs []string
	subquery     []string
	columnNames  []string
}

func (r relation) isFunction() bool { return r.functionArgs != nil }

type edge struct {
	relations [2]string
	expr      [2][]string
}

type rowFunction struct {
	alias, input string
}

type planNode struct {
	relation
	filters   []string
	keys      []string
	inputs    []requestValue
	functions []rowFunction
}

type Index struct {
	ID   string
	node planNode

	outputs     []string
	requestOnly []requestTest
	requestRows *requestRowQuery
	join        *joinPlan
}

func parseRelations(tokens []string) ([]relation, [][]string, error) {
	sources := splitTop(tokens, ",")
	var parts []relation
	var conditions [][]string
	for _, source := range sources {
		tables, joins, err := parseJoinSources(source)
		if err != nil {
			return nil, nil, err
		}
		parts = append(parts, tables...)
		conditions = append(conditions, joins...)
	}
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		if seen[part.alias] {
			return nil, nil, fmt.Errorf("duplicate source alias %q", part.alias)
		}
		seen[part.alias] = true
	}
	return parts, conditions, nil
}

func parseJoinSources(tokens []string) ([]relation, [][]string, error) {
	parts := splitTop(tokens, "JOIN")
	var tables []relation
	var conditions [][]string
	for i, part := range parts {
		if i < len(parts)-1 && len(part) > 0 && strings.EqualFold(part[len(part)-1], "INNER") {
			part = part[:len(part)-1]
		}
		if i < len(parts)-1 && len(part) > 0 {
			switch strings.ToUpper(part[len(part)-1]) {
			case "LEFT", "RIGHT", "FULL", "OUTER", "CROSS", "NATURAL":
				return nil, nil, errors.New("only INNER JOIN is supported")
			}
		}
		table := part
		if i > 0 {
			clauses := splitTop(part, "ON")
			if len(clauses) > 2 {
				return nil, nil, errors.New("invalid JOIN ON")
			}
			table = clauses[0]
			if len(clauses) == 2 {
				conditions = append(conditions, clauses[1])
			}
		}
		qualified := len(table) >= 3 && table[1] == "."
		if qualified {
			schema := name(table[0])
			if schema == "" {
				return nil, nil, fmt.Errorf("schema %q does not address the Turso source", table[0])
			}
			if schema != "main" && (!strings.HasSuffix(schema, "%") || !strings.HasPrefix("main", strings.TrimSuffix(schema, "%"))) {
				return nil, nil, fmt.Errorf("schema %q does not address the Turso source", table[0])
			}
			table = table[2:]
		}
		if len(table) > 0 && table[0] == "(" {
			r, err := parseDerived(table)
			if err != nil {
				return nil, nil, err
			}
			tables = append(tables, r)
			continue
		}
		if len(table) == 0 || name(table[0]) == "" {
			return nil, nil, errors.New("expected a Turso source table")
		}
		r := relation{table: name(table[0]), alias: name(table[0]), qualified: qualified}
		if len(table) > 1 && table[1] == "(" {
			if r.table != "json_each" {
				return nil, nil, fmt.Errorf("unsupported table-valued function %q", r.table)
			}
			end := closingParen(table, 1)
			if end < 3 || len(splitTop(table[2:end], ",")) != 1 {
				return nil, nil, errors.New("json_each requires one argument")
			}
			r.functionArgs = table[2:end]
			table = append([]string{table[0]}, table[end+1:]...)
		}
		switch {
		case len(table) == 2 && name(table[1]) != "":
			r.alias = name(table[1])
		case len(table) == 3 && strings.EqualFold(table[1], "AS") && name(table[2]) != "":
			r.alias = name(table[2])
		case len(table) != 1:
			return nil, nil, errors.New("expected a source table or INNER JOIN")
		}
		if !IsSourceTable(r.table) {
			return nil, nil, fmt.Errorf("invalid source table %q", r.table)
		}
		r.outputName = r.alias
		if len(table) == 1 && strings.HasSuffix(r.table, "%") {
			r.outputName = ""
		}
		tables = append(tables, r)
	}
	return tables, conditions, nil
}

func IsSourceTable(table string) bool {
	table = strings.ToLower(table)
	return table != "users" && !strings.HasPrefix(table, "_") && !strings.HasPrefix(table, "sqlite_") &&
		!strings.HasPrefix(table, "turso_") && !strings.HasPrefix(table, "sync_")
}

func lowerMetadata(tokens []string, alias string) []string {
	var out []string
	for i := 0; i < len(tokens); i++ {
		if i+4 < len(tokens) && name(tokens[i]) == alias && tokens[i+1] == "." && tokens[i+3] == "(" && tokens[i+4] == ")" {
			var expression string
			switch name(tokens[i+2]) {
			case "schema":
				expression = sourceSchemaSQL
			case "table_name":
				expression = sourceNameSQL
			case "table_suffix":
				expression = sourceSuffixSQL
			}
			if expression != "" {
				out = append(out, "(", expression, ")")
				i += 4
				continue
			}
		}
		out = append(out, tokens[i])
	}
	return out
}

func relationOf(tokens []string, fallback string) (string, error) {
	relation := ""
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i+1] != "." {
			continue
		}
		n := name(tokens[i])
		if n == "" || (relation != "" && n != relation) {
			return "", errors.New("scalar expressions must reference a single source table")
		}
		relation = n
	}
	if relation == "" {
		relation = fallback
	}
	return relation, nil
}

func dependency(tokens []string, nodes map[string]*planNode, fallback string) (string, error) {
	var alias string
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i+1] != "." {
			continue
		}
		node := nodes[name(tokens[i])]
		if node == nil {
			return "", fmt.Errorf("unknown source alias %q", tokens[i])
		}
		if alias != "" && alias != node.alias {
			return "", errors.New("scalar expressions must reference a single source row")
		}
		alias = node.alias
		i += 2
	}
	if alias == "" {
		alias = fallback
	}
	return alias, nil
}

func compileBranch(q Query, tables []relation, conditions [][]string, options compileOptions, depth int) (Query, error) {
	nodes := make(map[string]*planNode, len(tables))
	for _, table := range tables {
		if !table.isFunction() {
			nodes[table.alias] = &planNode{relation: table}
		}
	}
	for _, table := range tables {
		if !table.isFunction() {
			continue
		}
		if input, ok := parseRequestExpression(table.functionArgs); ok {
			var err error
			conditions, err = bindRequestFunction(table, q.Alias, input, conditions, nodes)
			if err != nil {
				return Query{}, err
			}
			continue
		}
		alias, err := dependency(table.functionArgs, nodes, q.Alias)
		if err != nil || nodes[alias] == nil {
			return Query{}, fmt.Errorf("json_each %q requires an expression from one source row", table.alias)
		}
		arg, err := scalar(lowerMetadata(table.functionArgs, alias))
		if err != nil {
			return Query{}, err
		}
		row := nodes[alias]
		row.functions = append(row.functions, rowFunction{table.alias, arg})
		nodes[table.alias] = row
	}
	var joins []edge
	for len(conditions) > 0 {
		factor := unwrap(conditions[0])
		conditions = conditions[1:]
		if test, ok := requestExpression(factor); ok {
			q.requestOnly = append(q.requestOnly, test)
			continue
		}
		if parts := splitTop(factor, "&&"); len(parts) == 2 {
			left, right := unwrap(parts[0]), unwrap(parts[1])
			if _, requestSide := parseRequestExpression(left); requestSide || isLookup(left, options.ctes) {
				left, right = right, left
			}
			row, value, err := expandOverlap(left, nodes, q.Alias)
			if err != nil {
				return Query{}, err
			}
			if input, requestSide := parseRequestExpression(right); requestSide {
				row.keys = append(row.keys, strings.Join(value, ""))
				row.inputs = append(row.inputs, requestValue{expression: &input, expand: true})
				continue
			}
			if isLookup(right, options.ctes) {
				factor = append(value, "IN", "(")
				factor = append(append(factor, right...), ")")
			} else {
				other, keys, err := expandOverlap(right, nodes, q.Alias)
				if err != nil {
					return Query{}, err
				}
				if row == other {
					return Query{}, errors.New("array overlap in a join must compare columns from different sources")
				}
				factor = append(append(value, "="), keys...)
			}
		}
		if parts := splitTop(factor, "IN"); len(parts) == 2 && len(parts[0]) != 0 && len(parts[1]) != 0 &&
			!strings.EqualFold(parts[0][len(parts[0])-1], "NOT") {
			expanded, filters, err := expandCorrelatedIn(parts, nodes, q.Alias, options)
			if err != nil {
				return Query{}, err
			}
			if expanded != nil {
				factor = expanded
				conditions = slices.Concat(filters, conditions)
			}
		}
		if parts := splitTop(factor, "IN"); len(parts) == 2 {
			_, scalarList := inValueList(parts[1])
			// A request value on the left partitions the buckets by each
			// element of the JSON value produced by the source row.
			if test, requestOnly := parseRequestExpression(unwrap(parts[0])); requestOnly && !scalarList {
				if len(parts[0]) == 0 || len(parts[1]) == 0 {
					return Query{}, errors.New("IN requires two operands")
				}
				param := requestValue{expression: &test}
				right := unwrap(parts[1])
				indexes, roots, err := compileInLookup(right, options, depth+1)
				if err != nil {
					return Query{}, err
				}
				if len(roots) > 0 {
					q.indexes = append(q.indexes, indexes...)
					for _, root := range roots {
						if root.requestRows != nil {
							root.requestRows.exists = &test
							continue
						}
						key := root.outputs[0]
						if root.join == nil {
							root.node.keys = append(root.node.keys, key)
							root.node.inputs = append(root.node.inputs, param)
						} else {
							prefix := len(root.node.keys) - len(root.join.result)
							keys := append(slices.Clone(root.node.keys[:prefix]), key)
							root.node.keys = append(keys, root.node.keys[prefix:]...)
							root.node.inputs = append(root.node.inputs, param)
						}
						root.outputs = nil
					}
					nodes[q.Alias].inputs = append(nodes[q.Alias].inputs, requestValue{lookups: roots})
					continue
				}
				if len(test.inputs) != 0 {
					alias, err := dependency(parts[1], nodes, q.Alias)
					if err != nil {
						return Query{}, err
					}
					expr, err := scalar(lowerMetadata(parts[1], alias))
					if err != nil {
						return Query{}, err
					}
					row := nodes[alias]
					alias = fmt.Sprintf("$in%d", len(row.functions))
					row.functions = append(row.functions, rowFunction{alias, expr})
					row.keys = append(row.keys, quote(alias)+"."+quote("value"))
					row.inputs = append(row.inputs, param)
					continue
				}
			}
		}
		for _, op := range []string{"IN", "="} {
			parts := splitTop(factor, op)
			if len(parts) != 2 || len(parts[0]) == 0 || len(parts[1]) == 0 {
				continue
			}
			param, ok := compileRequestValue(unwrap(parts[1]))
			if !ok && op != "IN" {
				param, ok = compileRequestValue(unwrap(parts[0]))
				if ok {
					parts[0], parts[1] = parts[1], parts[0]
				}
			}
			if op == "IN" && strings.EqualFold(parts[0][len(parts[0])-1], "NOT") {
				continue
			}
			if op == "IN" {
				if _, scalarList := inValueList(parts[1]); scalarList {
					continue
				}
			}
			alias, err := dependency(parts[0], nodes, q.Alias)
			if err != nil {
				return Query{}, err
			}
			if !ok && op == "IN" {
				var indexes []*Index
				indexes, param.lookups, err = compileInLookup(unwrap(parts[1]), options, depth+1)
				if err != nil {
					return Query{}, err
				}
				ok = len(param.lookups) != 0
				q.indexes = append(q.indexes, indexes...)
				if !ok {
					rightAlias, err := dependency(parts[1], nodes, q.Alias)
					if err != nil {
						return Query{}, err
					}
					if alias != rightAlias {
						_, keys, err := expandOverlap(parts[1], nodes, rightAlias)
						if err != nil {
							return Query{}, err
						}
						left, err := scalar(lowerMetadata(parts[0], alias))
						if err != nil {
							return Query{}, err
						}
						right := strings.Join(keys, " ")
						joins = addJoin(joins, alias, rightAlias, left, right)
						factor = nil
						break
					}
				}
			}
			if ok {
				row := nodes[alias]
				if row == nil {
					return Query{}, fmt.Errorf("unknown source alias %q", alias)
				}
				expr, err := scalar(lowerMetadata(parts[0], alias))
				if err != nil {
					return Query{}, err
				}
				param.expand = op == "IN"
				row.keys = append(row.keys, expr)
				row.inputs = append(row.inputs, param)
				factor = nil
				break
			}
			if op != "IN" {
				other, err := dependency(parts[1], nodes, alias)
				if err != nil {
					return Query{}, err
				}
				if alias != other {
					left, err := scalar(lowerMetadata(parts[0], alias))
					if err != nil {
						return Query{}, err
					}
					right, err := scalar(lowerMetadata(parts[1], other))
					if err != nil {
						return Query{}, err
					}
					joins = addJoin(joins, alias, other, left, right)
					factor = nil
					break
				}
			}
		}
		if factor == nil {
			continue
		}
		alias, err := dependency(factor, nodes, q.Alias)
		if err != nil {
			return Query{}, err
		}
		row := nodes[alias]
		if row == nil {
			return Query{}, fmt.Errorf("unknown source alias %q", alias)
		}
		expr, err := scalarPredicate(lowerMetadata(factor, alias))
		if err != nil {
			return Query{}, err
		}
		row.filters = append(row.filters, expr)
	}
	for _, row := range nodes {
		mergeScalarPartitions(row)
	}
	if len(joins) >= len(tables)-countFunctions(tables) || needsCorrelatedInputs(joins, nodes) {
		return compileJoinPlan(q, tables, nodes, joins)
	}
	seen := map[string]bool{q.Alias: true}
	var prepare func(string, int) error
	prepare = func(alias string, parent int) error {
		row := nodes[alias]
		for i, join := range joins {
			if i == parent || !slices.Contains(join.relations[:], alias) {
				continue
			}
			self := slices.Index(join.relations[:], alias)
			other := join.relations[1-self]
			if nodes[other] == nil || seen[other] {
				return errors.New("join keys must form a tree of source tables")
			}
			seen[other] = true
			if err := prepare(other, i); err != nil {
				return err
			}
			idx := &Index{node: *nodes[other], outputs: join.expr[1-self]}
			q.indexes = append(q.indexes, idx)
			row.keys = append(row.keys, join.expr[self]...)
			row.inputs = append(row.inputs, requestValue{lookups: []*Index{idx}})
		}
		mergeScalarPartitions(row)
		return nil
	}
	if err := prepare(q.Alias, -1); err != nil {
		return Query{}, err
	}
	for _, node := range nodes {
		if !seen[node.alias] {
			return Query{}, errors.New("each joined table requires an equality connecting it to the data source")
		}
	}
	root := nodes[q.Alias]
	q.partitions, q.inputs, q.filters, q.functions = root.keys, root.inputs, root.filters, root.functions
	return q, nil
}

func expandCorrelatedIn(parts [][]string, nodes map[string]*planNode, fallback string, options compileOptions) (factor []string, filters [][]string, err error) {
	right := unwrap(parts[1])
	if len(right) == 0 || !strings.EqualFold(right[0], "SELECT") {
		return nil, nil, nil
	}
	subquery, err := parseSelect(right)
	if err != nil {
		return nil, nil, err
	}
	if len(subquery.tables) != 1 || !subquery.tables[0].isFunction() {
		return nil, nil, nil
	}
	source := subquery.tables[0]
	if _, request := parseRequestExpression(source.functionArgs); request {
		return nil, nil, nil
	}
	if len(subquery.outputs) != 1 {
		return nil, nil, errors.New("an IN parameter query must select one column")
	}
	_, value, err := expandOverlap(source.functionArgs, nodes, fallback)
	if err != nil {
		return nil, nil, err
	}
	scope := map[string]scopeSource{source.alias: {alias: name(value[0]), qualify: true}}
	output, _ := projectionAlias(subquery.outputs[0])
	output, err = rewriteReferences(output, scope, source.alias)
	if err != nil {
		return nil, nil, err
	}
	for _, condition := range subquery.conditions {
		filter, err := rewriteReferences(condition, scope, source.alias)
		if err != nil {
			return nil, nil, err
		}
		alternatives, err := branches(filter, options.ctes, false)
		if err != nil {
			return nil, nil, err
		}
		if len(alternatives) == 1 {
			filters = append(filters, alternatives[0]...)
		} else {
			filters = append(filters, filter)
		}
	}
	return slices.Concat(parts[0], []string{"="}, output), filters, nil
}

func isLookup(tokens []string, ctes map[string]string) bool {
	if len(tokens) == 0 {
		return false
	}
	if strings.EqualFold(tokens[0], "SELECT") {
		return true
	}
	_, exists := ctes[name(tokens[0])]
	return len(tokens) == 1 && exists
}

func expandOverlap(tokens []string, nodes map[string]*planNode, fallback string) (*planNode, []string, error) {
	alias, err := dependency(tokens, nodes, fallback)
	if err != nil {
		return nil, nil, err
	}
	row := nodes[alias]
	if row == nil {
		return nil, nil, fmt.Errorf("unknown source alias %q", alias)
	}
	expression, err := scalar(lowerMetadata(tokens, alias))
	if err != nil {
		return nil, nil, err
	}
	expanded := row.alias + fmt.Sprintf("$overlap%d", len(row.functions))
	row.functions = append(row.functions, rowFunction{expanded, expression})
	nodes[expanded] = row
	return row, []string{quote(expanded), ".", "value"}, nil
}

func needsCorrelatedInputs(joins []edge, nodes map[string]*planNode) bool {
	seen := make(map[joinExpression]bool)
	for _, join := range joins {
		for side, alias := range join.relations {
			node := nodes[alias]
			for _, expression := range join.expr[side] {
				ref := joinExpression{alias, sourceExpression(expression, alias)}
				if seen[ref] {
					return true
				}
				seen[ref] = true
				if len(join.expr[side]) > 1 && slices.ContainsFunc(node.keys, func(key string) bool {
					return sourceExpression(key, alias) == ref.sql
				}) {
					return true
				}
			}
		}
	}
	return false
}

func countFunctions(tables []relation) int {
	count := 0
	for _, table := range tables {
		if table.isFunction() {
			count++
		}
	}
	return count
}

func addJoin(joins []edge, leftAlias, rightAlias, left, right string) []edge {
	for i := range joins {
		j := &joins[i]
		if j.relations == [2]string{rightAlias, leftAlias} {
			j.expr[0] = append(j.expr[0], right)
			j.expr[1] = append(j.expr[1], left)
			return joins
		}
		if j.relations == [2]string{leftAlias, rightAlias} {
			j.expr[0] = append(j.expr[0], left)
			j.expr[1] = append(j.expr[1], right)
			return joins
		}
	}
	return append(joins, edge{[2]string{leftAlias, rightAlias}, [2][]string{{left}, {right}}})
}

// An IN subquery is a parameter index generating the possible values of
// the left operand. Nested queries become earlier stages of the same lookup.
func compileInLookup(tokens []string, options compileOptions, depth int) (all, roots []*Index, err error) {
	if depth > 16 {
		return nil, nil, errors.New("too many nested parameter queries or cyclic CTEs")
	}
	if len(tokens) == 1 {
		statement, exists := options.ctes[name(tokens[0])]
		if !exists {
			return nil, nil, nil
		}
		tokens, err = tokenize(statement)
		if err != nil {
			return nil, nil, err
		}
	}
	if len(tokens) == 0 || !strings.EqualFold(tokens[0], "SELECT") {
		return nil, nil, nil
	}
	parts, err := parseSelect(tokens)
	if err != nil {
		return nil, nil, err
	}
	parts, err = expandDerived(parts, options.ctes, depth, "")
	if err != nil {
		return nil, nil, err
	}
	if len(parts.tables) == 1 && parts.tables[0].isFunction() {
		lookup, err := compileRequestRows(parts)
		if err != nil {
			return nil, nil, err
		}
		return nil, []*Index{{requestRows: lookup}}, nil
	}
	alternatives, err := compileSelectParts(parts, options, depth, true)
	if err != nil {
		return nil, nil, err
	}
	for _, q := range alternatives {
		index := &Index{
			node: planNode{
				relation: relation{table: q.Table, alias: q.Alias}, filters: q.filters, keys: q.partitions,
				inputs: q.inputs, functions: q.functions,
			},
			outputs: []string{q.outputs[0].sql}, requestOnly: q.requestOnly, join: q.join,
		}
		all = append(all, q.indexes...)
		all = append(all, index)
		roots = append(roots, index)
	}
	return all, roots, nil
}

package streams

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const decimalPattern = `-?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)`

var sqlToken = regexp.MustCompile(`^(?:\s+|--[^\n]*|/\*[\s\S]*?\*/|'(?:[^']|'')*'|"(?:[^"]|"")*"|[a-zA-Z_][a-zA-Z_0-9]*|` + decimalPattern + `(?:[Ee][+-]?[0-9]+)?|\?[0-9]*|\$[0-9]+|->>|->|&&|==|<=|>=|!=|<>|\|\||<<|>>|[\x01-\x03\[\].,;()*+/%=<>|&~-])`)
var decimalLiteral = regexp.MustCompile(`^` + decimalPattern + `$`)
var identifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]*$`)

// Query contains the data-side expressions and their request-side instantiation.
type Query struct {
	Table      string
	Alias      string
	Source     string
	tableName  string
	outputs    []output
	wildcard   bool
	wildcardAt int
	filters    []string
	partitions []string

	inputs      []requestValue
	requestOnly []requestTest
	indexes     []*Index
	functions   []rowFunction
	join        *joinPlan
}

type output struct{ name, sql, column string }
type requestValue struct {
	source, name string
	all          bool
	expand       bool

	expression   *requestTest
	lookups      []*Index
	intersection []requestValue
}

func tokenize(sql string) ([]string, error) {
	var tokens []string
	for sql != "" {
		part := sqlToken.FindString(sql)
		if part == "" {
			return nil, fmt.Errorf("unexpected SQL near %.24q", sql)
		}
		sql = sql[len(part):]
		if strings.TrimSpace(part) != "" && !strings.HasPrefix(part, "--") && !strings.HasPrefix(part, "/*") {
			tokens = append(tokens, part)
		}
	}
	return tokens, nil
}

func name(token string) string {
	if strings.HasPrefix(token, `"`) {
		return strings.ReplaceAll(token[1:len(token)-1], `""`, `"`)
	}
	if identifier.MatchString(token) {
		return strings.ToLower(token)
	}
	return ""
}

func splitTop(tokens []string, sep string) [][]string {
	depth, start, caseDepth, between := 0, 0, 0, false
	var out [][]string
	for i, token := range tokens {
		switch strings.ToUpper(token) {
		case "(", "[":
			depth++
		case ")", "]":
			depth--
		case "CASE":
			if depth == 0 {
				caseDepth++
			}
		case "END":
			if depth == 0 {
				caseDepth--
			}
		case "BETWEEN":
			if depth == 0 && caseDepth == 0 {
				between = true
			}
		case "AND":
			if between && depth == 0 && caseDepth == 0 {
				between = false
				continue
			}
		}
		if depth == 0 && caseDepth == 0 && strings.EqualFold(token, sep) {
			out = append(out, tokens[start:i])
			start = i + 1
		}
	}
	return append(out, tokens[start:])
}

func unwrap(tokens []string) []string {
	for len(tokens) > 2 && tokens[0] == "(" && tokens[len(tokens)-1] == ")" {
		depth, whole := 0, true
		for _, token := range tokens[:len(tokens)-1] {
			switch token {
			case "(":
				depth++
			case ")":
				depth--
			}
			if depth == 0 {
				whole = false
				break
			}
		}
		if !whole {
			break
		}
		tokens = tokens[1 : len(tokens)-1]
	}
	return tokens
}

func closingParen(tokens []string, start int) int {
	return closingDelimiter(tokens, start, "(", ")")
}

func closingDelimiter(tokens []string, start int, open, close string) int {
	depth := 0
	for i := start; i < len(tokens); i++ {
		switch tokens[i] {
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func branches(tokens []string, ctes map[string]string, negated bool) ([][][]string, error) {
	tokens = unwrap(tokens)
	if len(tokens) == 0 {
		return nil, errors.New("empty WHERE expression")
	}
	or, and := "OR", "AND"
	if negated {
		or, and = and, or
	}
	alternatives, conjunction := splitTop(tokens, or), splitTop(tokens, and)
	// OR has lower precedence in the source expression even when we are
	// applying NOT to each of its children.
	if len(alternatives) > 1 && (!negated || len(conjunction) == 1) {
		var out [][][]string
		for _, item := range alternatives {
			branch, err := branches(item, ctes, negated)
			if err != nil {
				return nil, err
			}
			out = append(out, branch...)
			if len(out) > 100 {
				return nil, errors.New("too many WHERE alternatives")
			}
		}
		return out, nil
	}
	if len(conjunction) > 1 {
		out := [][][]string{nil}
		for _, factor := range conjunction {
			parts, err := branches(factor, ctes, negated)
			if err != nil {
				return nil, err
			}
			if len(out)*len(parts) > 100 {
				return nil, errors.New("too many WHERE alternatives")
			}
			var expanded [][][]string
			for _, previous := range out {
				for _, next := range parts {
					expanded = append(expanded, append(slices.Clone(previous), next...))
				}
			}
			out = expanded
		}
		return out, nil
	}
	if strings.EqualFold(tokens[0], "NOT") {
		return branches(tokens[1:], ctes, !negated)
	}
	if negated {
		if parts := splitTop(tokens, "IN"); len(parts) == 2 && len(parts[0]) > 1 &&
			strings.EqualFold(parts[0][len(parts[0])-1], "NOT") && isLookup(unwrap(parts[1]), ctes) {
			tokens = slices.Concat(parts[0][:len(parts[0])-1], []string{"IN"}, parts[1])
		} else {
			tokens = slices.Concat([]string{"NOT", "("}, tokens, []string{")"})
		}
	}
	return [][][]string{{tokens}}, nil
}

func compileQuery(statement string, options compileOptions) ([]Query, error) {
	tokens, err := tokenize(statement)
	if err != nil {
		return nil, err
	}
	return compileSelect(tokens, options, 0, false)
}

func compileSelect(tokens []string, options compileOptions, depth int, lookup bool) ([]Query, error) {
	if depth > 16 {
		return nil, errors.New("too many nested parameter queries or cyclic CTEs")
	}
	parts, err := parseSelect(tokens)
	if err != nil {
		return nil, err
	}
	parts, err = expandDerived(parts, options.ctes, depth, "")
	if err != nil {
		return nil, err
	}
	return compileSelectParts(parts, options, depth, lookup)
}

type selectParts struct {
	outputs    [][]string
	tables     []relation
	conditions [][]string
}

func parseSelect(tokens []string) (selectParts, error) {
	if err := validateRuleSyntax(tokens); err != nil {
		return selectParts{}, err
	}
	if len(tokens) > 0 && tokens[len(tokens)-1] == ";" {
		tokens = tokens[:len(tokens)-1]
	}
	if len(tokens) < 4 || !strings.EqualFold(tokens[0], "SELECT") {
		return selectParts{}, errors.New("expected SELECT")
	}
	from := splitTop(tokens[1:], "FROM")
	if len(from) != 2 || len(from[1]) == 0 {
		return selectParts{}, errors.New("expected a source table")
	}
	where := splitTop(from[1], "WHERE")
	if len(where) > 2 {
		return selectParts{}, errors.New("invalid WHERE")
	}
	tables, conditions, err := parseRelations(where[0])
	if err != nil {
		return selectParts{}, err
	}
	if len(where) == 2 {
		conditions = append([][]string{where[1]}, conditions...)
	}
	outputs := from[0]
	// Replication and lookup results use set semantics.
	// SELECT DISTINCT does not affect how it compiles the projection.
	if len(outputs) > 0 && strings.EqualFold(outputs[0], "DISTINCT") {
		outputs = outputs[1:]
	}
	return selectParts{outputs: splitTop(outputs, ","), tables: tables, conditions: conditions}, nil
}

func validateRuleSyntax(tokens []string) error {
	for i, token := range tokens {
		switch strings.ToUpper(token) {
		case "==", "~", "COLLATE":
			return fmt.Errorf("Syntax error near %q", token)
		case "ILIKE":
			return errors.New("Unsupported binary operator")
		case "IS":
			j := i + 1
			if j < len(tokens) && strings.EqualFold(tokens[j], "NOT") {
				j++
			}
			if j == len(tokens) || !slices.Contains([]string{"NULL", "TRUE", "FALSE"}, strings.ToUpper(tokens[j])) {
				return errors.New("Syntax error: IS expects NULL, TRUE or FALSE")
			}
		case "IN":
			if i+1 < len(tokens) && tokens[i+1] == "(" {
				for rhs := tokens[i+1:]; len(rhs) > 1 && rhs[0] == "("; {
					end := closingParen(rhs, 0)
					if end <= 1 {
						return errors.New("Syntax error in IN expression")
					}
					rhs = rhs[1:end]
					if !strings.EqualFold(rhs[0], "SELECT") && len(splitTop(rhs, ",")) > 1 {
						return errors.New("Tuple values in IN expressions are not supported")
					}
				}
			}
		default:
			if strings.HasPrefix(token, "?") || strings.HasPrefix(token, "$") {
				return errors.New("SQL parameters are not allowed. Use auth.parameter(), subscription.parameter() or connection.parameter()")
			}
		}
		unary := i == 0 || expectsOperand(tokens[i-1])
		if token == "-" && unary {
			return errors.New("attach the minus sign to a number or use subtraction in a sync expression")
		}
		numeric := token[0] >= '0' && token[0] <= '9' ||
			len(token) > 1 && (token[0] == '.' || token[0] == '-' && token[1] != '>')
		if numeric && (!decimalLiteral.MatchString(token) || token[0] == '-' && !unary) {
			return fmt.Errorf("Syntax error near %q", token)
		}
	}
	return nil
}

func expectsOperand(previous string) bool {
	switch strings.ToUpper(previous) {
	case "SELECT", "DISTINCT", "WHERE", "ON", "IN", "AND", "OR", "NOT", "WHEN", "THEN", "ELSE", "BETWEEN",
		"(", "[", ",", "+", "-", "*", "/", "%", "=", "<", ">", "!=", "<>", "<=", ">=", "||", "->", "->>", "&", "&&", "|", "<<", ">>", "FROM", "FOR":
		return true
	default:
		return false
	}
}

func compileSelectParts(parts selectParts, options compileOptions, depth int, lookup bool) ([]Query, error) {
	outputs, tables := parts.outputs, parts.tables
	if lookup && len(outputs) != 1 {
		return nil, errors.New("an IN parameter query must select one column")
	}
	first := slices.IndexFunc(tables, func(table relation) bool { return !table.isFunction() })
	if first < 0 {
		return nil, errors.New("expected a physical source table")
	}
	dataTable := tables[first]
	// Qualified output expressions select the data source, regardless of join order.
	for _, expression := range outputs {
		alias, err := relationOf(expression, "")
		if err != nil {
			return nil, err
		}
		if alias != "" {
			i := slices.IndexFunc(tables, func(table relation) bool { return table.alias == alias && !table.isFunction() })
			if i < 0 {
				return nil, fmt.Errorf("unknown source alias %q", alias)
			}
			dataTable = tables[i]
			break
		}
	}
	q := Query{Table: dataTable.table, Alias: dataTable.alias, tableName: dataTable.outputName}
	for _, expr := range outputs {
		if slices.Equal(expr, []string{"*"}) || (len(expr) == 3 && name(expr[0]) == q.Alias && expr[1] == "." && expr[2] == "*") {
			if lookup {
				return nil, errors.New("wildcards are not allowed in IN parameter queries")
			}
			q.wildcard = true
			q.wildcardAt = len(q.outputs)
			continue
		}
		as := splitTop(expr, "AS")
		var alias string
		if len(as) == 1 && len(expr) > 0 {
			alias = name(expr[len(expr)-1])
		}
		if len(as) == 2 && len(as[1]) == 1 {
			alias = name(as[1][0])
			expr = as[0]
		}
		expr = unwrap(expr)
		if alias == "" && !lookup {
			return nil, errors.New("computed columns require AS and a column name")
		}
		if alias, err := relationOf(expr, q.Alias); err != nil || alias != q.Alias {
			return nil, errors.New("a projection must select from one source table")
		}
		sql, err := scalar(lowerMetadata(expr, q.Alias))
		if err != nil {
			return nil, err
		}
		column := ""
		if len(expr) == 1 || (len(expr) == 3 && expr[1] == ".") {
			column = name(expr[len(expr)-1])
		}
		q.outputs = append(q.outputs, output{alias, sql, column})
	}
	var conditions []string
	for _, condition := range parts.conditions {
		if len(conditions) != 0 {
			conditions = append(conditions, "AND")
		}
		conditions = append(conditions, "(")
		conditions = append(conditions, condition...)
		conditions = append(conditions, ")")
	}
	alternatives := [][][]string{nil}
	if len(conditions) != 0 {
		var err error
		alternatives, err = branches(conditions, options.ctes, false)
		if err != nil {
			return nil, err
		}
	}
	out := make([]Query, 0, len(alternatives))
	for _, conjunction := range alternatives {
		query, err := compileBranch(q, tables, conjunction, options, depth)
		if err != nil {
			return nil, err
		}
		out = append(out, query)
	}
	return out, nil
}

func (q Query) OutputTable() string { return q.tableName }

func (q Query) OutputTableFor(table string) string {
	if q.tableName != "" {
		return q.tableName
	}
	return table
}

func requestParam(tokens []string) (requestValue, bool) {
	if len(tokens) == 5 && name(tokens[0]) == "auth" && tokens[1] == "." && name(tokens[2]) == "user_id" && tokens[3] == "(" && tokens[4] == ")" {
		return requestValue{source: "auth", name: "sub"}, true
	}
	if len(tokens) == 5 && tokens[1] == "." && name(tokens[2]) == "parameters" && tokens[3] == "(" && tokens[4] == ")" {
		switch source := name(tokens[0]); source {
		case "auth", "subscription", "connection":
			return requestValue{source: source, all: true}, true
		}
	}
	if len(tokens) == 6 && tokens[1] == "." && name(tokens[2]) == "parameter" && tokens[3] == "(" && strings.HasPrefix(tokens[4], "'") && tokens[5] == ")" {
		key := strings.ReplaceAll(tokens[4][1:len(tokens[4])-1], "''", "'")
		switch source := name(tokens[0]); source {
		case "auth", "subscription", "connection":
			return requestValue{source: source, name: key}, true
		}
	}
	return requestValue{}, false
}

func scalar(tokens []string) (string, error) {
	if len(tokens) == 0 {
		return "", errors.New("empty scalar expression")
	}
	var err error
	tokens, err = lowerSubstring(tokens)
	if err != nil {
		return "", err
	}
	tokens = lowerScalarSyntax(tokens)
	depth := 0
	for i, token := range tokens {
		switch strings.ToUpper(token) {
		case "(":
			depth++
		case ")":
			depth--
		case "LIKE":
			return "", errors.New("sync filters support exact text comparisons instead of LIKE")
		case "SELECT", "FROM", "JOIN", "WITH", "UNION", "EXCEPT", "INTERSECT", "ORDER", "LIMIT", "GROUP", "HAVING", "OVER", "CURRENT_DATE", "CURRENT_TIME", "CURRENT_TIMESTAMP", ";", "&&":
			return "", fmt.Errorf("unsupported scalar expression near %q", token)
		}
		if depth < 0 {
			return "", errors.New("unbalanced parentheses")
		}
		if i+1 < len(tokens) && tokens[i+1] == "(" {
			switch strings.ToUpper(token) {
			case "IN", "IS", "NOT", "BETWEEN", "AND", "OR", "CASE", "WHEN", "THEN", "ELSE":
			default:
				if function := name(token); function != "" {
					end := closingParen(tokens, i+1)
					if end < 0 {
						return "", errors.New("unbalanced parentheses")
					}
					if err := validateScalarCall(function, tokens[i+2:end]); err != nil {
						return "", err
					}
				}
			}
		}
		if i+3 < len(tokens) && tokens[i+1] == "." && tokens[i+3] == "(" {
			return "", fmt.Errorf("unsupported parameter expression near %q", token)
		}
	}
	if depth != 0 {
		return "", errors.New("unbalanced parentheses")
	}
	return strings.Join(tokens, " "), nil
}

func inValueList(tokens []string) ([]string, bool) {
	tokens = unwrap(tokens)
	if len(tokens) < 3 {
		return nil, false
	}
	open, close := "(", ")"
	switch strings.ToUpper(tokens[0]) {
	case "ROW":
	case "ARRAY":
		open, close = "[", "]"
	default:
		return nil, false
	}
	if tokens[1] != open || closingDelimiter(tokens, 1, open, close) != len(tokens)-1 {
		return nil, false
	}
	return tokens[2 : len(tokens)-1], true
}

func lowerScalarSyntax(tokens []string) []string {
	var out []string
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		switch strings.ToUpper(token) {
		case "IN":
			right := tokens[i+1:]
			// Identify just the list operand, which may be followed by
			// another operator or the end of the containing expression.
			end := -1
			if len(right) >= 2 {
				switch right[1] {
				case "(":
					end = closingParen(right, 1)
				case "[":
					end = closingDelimiter(right, 1, "[", "]")
				}
			}
			if end >= 0 {
				if list, ok := inValueList(right[:end+1]); ok {
					out = append(out, token, "(")
					out = append(out, lowerScalarSyntax(list)...)
					out = append(out, ")")
					i += end + 1
					continue
				}
			}
		case "IS":
			out = append(out, token)
			if i+1 < len(tokens) && strings.EqualFold(tokens[i+1], "NOT") {
				i++
				out = append(out, tokens[i])
			}
			if i+1 < len(tokens) {
				switch strings.ToUpper(tokens[i+1]) {
				case "TRUE":
					i++
					out = append(out, "1")
				case "FALSE":
					i++
					out = append(out, "0")
				}
			}
			continue
		case "ISNULL":
			out = append(out, "IS", "NULL")
			continue
		case "NOTNULL":
			out = append(out, "IS", "NOT", "NULL")
			continue
		}
		out = append(out, token)
	}
	return out
}

// Rule queries allow scalar functions with these argument counts.
// A zero maximum means that the compiler imposes no upper bound.
var scalarFunctions = map[string][2]int{
	"hex": {1, 1}, "ifnull": {2, 0}, "iif": {3, 3}, "instr": {2, 2},
	"length": {1, 1}, "lower": {1, 1}, "substring": {2, 3}, "typeof": {1, 1},
	"upper": {1, 1}, "json_array_length": {1, 2}, "json_extract": {2, 0},
	"unixepoch": {1, 0}, "datetime": {1, 0}, "base64": {1, 1}, "json_keys": {1, 1},
	"uuid_blob": {1, 1}, "st_asgeojson": {1, 1}, "st_astext": {1, 1},
	"st_x": {1, 1}, "st_y": {1, 1},
}

func validateScalarCall(function string, args []string) error {
	if function == "cast" {
		parts := splitTop(args, "AS")
		if len(parts) == 2 && len(parts[0]) > 0 && len(parts[1]) == 1 {
			switch name(parts[1][0]) {
			case "text", "numeric", "integer", "real", "blob":
				return nil
			}
		}
		return errors.New("Invalid SQLite cast")
	}
	limits, ok := scalarFunctions[function]
	if !ok {
		return fmt.Errorf("Unknown function %q", function)
	}
	count := 0
	if len(args) != 0 {
		for _, arg := range splitTop(args, ",") {
			if len(arg) == 0 {
				return fmt.Errorf("empty argument to %q", function)
			}
			count++
		}
	}
	if count < limits[0] {
		return fmt.Errorf("Expected at least %d arguments for %s", limits[0], function)
	}
	if limits[1] != 0 && count > limits[1] {
		return fmt.Errorf("Expected at most %d arguments for %s", limits[1], function)
	}
	return nil
}

// Translate the substring FROM/FOR syntax into a SQLite function call.
func lowerSubstring(tokens []string) ([]string, error) {
	for i := 0; i+1 < len(tokens); i++ {
		if !strings.EqualFold(tokens[i], "substring") || tokens[i+1] != "(" {
			continue
		}
		end := closingParen(tokens, i+1)
		if end < 0 {
			return nil, errors.New("unbalanced substring arguments")
		}
		args := tokens[i+2 : end]
		from := splitTop(args, "FROM")
		length := splitTop(from[len(from)-1], "FOR")
		if len(from) == 1 && len(length) == 1 {
			continue
		}
		if len(from) > 2 || len(length) > 2 || len(from[0]) == 0 ||
			len(length[0]) == 0 || (len(length) == 2 && len(length[1]) == 0) {
			return nil, errors.New("invalid substring arguments")
		}
		value, start := length[0], []string{"1"}
		if len(from) == 2 {
			value, start = from[0], length[0]
		}
		replacement := append([]string{"substring", "("}, value...)
		replacement = append(append(replacement, ","), start...)
		if len(length) == 2 {
			replacement = append(append(replacement, ","), length[1]...)
		}
		replacement = append(replacement, ")")
		tokens = slices.Concat(tokens[:i], replacement, tokens[end+1:])
	}
	return tokens, nil
}

func scalarPredicate(tokens []string) (string, error) {
	tokens = unwrap(tokens)
	parts := splitTop(tokens, "IN")
	if overlap := splitTop(tokens, "&&"); len(overlap) == 2 {
		left, err := scalar(overlap[0])
		if err != nil {
			return "", err
		}
		right, err := scalar(overlap[1])
		if err != nil {
			return "", err
		}
		return "EXISTS(SELECT 1 FROM json_each(" + left + ") AS lhs JOIN json_each(" + right + ") AS rhs ON +lhs.value = +rhs.value)", nil
	}
	if len(parts) != 2 || len(parts[0]) == 0 || len(parts[1]) == 0 {
		return scalar(tokens)
	}
	if list, ok := inValueList(parts[1]); ok {
		lowered := append(slices.Clone(parts[0]), "IN", "(")
		lowered = append(lowered, list...)
		return scalar(append(lowered, ")"))
	}
	negated := strings.EqualFold(parts[0][len(parts[0])-1], "NOT")
	if negated {
		parts[0] = parts[0][:len(parts[0])-1]
	}
	left, err := scalar(parts[0])
	if err != nil {
		return "", err
	}
	right, err := scalar(unwrap(parts[1]))
	if err != nil {
		return "", err
	}
	operator := " IN "
	if negated {
		operator = " NOT IN "
	}
	return "CASE WHEN json_type(" + right + ") = 'array' THEN +(" + left + ")" +
		operator + "(SELECT +value FROM json_each(" + right + ")) END", nil
}

func (q Query) sharesStaticResolver(other Query) bool {
	if len(q.indexes) > 0 || len(other.indexes) > 0 || !sameRequestInputs(q.inputs, other.inputs) {
		return false
	}
	return slices.EqualFunc(q.requestOnly, other.requestOnly, func(a, b requestTest) bool {
		return a.sql == b.sql && sameRequestInputs(a.inputs, b.inputs)
	})
}

func sameRequestInputs(a, b []requestValue) bool {
	return slices.EqualFunc(a, b, func(a, b requestValue) bool {
		if a.source != b.source || a.name != b.name || a.all != b.all || a.expand != b.expand ||
			len(a.lookups) != 0 || len(b.lookups) != 0 || !sameRequestInputs(a.intersection, b.intersection) {
			return false
		}
		if a.expression == nil || b.expression == nil {
			return a.expression == b.expression
		}
		return a.expression.sql == b.expression.sql && sameRequestInputs(a.expression.inputs, b.expression.inputs)
	})
}

func (q Query) sameOutput(other Query) bool {
	return q.Table == other.Table && q.wildcard == other.wildcard && q.wildcardAt == other.wildcardAt &&
		slices.EqualFunc(q.outputs, other.outputs, func(a, b output) bool {
			return a.name == b.name && a.column == b.column &&
				sourceExpression(a.sql, q.Alias) == sourceExpression(b.sql, other.Alias)
		}) &&
		sameSourceExpressions(q.filters, q.Alias, other.filters, other.Alias) &&
		sameSourceExpressions(q.partitions, q.Alias, other.partitions, other.Alias) &&
		slices.Equal(q.functions, other.functions)
}

func sameSourceExpressions(a []string, aAlias string, b []string, bAlias string) bool {
	return slices.EqualFunc(a, b, func(left, right string) bool {
		return sourceExpression(left, aAlias) == sourceExpression(right, bAlias)
	})
}

func sourceExpression(sql, alias string) string {
	tokens, err := tokenize(sql)
	if err != nil {
		return sql
	}
	for _, token := range tokens {
		if strings.EqualFold(token, "SELECT") {
			// Lowered predicates can contain their own SQL scope.
			return sql
		}
	}
	for i := 0; i+2 < len(tokens); i++ {
		if name(tokens[i]) == alias && tokens[i+1] == "." && name(tokens[i+2]) != "" {
			tokens[i] = "@source"
		}
	}
	return strings.Join(tokens, " ")
}

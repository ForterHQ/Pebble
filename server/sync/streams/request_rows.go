package streams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type requestRowQuery struct {
	args       requestTest
	parameters []requestValue
	values     []string
	from       string
	filters    []string
	exists     *requestTest
}

func compileRequestRows(parts selectParts) (*requestRowQuery, error) {
	if len(parts.outputs) != 1 {
		return nil, errors.New("an IN parameter query must select one column")
	}
	source := parts.tables[0]
	input, ok := parseRequestExpression(source.functionArgs)
	if !ok {
		return nil, errors.New("a request-side json_each must use only request data or constants")
	}
	expression, _ := projectionAlias(parts.outputs[0])
	if len(expression) == 1 && expression[0] == "*" || len(expression) == 3 && expression[1] == "." && expression[2] == "*" {
		return nil, errors.New("wildcards are not allowed in IN parameter queries")
	}
	value, err := scalar(expression)
	if err != nil {
		return nil, err
	}
	query := &requestRowQuery{args: input, values: []string{value}, from: "json_each(?1)" + " AS " + quote(source.alias)}
	for _, filter := range parts.conditions {
		predicate, err := query.compileFilter(filter)
		if err != nil {
			return nil, err
		}
		query.filters = append(query.filters, predicate)
	}
	return query, nil
}

func (q requestRowQuery) resolve(ctx context.Context, params Parameters) ([][]any, error) {
	var input any
	if err := params.evaluate(ctx, q.args, &input); err != nil {
		return nil, err
	}
	raw, err := requestJSONEachInput(input)
	if err != nil || raw == "" {
		return nil, err
	}
	parameters, err := params.arguments(q.parameters)
	if err != nil {
		return nil, err
	}
	args := append([]any{raw}, parameters...)
	values := q.values
	filters := q.filters
	expression := strings.Join(values, ",")
	if expression == "" {
		expression = "1"
	}
	sql := "SELECT DISTINCT " + expression + " FROM " + q.from
	limit := maxBuckets + 1
	if q.exists != nil {
		var value any
		if err := params.evaluate(ctx, *q.exists, &value); err != nil {
			return nil, err
		}
		args = append(args, value)
		filters = append(append([]string{}, filters...), "+("+values[0]+") = ?")
		limit = 1
	}
	if len(filters) != 0 {
		sql += " WHERE (" + strings.Join(filters, ") AND (") + ")"
	}
	sql += " LIMIT ?"
	rows, err := ruleDB.QueryContext(ctx, sql, append(args, limit)...)
	if err != nil {
		return nil, requestExpressionError(err)
	}
	defer rows.Close()
	var result [][]any
	for rows.Next() {
		values, err := scanValues(rows, max(1, len(q.values)))
		if err != nil {
			return nil, err
		}
		if q.exists != nil || len(q.values) == 0 {
			return [][]any{{}}, nil
		}
		if _, valid := ParameterKey(values); valid {
			result = append(result, values)
		}
	}
	return result, requestExpressionError(rows.Err())
}

func requestJSONEachInput(value any) (string, error) {
	if value == nil {
		return "", nil
	}
	input, err := sqliteRequestValue(value)
	if err != nil {
		return "", err
	}
	raw, ok := input.(string)
	if !ok {
		return "", requestEvaluationError{fmt.Errorf("Expected json_each to be called with a string, got %v", input)}
	}
	if !json.Valid([]byte(raw)) {
		return "", requestEvaluationError{errors.New("Expected JSON string")}
	}
	return raw, nil
}

// Request table-valued functions are evaluated once per subscription. Their
// projected key columns stay correlated as a tuple when resolving a bucket.
func bindRequestFunction(function relation, source string, input requestTest, conditions [][]string,
	nodes map[string]*planNode) ([][]string, error) {
	query := &requestRowQuery{args: input, from: "json_each(?1)" + " AS " + quote(function.alias)}
	var target *planNode
	var keys []string
	var remaining [][]string
	for _, condition := range conditions {
		condition = unwrap(condition)
		if !referencesSource(condition, function.alias) {
			remaining = append(remaining, condition)
			continue
		}
		parts := splitTop(condition, "=")
		if len(parts) == 1 {
			parts = splitTop(condition, "==")
		}
		if len(parts) == 2 && referencesSource(parts[1], function.alias) {
			parts[0], parts[1] = parts[1], parts[0]
		}
		requestOnly := false
		if len(parts) == 2 {
			_, requestOnly = parseRequestExpression(parts[1])
		}
		if len(parts) == 2 && !requestOnly && !referencesSource(parts[1], function.alias) {
			alias, err := dependency(parts[1], nodes, source)
			if err != nil {
				return nil, err
			}
			node := nodes[alias]
			if node == nil || (target != nil && node != target) {
				return nil, fmt.Errorf("request function %q must match keys on a single source table", function.alias)
			}
			if relation, err := relationOf(parts[0], function.alias); err != nil || relation != function.alias {
				return nil, errors.New("request table projection must select from one source")
			}
			key, err := scalar(lowerMetadata(parts[1], alias))
			if err != nil {
				return nil, err
			}
			value, err := scalar(parts[0])
			if err != nil {
				return nil, err
			}
			target = node
			keys = append(keys, key)
			query.values = append(query.values, value)
		} else {
			predicate, err := query.compileFilter(condition)
			for other := range nodes {
				if referencesSource(condition, other) {
					return nil, errors.New("request table filters must reference only the function")
				}
			}
			if err != nil {
				return nil, err
			}
			query.filters = append(query.filters, predicate)
		}
	}
	if target == nil {
		target = nodes[source]
	}
	target.keys = append(target.keys, keys...)
	target.inputs = append(target.inputs, requestValue{lookups: []*Index{{requestRows: query}}})
	return remaining, nil
}

func referencesSource(tokens []string, source string) bool {
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i+1] == "." && name(tokens[i]) == source {
			return true
		}
	}
	return false
}

func (q *requestRowQuery) compileFilter(tokens []string) (string, error) {
	var lowered []string
	for len(tokens) != 0 {
		if value, width := readRequestParam(tokens); width != 0 {
			q.parameters = append(q.parameters, value)
			lowered = append(lowered, "?"+strconv.Itoa(len(q.parameters)+1))
			tokens = tokens[width:]
			continue
		}
		lowered = append(lowered, tokens[0])
		tokens = tokens[1:]
	}
	return scalarPredicate(lowered)
}

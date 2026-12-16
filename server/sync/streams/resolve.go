package streams

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"pebble/server/sync/protocol"
)

type Parameters struct {
	Auth         map[string]any
	Connection   map[string]json.RawMessage
	Subscription map[string]json.RawMessage
	checkpoint   int64
	lookupBudget *int
	lookupCache  *ParameterLookupCache
}

func (p Parameters) value(input requestValue) any {
	var value any
	switch input.source {
	case "auth":
		value = p.Auth
	case "connection":
		value = p.Connection
	case "subscription":
		value = p.Subscription
	}
	if input.all || input.name == "$" {
		return value
	}
	path := []string{input.name}
	// A path beginning with '$.' traverses nested request parameters.
	// A bare argument, including a key containing dots, is one lookup.
	if strings.HasPrefix(input.name, "$") {
		path = strings.Split(input.name, ".")[1:]
	}
	for _, key := range path {
		switch object := value.(type) {
		case map[string]any:
			value = object[key]
		case map[string]json.RawMessage:
			d := json.NewDecoder(bytes.NewReader(object[key]))
			d.UseNumber()
			value = nil
			_ = d.Decode(&value)
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(object) || strconv.Itoa(i) != key {
				return nil
			}
			value = object[i]
		default:
			return nil
		}
	}
	return value
}

type requestTest struct {
	sql    string
	inputs []requestValue
}

type requestEvaluationError struct{ error }

// ExpressionError identifies invalid input values reported by a scalar evaluator.
func ExpressionError(err error) (error, bool) {
	if err == nil {
		return nil, false
	}
	if message, ok := strings.CutPrefix(err.Error(), expressionErrorPrefix); ok {
		return errors.New(message), true
	}
	return err, strings.Contains(err.Error(), "malformed JSON") || strings.Contains(err.Error(), "JSON path error")
}

func requestExpressionError(err error) error {
	if cause, ok := ExpressionError(err); ok {
		return requestEvaluationError{cause}
	}
	return err
}

func (p Parameters) arguments(inputs []requestValue) ([]any, error) {
	args := make([]any, len(inputs))
	for i, input := range inputs {
		value, err := sqliteRequestValue(p.value(input))
		if err != nil {
			return nil, err
		}
		args[i] = value
	}
	return args, nil
}

func sqliteRequestValue(value any) (any, error) {
	switch value := value.(type) {
	case json.Number:
		if number, err := value.Int64(); err == nil {
			return number, nil
		}
		return value.Float64()
	case []any, map[string]any, map[string]json.RawMessage:
		raw, err := marshal(value)
		return string(raw), err
	case bool:
		if value {
			return int64(1), nil
		}
		return int64(0), nil
	default:
		return value, nil
	}
}

func (p Parameters) evaluate(ctx context.Context, test requestTest, target any) error {
	args, err := p.arguments(test.inputs)
	if err != nil {
		return err
	}
	err = ruleDB.QueryRowContext(ctx, "SELECT "+test.sql, args...).Scan(target)
	return requestExpressionError(err)
}

func (p Parameters) allows(ctx context.Context, test requestTest) (bool, error) {
	var match int64
	test.sql = "CASE WHEN (" + test.sql + ") THEN 1 ELSE 0 END"
	err := p.evaluate(ctx, test, &match)
	return match != 0, err
}

func requestExpression(tokens []string) (requestTest, bool) {
	test, ok := parseRequestExpression(tokens)
	return test, ok && len(test.inputs) > 0
}

func parseRequestExpression(tokens []string) (requestTest, bool) {
	test := requestTest{}
	var sql []string
	for i := 0; i < len(tokens); {
		if value, width := readRequestParam(tokens[i:]); width != 0 {
			test.inputs = append(test.inputs, value)
			sql = append(sql, fmt.Sprintf("?%d", len(test.inputs)))
			i += width
			continue
		}
		token := tokens[i]
		switch strings.ToUpper(token) {
		case "NULL", "TRUE", "FALSE", "IS", "NOT", "IN", "LIKE", "BETWEEN", "AND", "OR", "ARRAY", "ROW",
			"CASE", "WHEN", "THEN", "ELSE", "END", "AS", "CAST", "TEXT", "INTEGER", "REAL", "NUMERIC", "BLOB", "FROM", "FOR":
		default:
			if i+1 < len(tokens) && tokens[i+1] == "(" {
				if _, ok := scalarFunctions[name(token)]; ok {
					break
				}
			}
			if name(token) != "" || token == ";" {
				return requestTest{}, false
			}
		}
		sql = append(sql, token)
		i++
	}
	var err error
	test.sql, err = scalarPredicate(sql)
	return test, err == nil
}

func compileRequestValue(tokens []string) (requestValue, bool) {
	if param, ok := requestParam(tokens); ok {
		return param, true
	}
	expr, ok := requestExpression(tokens)
	if !ok {
		return requestValue{}, false
	}
	return requestValue{expression: &expr}, true
}

func readRequestParam(tokens []string) (requestValue, int) {
	for _, width := range []int{6, 5} {
		if len(tokens) >= width {
			if param, ok := requestParam(tokens[:width]); ok {
				return param, width
			}
		}
	}
	return requestValue{}, 0
}

func (q Query) resolve(ctx context.Context, tx *sql.Tx, params Parameters) ([]string, error) {
	for _, test := range q.requestOnly {
		ok, err := params.allows(ctx, test)
		if err != nil || !ok {
			return nil, err
		}
	}
	keys, err := resolveInputs(ctx, tx, params, q.inputs)
	if err != nil {
		return nil, err
	}
	if q.join != nil && len(keys) != 0 {
		keys, err = q.join.resolve(ctx, tx, params, keys)
		if err != nil {
			return nil, err
		}
	}
	resolved := make([]string, 0, len(keys))
	for _, values := range keys {
		if len(values) != len(q.partitions) {
			continue
		}
		if key, ok := ParameterKey(values); ok {
			resolved = append(resolved, key)
		}
	}
	return resolved, nil
}

func resolveInputs(ctx context.Context, tx *sql.Tx, params Parameters, inputs []requestValue) ([][]any, error) {
	return resolveInputCombinations(ctx, tx, params, inputs, maxBuckets, bucketLimitError)
}

func resolveLookupInputs(ctx context.Context, tx *sql.Tx, params Parameters, inputs []requestValue) ([][]any, error) {
	return resolveInputCombinations(ctx, tx, params, inputs, maxParameterQueryResults, func(count int) error {
		return ParameterLookupLimitError{Count: count}
	})
}

func resolveInputCombinations(ctx context.Context, tx *sql.Tx, params Parameters, inputs []requestValue, limit int, exceeded func(int) error) ([][]any, error) {
	keys := [][]any{{}}
	for _, input := range inputs {
		deduplicated, err := resolveInput(ctx, tx, params, input)
		if err != nil {
			return nil, err
		}
		count := len(keys) * len(deduplicated)
		if count > limit {
			return nil, exceeded(count)
		}
		next := make([][]any, 0, count)
		for _, prefix := range keys {
			for _, item := range deduplicated {
				next = append(next, append(slices.Clone(prefix), item...))
			}
		}
		keys = next
	}
	return keys, nil
}

func resolveInput(ctx context.Context, tx *sql.Tx, params Parameters, input requestValue) ([][]any, error) {
	var values [][]any
	switch {
	case len(input.intersection) != 0:
		for i, operand := range input.intersection {
			resolved, err := resolveInput(ctx, tx, params, operand)
			if err != nil {
				return nil, err
			}
			if i == 0 {
				values = resolved
			} else {
				allowed := make(map[string]bool, len(resolved))
				for _, tuple := range resolved {
					key, _ := ParameterKey(tuple)
					allowed[key] = true
				}
				values = slices.DeleteFunc(values, func(tuple []any) bool {
					key, _ := ParameterKey(tuple)
					return !allowed[key]
				})
			}
			if len(values) == 0 {
				return nil, nil
			}
		}
	case len(input.lookups) != 0:
		for _, index := range input.lookups {
			resolved, err := index.resolve(ctx, tx, params)
			if err != nil {
				return nil, err
			}
			values = append(values, resolved...)
		}
	default:
		value := params.value(input)
		if input.expression != nil {
			if err := params.evaluate(ctx, *input.expression, &value); err != nil {
				return nil, err
			}
		}
		if input.expand {
			raw, err := requestJSONEachInput(value)
			if err != nil || raw == "" {
				return nil, err
			}
			query := "SELECT value FROM json_each(?)"
			rows, err := ruleDB.QueryContext(ctx, query, raw)
			if err != nil {
				return nil, requestExpressionError(err)
			}
			for rows.Next() {
				item, err := scanValues(rows, 1)
				if err != nil {
					rows.Close()
					return nil, err
				}
				values = append(values, item)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return nil, requestExpressionError(err)
			}
		} else {
			values = [][]any{{value}}
		}
	}
	var deduplicated [][]any
	seen := make(map[string]bool)
	for _, tuple := range values {
		if encoded, ok := ParameterKey(tuple); ok && !seen[encoded] {
			seen[encoded] = true
			deduplicated = append(deduplicated, tuple)
		}
	}
	return deduplicated, nil
}

func (i Index) resolve(ctx context.Context, tx *sql.Tx, params Parameters) ([][]any, error) {
	for _, test := range i.requestOnly {
		ok, err := params.allows(ctx, test)
		if err != nil || !ok {
			return nil, err
		}
	}
	if i.requestRows != nil {
		return i.requestRows.resolve(ctx, params)
	}
	inputs, err := resolveLookupInputs(ctx, tx, params, i.node.inputs)
	if err != nil {
		return nil, err
	}
	if i.join != nil && len(inputs) != 0 {
		inputs, err = i.join.resolve(ctx, tx, params, inputs)
		if err != nil {
			return nil, err
		}
	}
	return i.lookup(ctx, tx, inputs, params)
}

func (i Index) lookup(ctx context.Context, tx *sql.Tx, inputs [][]any, params Parameters) ([][]any, error) {
	var result [][]any
	seen := make(map[string]bool)
	keys := make(map[string]bool, len(inputs))
	if len(inputs) > maxParameterQueryResults {
		return nil, ParameterLookupLimitError{Count: len(inputs)}
	}
	budget := params.lookupBudget
	remaining := maxParameterQueryResults
	if budget != nil {
		remaining = *budget
	}
	for _, input := range inputs {
		if len(input) != len(i.node.keys) {
			continue
		}
		key, valid := ParameterKey(input)
		if !valid || keys[key] {
			continue
		}
		keys[key] = true
		encodedResults, err := params.lookupCache.results(ctx, tx, ParameterLookup{i.ID, key}, params.checkpoint, remaining)
		if err != nil {
			return nil, err
		}
		for _, encoded := range encodedResults {
			var values []json.RawMessage
			if err := json.Unmarshal([]byte(encoded), &values); err != nil {
				return nil, errors.New("invalid parameter index value")
			}
			remaining -= len(values)
			if remaining < 0 {
				return nil, ErrTooManyParameterResults
			}
			for _, encodedValue := range values {
				key := string(encodedValue)
				if seen[key] {
					continue
				}
				seen[key] = true
				d := json.NewDecoder(bytes.NewReader(encodedValue))
				d.UseNumber()
				var value []any
				if err := d.Decode(&value); err != nil || len(value) != len(i.outputs) {
					return nil, errors.New("invalid parameter index value")
				}
				result = append(result, value)
			}
		}
	}
	if budget != nil {
		*budget = remaining
	}
	return result, nil
}

const maxBuckets = 1000
const maxParameterQueryResults = 1000

var ErrTooManyBuckets = errors.New("Too many buckets")
var ErrTooManyParameterResults = fmt.Errorf("Too many parameter query results (limit of %d)", maxParameterQueryResults)

type ParameterLookupLimitError struct{ Count int }

func bucketLimitError(count int) error {
	return fmt.Errorf("%w: %d (limit of %d)", ErrTooManyBuckets, count, maxBuckets)
}

func (e ParameterLookupLimitError) Error() string {
	return fmt.Sprintf("Attempted to fetch %d lookups at once, a maximum of %d lookups are allowed.",
		e.Count, maxParameterQueryResults)
}

// Resolve finds request-specific bucket names. No business tables are queried.
func (p Plan) Resolve(ctx context.Context, tx *sql.Tx, version, checkpoint int64, auth map[string]any, request syncproto.Request) ([]syncproto.Bucket, []syncproto.StreamDescription, error) {
	return p.ResolveWithLookups(ctx, tx, version, checkpoint, auth, request, nil)
}

func (p Plan) ResolveWithLookups(ctx context.Context, tx *sql.Tx, version, checkpoint int64, auth map[string]any,
	request syncproto.Request, lookups *ParameterLookupCache) ([]syncproto.Bucket, []syncproto.StreamDescription, error) {
	buckets := []syncproto.Bucket{}
	descriptions := []syncproto.StreamDescription{}
	byBucket := make(map[string]int)
	lookupBudget := maxParameterQueryResults
	for _, stream := range p.Streams {
		var explicit []int
		defaults := stream.Default && request.Streams.IncludesDefaults()
		for i, sub := range request.Streams.Subscriptions {
			if sub.Stream == stream.Name {
				explicit = append(explicit, i)
			}
		}
		if !defaults && len(explicit) == 0 {
			continue
		}
		description := syncproto.StreamDescription{Name: stream.Name, Default: stream.Default, Errors: []syncproto.StreamError{}}
		number := len(descriptions)
		resolve := func(params map[string]json.RawMessage, priority int, reason syncproto.StreamReference) error {
			for _, q := range stream.Queries {
				keys, err := q.resolve(ctx, tx, Parameters{
					Auth: auth, Connection: request.Parameters, Subscription: params, checkpoint: checkpoint, lookupBudget: &lookupBudget, lookupCache: lookups,
				})
				if err != nil {
					var evaluation requestEvaluationError
					if errors.As(err, &evaluation) {
						description.Errors = append(description.Errors, syncproto.StreamError{
							Subscription: reason.Sub, Message: "Error evaluating bucket ids: " + evaluation.Error(),
						})
						continue
					}
					return err
				}
				for _, key := range keys {
					name := BucketName(version, q.Source, key)
					if i, exists := byBucket[name]; exists {
						b := &buckets[i]
						b.Priority = min(b.Priority, priority)
						if !slices.ContainsFunc(b.Subscriptions, func(existing syncproto.StreamReference) bool {
							return sameReference(existing, reason)
						}) {
							b.Subscriptions = append(b.Subscriptions, reason)
						}
						continue
					}
					if len(buckets) >= maxBuckets {
						return bucketLimitError(len(buckets) + 1)
					}
					byBucket[name] = len(buckets)
					buckets = append(buckets, syncproto.Bucket{Name: name, Priority: priority, Subscriptions: []syncproto.StreamReference{reason}})
				}
			}
			return nil
		}
		for _, i := range explicit {
			sub := request.Streams.Subscriptions[i]
			priority := stream.Priority
			if sub.Priority != nil {
				priority = *sub.Priority
			}
			if err := resolve(sub.Parameters, priority, syncproto.StreamReference{Sub: &i}); err != nil {
				return nil, nil, err
			}
		}
		if defaults {
			if err := resolve(nil, stream.Priority, syncproto.StreamReference{Default: &number}); err != nil {
				return nil, nil, err
			}
		}
		descriptions = append(descriptions, description)
	}
	return buckets, descriptions, nil
}

func sameReference(a, b syncproto.StreamReference) bool {
	return a.Default != nil && b.Default != nil || a.Sub != nil && b.Sub != nil && *a.Sub == *b.Sub
}

func parameterSources(inputs []requestValue, tests []requestTest) (auth, client bool) {
	for _, input := range inputs {
		a, c := requestValueSources(input)
		auth = auth || a
		client = client || c
		if len(input.lookups) != 0 {
			// An IN lookup can emit a value from any of its alternatives.
			allAuthenticated := true
			for _, lookup := range input.lookups {
				a, c := parameterSources(lookup.node.inputs, lookup.requestOnly)
				if lookup.requestRows != nil {
					a, c = parameterSources(lookup.requestRows.args.inputs, nil)
				}
				if lookup.join != nil {
					joinAuth, joinClient := lookup.join.parameterSources()
					a, c = a || joinAuth, c || joinClient
				}
				allAuthenticated = allAuthenticated && a
				client = client || c
			}
			auth = auth || allAuthenticated
		}
	}
	for _, test := range tests {
		for _, input := range test.inputs {
			_, c := requestValueSources(input)
			client = client || c
		}
	}
	return
}

func requestValueSources(input requestValue) (auth, client bool) {
	if len(input.intersection) != 0 {
		return parameterSources(input.intersection, nil)
	}
	if input.expression != nil {
		a, c := parameterSources(input.expression.inputs, nil)
		return a && !c, c
	}
	return input.source == "auth", input.source == "connection" || input.source == "subscription"
}

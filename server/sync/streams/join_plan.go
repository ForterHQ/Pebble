package streams

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

type joinExpression struct {
	alias string
	sql   string
}

type joinStage struct {
	index   *Index
	inputs  []int
	outputs []int
}

type joinPlan struct {
	stages     []joinStage
	result     []int
	equals     [][2]int
	rootEquals [][2]int
	width      int
}

func (p joinPlan) parameterSources() (auth, client bool) {
	for _, stage := range p.stages {
		a, c := parameterSources(stage.index.node.inputs, nil)
		auth = auth || a
		client = client || c
	}
	return
}

// A staged lookup preserves the combinations produced by each index row.
// One result can feed multiple later lookups and the final bucket key.
func compileJoinPlan(q Query, tables []relation, nodes map[string]*planNode, joins []edge) (Query, error) {
	root := nodes[q.Alias]
	q.filters, q.partitions, q.inputs, q.functions = root.filters, root.keys, root.inputs, root.functions

	var plan joinPlan
	slots := make(map[joinExpression]int)
	slot := func(alias, expr string) int {
		key := joinExpression{alias, expr}
		if value, exists := slots[key]; exists {
			return value
		}
		value := len(slots)
		slots[key] = value
		return value
	}
	rootSlots := make(map[string]int)
	rootInputs := make(map[string]int, len(root.keys))
	for i, expr := range root.keys {
		rootInputs[sourceExpression(expr, root.alias)] = i
	}
	for _, join := range joins {
		side := slices.Index(join.relations[:], root.alias)
		if side < 0 {
			continue
		}
		for i, expr := range join.expr[side] {
			position := slot(join.relations[1-side], join.expr[1-side][i])
			identity := sourceExpression(expr, root.alias)
			if rootInput, ok := rootInputs[identity]; ok {
				plan.rootEquals = append(plan.rootEquals, [2]int{rootInput, position})
				continue
			}
			if existing, ok := rootSlots[identity]; ok {
				plan.equals = append(plan.equals, [2]int{existing, position})
				continue
			}
			rootSlots[identity] = position
			plan.result = append(plan.result, position)
			q.partitions = append(q.partitions, expr)
		}
	}
	var ordered []string
	seen := map[string]bool{root.alias: true}
	var visit func(string)
	visit = func(alias string) {
		for _, join := range joins {
			side := slices.Index(join.relations[:], alias)
			if side < 0 || seen[join.relations[1-side]] {
				continue
			}
			next := join.relations[1-side]
			seen[next] = true
			visit(next)
			ordered = append(ordered, next)
		}
	}
	visit(root.alias)
	for _, table := range tables {
		if !table.isFunction() && !seen[table.alias] {
			return Query{}, errors.New("each joined table requires an equality connecting it to the data source")
		}
	}

	evaluated := make(map[string]bool, len(ordered))
	for _, alias := range ordered {
		stage := joinStage{index: &Index{node: *nodes[alias]}}
		for _, join := range joins {
			side := slices.Index(join.relations[:], alias)
			if side < 0 {
				continue
			}
			other := join.relations[1-side]
			for i, expr := range join.expr[side] {
				if evaluated[other] {
					stage.index.node.keys = append(stage.index.node.keys, expr)
					stage.inputs = append(stage.inputs, slot(other, join.expr[1-side][i]))
				} else {
					position := slot(alias, expr)
					if !slices.Contains(stage.outputs, position) {
						stage.outputs = append(stage.outputs, position)
						stage.index.outputs = append(stage.index.outputs, expr)
					}
				}
			}
		}
		evaluated[alias] = true
		plan.stages = append(plan.stages, stage)
		q.indexes = append(q.indexes, stage.index)
	}
	plan.width = len(slots)
	q.join = &plan
	return q, nil
}

func (p joinPlan) resolve(ctx context.Context, tx *sql.Tx, params Parameters, rootInputs [][]any) ([][]any, error) {
	partial := [][]any{make([]any, p.width)}
	for _, stage := range p.stages {
		bound, err := resolveLookupInputs(ctx, tx, params, stage.index.node.inputs)
		if err != nil || len(bound) == 0 {
			return nil, err
		}
		byKey := make(map[string][][]any)
		var next [][]any
		for _, record := range partial {
			for _, prefix := range bound {
				tuple := slices.Clone(prefix)
				for _, position := range stage.inputs {
					tuple = append(tuple, record[position])
				}
				key, valid := ParameterKey(tuple)
				if !valid {
					continue
				}
				matches, queried := byKey[key]
				if !queried {
					if len(byKey) >= maxParameterQueryResults {
						return nil, ParameterLookupLimitError{Count: len(byKey) + 1}
					}
					matches, err = stage.index.lookup(ctx, tx, [][]any{tuple}, params)
					if err != nil {
						return nil, err
					}
					byKey[key] = matches
				}
				for _, match := range matches {
					copy := slices.Clone(record)
					for i, position := range stage.outputs {
						copy[position] = match[i]
					}
					next = append(next, copy)
					if len(next) > maxBuckets {
						return nil, bucketLimitError(len(next))
					}
				}
			}
		}
		partial = next
	}
	var result [][]any
	seen := make(map[string]bool)
	for _, root := range rootInputs {
		for _, record := range partial {
			matches := true
			for _, pair := range p.equals {
				if !equalPartitionValues(record[pair[0]], record[pair[1]]) {
					matches = false
					break
				}
			}
			for _, pair := range p.rootEquals {
				if !equalPartitionValues(root[pair[0]], record[pair[1]]) {
					matches = false
					break
				}
			}
			if !matches {
				continue
			}
			tuple := slices.Clone(root)
			for _, position := range p.result {
				tuple = append(tuple, record[position])
			}
			key, valid := ParameterKey(tuple)
			if valid && !seen[key] {
				seen[key] = true
				result = append(result, tuple)
				if len(result) > maxBuckets {
					return nil, bucketLimitError(len(result))
				}
			}
		}
	}
	return result, nil
}

func equalPartitionValues(left, right any) bool {
	a, validA := ParameterKey([]any{left})
	b, validB := ParameterKey([]any{right})
	return validA && validB && a == b
}

package streams

import "slices"

// RuleMapping associates compiled definitions with durable names in one
// replication generation. Both request resolution and source replay use it.
type RuleMapping struct {
	Buckets    map[string]string
	Parameters map[string]string
}

func (p *Plan) ApplyRuleMapping(mapping RuleMapping) {
	for table, queries := range p.Tables {
		for i := range queries {
			queries[i].Source = mappedName(mapping.Buckets, queries[i].Source)
		}
		p.Tables[table] = queries
	}
	seen := make(map[*Index]bool)
	for i := range p.Streams {
		for j := range p.Streams[i].Queries {
			query := &p.Streams[i].Queries[j]
			query.Source = mappedName(mapping.Buckets, query.Source)
			for _, index := range query.indexes {
				if index.ID != "" && !seen[index] {
					seen[index] = true
					index.ID = mappedName(mapping.Parameters, index.ID)
				}
			}
		}
	}
}

func mappedName(names map[string]string, name string) string {
	if mapped, ok := names[name]; ok {
		return mapped
	}
	return name
}

// IncrementalDefinitions matches an unmodified compiled plan against the
// active, already mapped plan. Newly allocated names are scoped to a unique
// deployment ID, including when a previously dropped definition is re-added.
func (p *Plan) IncrementalDefinitions(active *Plan, suffix string) (RuleMapping, *Plan) {
	mapping := RuleMapping{Buckets: make(map[string]string), Parameters: make(map[string]string)}
	delta := &Plan{
		Tables: make(map[string][]Query), Indexes: make(map[string][]*Index), Events: make(map[string][]EventQuery),
	}
	buckets, existing := byBucketDefinition(p), byBucketDefinition(active)
	for name, queries := range buckets {
		var match bool
		for previous, candidates := range existing {
			if sameDataDefinition(queries, candidates) {
				mapping.Buckets[name] = previous
				match = true
				break
			}
		}
		if !match {
			mapping.Buckets[name] = name + suffix
			for _, query := range queries {
				query.Source = mapping.Buckets[name]
				delta.Tables[query.Table] = append(delta.Tables[query.Table], query)
			}
		}
	}
	for table, indexes := range p.Indexes {
		for _, index := range indexes {
			match := slices.IndexFunc(active.Indexes[table], index.sameProjection)
			if match != -1 {
				mapping.Parameters[index.ID] = active.Indexes[table][match].ID
			} else {
				mapping.Parameters[index.ID] = index.ID + suffix
				copyIndex := *index
				copyIndex.ID = mapping.Parameters[index.ID]
				delta.Indexes[table] = append(delta.Indexes[table], &copyIndex)
			}
		}
	}
	events, oldEvents := byEventDefinition(p), byEventDefinition(active)
	for name, queries := range events {
		if !sameDataDefinition(queries, oldEvents[name]) {
			for _, query := range queries {
				delta.Events[query.Table] = append(delta.Events[query.Table], EventQuery{Name: name, Query: query})
			}
		}
	}
	return mapping, delta
}

func byBucketDefinition(p *Plan) map[string][]Query {
	grouped := make(map[string][]Query)
	for _, queries := range p.Tables {
		for _, query := range queries {
			grouped[query.Source] = append(grouped[query.Source], query)
		}
	}
	return grouped
}

func byEventDefinition(p *Plan) map[string][]Query {
	grouped := make(map[string][]Query)
	for _, queries := range p.Events {
		for _, query := range queries {
			grouped[query.Name] = append(grouped[query.Name], query.Query)
		}
	}
	return grouped
}

func sameDataDefinition(a, b []Query) bool {
	if len(a) != len(b) {
		return false
	}
	remaining := slices.Clone(b)
	for _, query := range a {
		match := slices.IndexFunc(remaining, query.sameData)
		if match == -1 {
			return false
		}
		remaining = slices.Delete(remaining, match, match+1)
	}
	return true
}

func (p *Plan) StorageDefinitions() (buckets, parameters []string) {
	for name := range byBucketDefinition(p) {
		buckets = append(buckets, name)
	}
	for _, indexes := range p.Indexes {
		for _, index := range indexes {
			parameters = append(parameters, index.ID)
		}
	}
	slices.Sort(buckets)
	slices.Sort(parameters)
	return
}

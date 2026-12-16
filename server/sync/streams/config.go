// Package streams compiles Pebble rules into row projections and request-side partition lookups.
package streams

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

type Plan struct {
	Digest   string
	Warnings []string
	Streams  []Stream
	Tables   map[string][]Query
	Indexes  map[string][]*Index
	Events   map[string][]EventQuery
}

type Stream struct {
	Name     string
	Default  bool
	Priority int
	Queries  []Query
}

type compileOptions struct {
	ctes map[string]string
}

type declaration struct {
	With                              map[string]string `yaml:"with"`
	AcceptPotentiallyDangerousQueries bool              `yaml:"accept_potentially_dangerous_queries"`
	AutoSubscribe                     bool              `yaml:"auto_subscribe"`
	Priority                          *int              `yaml:"priority"`
	Query                             string            `yaml:"query"`
	Queries                           []string          `yaml:"queries"`
}

func Compile(content []byte) (*Plan, error) {
	if content == nil {
		content = []byte("version: 1\nstreams: {}\n")
	}
	var doc struct {
		Version int               `yaml:"version"`
		Streams yaml.Node         `yaml:"streams"`
		Events  yaml.Node         `yaml:"event_definitions"`
		With    map[string]string `yaml:"with"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(content))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(yaml.Node)); err != io.EOF {
		return nil, errors.New("expected one Sync Streams document")
	}
	if doc.Version != 1 || (doc.Streams.Kind != 0 && doc.Streams.Kind != yaml.MappingNode) {
		return nil, errors.New("expected version: 1 with a streams mapping when supplied")
	}
	// The digest also versions the stored replica rows and operation checksums.
	sum := sha256.Sum256(append([]byte("pebble-rules-1\x00"), content...))
	plan := &Plan{Digest: hex.EncodeToString(sum[:]), Tables: make(map[string][]Query), Indexes: make(map[string][]*Index), Events: make(map[string][]EventQuery)}
	seen := make(map[string]bool)
	for i := 0; i < len(doc.Streams.Content); i += 2 {
		name, node := doc.Streams.Content[i].Value, doc.Streams.Content[i+1]
		if name == "" || strings.ContainsAny(name, "[#]") || seen[name] || node.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("invalid or duplicate stream %q", name)
		}
		seen[name] = true
		for j := 0; j < len(node.Content); j += 2 {
			switch key := node.Content[j].Value; key {
			case "query", "queries", "priority", "auto_subscribe", "with", "accept_potentially_dangerous_queries":
			default:
				return nil, fmt.Errorf("stream %q: unsupported property %q", name, key)
			}
		}
		var spec declaration
		if err := node.Decode(&spec); err != nil {
			return nil, fmt.Errorf("stream %q: %w", name, err)
		}
		if (spec.Query == "") == (len(spec.Queries) == 0) {
			return nil, fmt.Errorf("stream %q requires query or queries", name)
		}
		if spec.Query != "" {
			spec.Queries = []string{spec.Query}
		}
		s := Stream{Name: name, Default: spec.AutoSubscribe, Priority: 3}
		if spec.Priority != nil {
			s.Priority = *spec.Priority
		}
		if s.Priority < 0 || s.Priority > 3 {
			return nil, fmt.Errorf("stream %q: priority must be between 0 and 3", name)
		}
		nextSource := 0
		ctes := make(map[string]string, len(doc.With)+len(spec.With))
		maps.Copy(ctes, doc.With)
		maps.Copy(ctes, spec.With)
		for _, statement := range spec.Queries {
			queries, err := compileQuery(statement, compileOptions{ctes: ctes})
			if err != nil {
				return nil, fmt.Errorf("stream %q: %w", name, err)
			}
			for _, query := range queries {
				authenticated, clientControlled := parameterSources(query.inputs, query.requestOnly)
				if query.join != nil {
					a, c := query.join.parameterSources()
					authenticated, clientControlled = authenticated || a, clientControlled || c
				}
				if clientControlled && !authenticated && !spec.AcceptPotentiallyDangerousQueries {
					plan.Warnings = append(plan.Warnings, fmt.Sprintf("stream %q uses client-controlled parameters without an auth partition", name))
				}
				query.Source = reusableSource(query, s.Queries)
				if query.Source == "" {
					query.Source = fmt.Sprintf("%s|%d", name, nextSource)
					nextSource++
					if nextSource > 100 {
						return nil, fmt.Errorf("stream %q defines more than 100 bucket sources", name)
					}
				}
				s.Queries = append(s.Queries, query)
			}
		}
		plan.Streams = append(plan.Streams, s)
	}
	plan.registerSources()
	if err := compileEvents(plan, doc.Events, compileOptions{}); err != nil {
		return nil, err
	}
	return plan, nil
}

func reusableSource(query Query, existing []Query) string {
	for _, candidate := range existing {
		if !query.sharesStaticResolver(candidate) {
			continue
		}
		conflict := slices.ContainsFunc(existing, func(other Query) bool {
			return other.Source == candidate.Source && other.OutputTable() == query.OutputTable() && !query.sameOutput(other)
		})
		if !conflict {
			return candidate.Source
		}
	}
	return ""
}

// A bucket can be shared across streams only when its entire set of data
// projections matches. Request resolvers remain specific to the stream.
func (p *Plan) registerSources() {
	var registered [][]Query
	for i := range p.Streams {
		stream := &p.Streams[i]
		groups := make(map[string][]Query)
		var sources []string
		for _, query := range stream.Queries {
			if _, ok := groups[query.Source]; !ok {
				sources = append(sources, query.Source)
			}
			if !slices.ContainsFunc(groups[query.Source], query.sameData) {
				groups[query.Source] = append(groups[query.Source], query)
			}
		}
		names := make(map[string]string, len(sources))
		for _, source := range sources {
			group := groups[source]
			reuse := slices.IndexFunc(registered, func(existing []Query) bool {
				if len(existing) != len(group) {
					return false
				}
				for _, query := range group {
					if !slices.ContainsFunc(existing, query.sameData) {
						return false
					}
				}
				return true
			})
			if reuse >= 0 {
				names[source] = registered[reuse][0].Source
			} else {
				names[source] = source
				registered = append(registered, group)
				for _, query := range group {
					p.Tables[query.Table] = append(p.Tables[query.Table], query)
				}
			}
		}
		for j := range stream.Queries {
			query := &stream.Queries[j]
			original := query.Source
			query.Source = names[original]
			for _, index := range query.indexes {
				if index.node.table == "" {
					continue
				}
				existing := p.Indexes[index.node.table]
				reuse := slices.IndexFunc(existing, index.sameProjection)
				if reuse >= 0 {
					index.ID = existing[reuse].ID
				} else {
					index.ID = fmt.Sprintf("%s/%d/%s", original, len(existing), index.node.table)
					p.Indexes[index.node.table] = append(existing, index)
				}
			}
		}
	}
}

func (q Query) sameData(other Query) bool {
	return q.OutputTable() == other.OutputTable() && q.sameOutput(other)
}

func (i *Index) sameProjection(other *Index) bool {
	return sameSourceExpressions(i.node.filters, i.node.alias, other.node.filters, other.node.alias) &&
		sameSourceExpressions(i.node.keys, i.node.alias, other.node.keys, other.node.alias) &&
		slices.Equal(i.node.functions, other.node.functions) &&
		sameSourceExpressions(i.outputs, i.node.alias, other.outputs, other.node.alias)
}

package streams

import (
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// EventQuery describes one payload query for a named replication event.
type EventQuery struct {
	Name string
	Query
}

func compileEvents(plan *Plan, definitions yaml.Node, options compileOptions) error {
	if definitions.Kind == 0 {
		return nil
	}
	if definitions.Kind != yaml.MappingNode {
		return errors.New("event_definitions must be a mapping")
	}
	seen := make(map[string]bool)
	for i := 0; i < len(definitions.Content); i += 2 {
		key, definition := definitions.Content[i], definitions.Content[i+1]
		if key.Tag != "!!str" || seen[key.Value] || definition.Kind != yaml.MappingNode {
			return fmt.Errorf("invalid event definition %q", key.Value)
		}
		seen[key.Value] = true
		var entry struct {
			Payloads []string `yaml:"payloads"`
		}
		if err := definition.Decode(&entry); err != nil {
			return fmt.Errorf("event %q: %w", key.Value, err)
		}
		for _, expression := range entry.Payloads {
			query, err := compileEventQuery(expression, options)
			if err != nil {
				return fmt.Errorf("event %q: %w", key.Value, err)
			}
			plan.Events[query.Table] = append(plan.Events[query.Table], EventQuery{Name: key.Value, Query: query})
		}
	}
	return nil
}

func compileEventQuery(expression string, options compileOptions) (Query, error) {
	tokens, err := tokenize(expression)
	if err != nil {
		return Query{}, err
	}
	parts, err := parseSelect(tokens)
	if err != nil {
		return Query{}, err
	}
	if len(parts.tables) != 1 || parts.tables[0].isFunction() || len(parts.tables[0].subquery) != 0 {
		return Query{}, errors.New("event payload queries require a single physical source table")
	}
	// Unlike stream branches, variants from one payload query produce one
	// result even if more than one branch matches a row.
	variants, err := compileSelectParts(parts, options, 0, false)
	if err != nil {
		return Query{}, err
	}
	var filters []string
	for _, variant := range variants {
		if len(variant.inputs) != 0 || len(variant.requestOnly) != 0 {
			return Query{}, errors.New("event payload queries cannot depend on request parameters")
		}
		if len(variant.indexes) != 0 || len(variant.functions) != 0 || variant.join != nil {
			return Query{}, errors.New("event payload queries require a single physical source table")
		}
		if len(variant.filters) == 0 {
			filters = append(filters, "1")
		} else {
			filters = append(filters, "("+strings.Join(variant.filters, ") AND (")+")")
		}
	}
	query := variants[0]
	query.filters = []string{"(" + strings.Join(filters, ") OR (") + ")"}
	return query, nil
}

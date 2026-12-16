package streams

import (
	"context"
	"database/sql"
)

type ParameterLookup struct{ Index, Key string }

// ParameterLookupCache retains the exact lookups read by the previous
// checkpoint. Each new snapshot caches only the lookups it actually uses.
type ParameterLookupCache struct {
	previous map[ParameterLookup][]string
	changed  map[ParameterLookup]bool
	current  map[ParameterLookup][]string
}

func NewParameterLookupCache(previous *ParameterLookupCache, changed map[ParameterLookup]bool) *ParameterLookupCache {
	cache := &ParameterLookupCache{changed: changed, current: make(map[ParameterLookup][]string)}
	if previous != nil {
		cache.previous = previous.current
	}
	return cache
}

func (c *ParameterLookupCache) results(ctx context.Context, tx *sql.Tx, lookup ParameterLookup, checkpoint int64, remaining int) ([]string, error) {
	if c != nil {
		if result, ok := c.current[lookup]; ok {
			return result, nil
		}
		if result, ok := c.previous[lookup]; ok && !c.changed[lookup] {
			c.remember(lookup, result)
			return result, nil
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.results FROM _pebble_sync_parameters p
		JOIN (SELECT row_id,MAX(op_id) AS op_id FROM _pebble_sync_parameters
			WHERE index_id=? AND key=? AND op_id<=? GROUP BY row_id) latest
		ON p.row_id=latest.row_id AND p.op_id=latest.op_id
		WHERE p.index_id=? AND p.key=? AND p.results<>'[]' ORDER BY p.row_id LIMIT ?`,
		lookup.Index, lookup.Key, checkpoint, lookup.Index, lookup.Key, remaining+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var encoded string
		if err := rows.Scan(&encoded); err != nil {
			return nil, err
		}
		result = append(result, encoded)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Each result contains at least one value. A truncated lookup must
	// exhaust the budget and is never carried into a later checkpoint.
	if c != nil && len(result) <= remaining {
		c.remember(lookup, result)
	}
	return result, nil
}

func (c *ParameterLookupCache) remember(lookup ParameterLookup, result []string) {
	if len(c.current) < maxParameterQueryResults {
		c.current[lookup] = result
	}
}

// Finish discards the input snapshot after recording this checkpoint's lookups.
func (c *ParameterLookupCache) Finish() {
	c.previous = nil
	c.changed = nil
}

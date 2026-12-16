package syncserver

import (
	"context"
	"database/sql"

	"pebble/server/sync/streams"
)

// A nil result invalidates every cached lookup. Compaction advances its
// cursor atomically with deletion, so readers either see the old log or
// discard caches older than that cursor.
func parameterChanges(ctx context.Context, tx *sql.Tx, after, head int64) (map[streams.ParameterLookup]bool, error) {
	changes := make(map[streams.ParameterLookup]bool)
	if after == head {
		return changes, nil
	}
	var compacted int64
	if err := tx.QueryRowContext(ctx, "SELECT last_op FROM _pebble_sync_parameter_compaction WHERE id=1").Scan(&compacted); err != nil {
		return nil, err
	}
	if after < compacted || after > head {
		return nil, nil
	}
	const maxChanges = 1000
	rows, err := tx.QueryContext(ctx, `SELECT index_id,key FROM _pebble_sync_parameters
		WHERE op_id>? AND op_id<=? ORDER BY op_id LIMIT ?`, after, head, maxChanges+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for count := 0; rows.Next(); count++ {
		if count == maxChanges {
			return nil, nil
		}
		var lookup streams.ParameterLookup
		if err := rows.Scan(&lookup.Index, &lookup.Key); err != nil {
			return nil, err
		}
		changes[lookup] = true
	}
	return changes, rows.Err()
}

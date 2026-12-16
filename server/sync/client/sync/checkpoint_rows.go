package sync

import (
	"context"
	"database/sql"

	"pebble/server/sync/protocol"
)

// CheckpointRows counts changes published to the local cache.
type CheckpointRows struct {
	Upserts int64 `json:"upserts"`
	Deletes int64 `json:"deletes"`
}

// A partial sync processes new PUT operations in the covered buckets. The
// full checkpoint also processes removals and rows touched by local writes.
func materializeCheckpoint(ctx context.Context, tx *sql.Tx, cp syncproto.Checkpoint, priority *int) (CheckpointRows, error) {
	var changes CheckpointRows
	for _, bucket := range cp.Buckets {
		if priority != nil && bucket.Priority > *priority {
			continue
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO pebble_sync_publish_buckets VALUES (?) ON CONFLICT DO NOTHING", bucket.Name); err != nil {
			return changes, err
		}
	}
	for _, query := range []string{
		`INSERT OR IGNORE INTO pebble_sync_publish_rows
			SELECT candidate.object_type,candidate.id
			FROM pebble_sync_publish_buckets selected
			JOIN pebble_sync_oplog candidate ON candidate.bucket=selected.name
			JOIN pebble_sync_buckets partition ON partition.name=selected.name
			LEFT JOIN pebble_sync_visible_buckets published
				ON (published.bucket,published.object_type,published.id,published.subkey) =
				   (candidate.bucket,candidate.object_type,candidate.id,candidate.subkey)
			WHERE partition.refresh OR published.op_id IS NOT candidate.op_id`,
		`INSERT OR IGNORE INTO pebble_sync_reconcile_rows
			SELECT prev.object_type,prev.id FROM pebble_sync_publish_buckets b JOIN pebble_sync_visible_buckets prev ON prev.bucket=b.name
			WHERE NOT EXISTS(SELECT 1 FROM pebble_sync_oplog next WHERE next.bucket=b.name AND next.object_type=prev.object_type
				AND next.id=prev.id AND next.subkey=prev.subkey)`,
		`DELETE FROM pebble_sync_visible_buckets WHERE bucket IN (SELECT name FROM pebble_sync_publish_buckets)
			AND NOT EXISTS(SELECT 1 FROM pebble_sync_oplog next WHERE next.bucket=pebble_sync_visible_buckets.bucket
				AND next.object_type=pebble_sync_visible_buckets.object_type AND next.id=pebble_sync_visible_buckets.id
				AND next.subkey=pebble_sync_visible_buckets.subkey AND next.op_id=pebble_sync_visible_buckets.op_id)`,
		`INSERT OR IGNORE INTO pebble_sync_visible_buckets SELECT o.* FROM pebble_sync_publish_buckets b JOIN pebble_sync_oplog o ON o.bucket=b.name`,
		"UPDATE pebble_sync_buckets SET refresh=0 WHERE name IN (SELECT name FROM pebble_sync_publish_buckets)",
	} {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return changes, err
		}
	}

	if priority == nil {
		for _, query := range []string{
			"INSERT OR IGNORE INTO pebble_sync_publish_rows SELECT * FROM pebble_sync_reconcile_rows",
			"INSERT OR IGNORE INTO pebble_sync_publish_rows SELECT object_type,object_id FROM pebble_sync_uploaded",
			"INSERT OR IGNORE INTO pebble_sync_publish_rows SELECT object_type,id FROM pebble_sync_visible_buckets WHERE bucket NOT IN (SELECT name FROM pebble_sync_publish_buckets)",
			"DELETE FROM pebble_sync_visible_buckets WHERE bucket NOT IN (SELECT name FROM pebble_sync_publish_buckets)",
			"DELETE FROM pebble_sync_reconcile_rows",
			"DELETE FROM pebble_sync_uploaded",
		} {
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return changes, err
			}
		}
	}
	deleted, err := tx.ExecContext(ctx, `DELETE FROM pebble_sync_rows AS cached
		WHERE (cached.object_type,cached.id) IN (SELECT object_type,id FROM pebble_sync_publish_rows)
		AND NOT EXISTS (
			SELECT 1 FROM pebble_sync_visible_buckets published
			JOIN pebble_sync_publish_buckets selected ON selected.name=published.bucket
			WHERE published.object_type=cached.object_type AND published.id=cached.id
		)`)
	if err != nil {
		return changes, err
	}
	changes.Deletes, err = deleted.RowsAffected()
	if err != nil {
		return changes, err
	}
	upserted, err := tx.ExecContext(ctx, `WITH candidates AS (
		SELECT published.object_type,published.id,published.data,
			row_number() OVER (PARTITION BY published.object_type,published.id
				ORDER BY published.op_id DESC,published.bucket,published.subkey) AS position
		FROM pebble_sync_publish_rows dirty
		JOIN pebble_sync_visible_buckets published USING (object_type,id)
		JOIN pebble_sync_publish_buckets selected ON selected.name=published.bucket
	)
	INSERT INTO pebble_sync_rows(object_type,id,data)
	SELECT object_type,id,data FROM candidates WHERE position=1
	ON CONFLICT(object_type,id) DO UPDATE SET data=excluded.data WHERE pebble_sync_rows.data IS NOT excluded.data`)
	if err != nil {
		return changes, err
	}
	changes.Upserts, err = upserted.RowsAffected()
	return changes, err
}

func clearPublishState(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_publish_rows"); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_publish_buckets")
	return err
}

package sync

import (
	"context"
	"database/sql"
	"encoding/json"

	"pebble/server/sync/protocol"
)

type StreamStatus struct {
	ID                      int64           `json:"id"`
	Name                    string          `json:"name"`
	Parameters              json.RawMessage `json:"parameters"`
	Priority                *int            `json:"priority"`
	Active                  bool            `json:"active"`
	IsDefault               bool            `json:"automatic"`
	HasExplicitSubscription bool            `json:"requested"`
	ExpiresAt               *int64          `json:"deadline_at"`
	LastSyncedAt            *int64          `json:"last_publication_at"`
}

func (d *DB) resolveSubscriptions(ctx context.Context, cp syncproto.Checkpoint, ids []int64) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE pebble_sync_stream_subscriptions SET active=0,is_default=0,effective_priority=NULL"); err != nil {
		return err
	}
	for _, stream := range cp.Streams {
		result, err := tx.ExecContext(ctx, "UPDATE pebble_sync_stream_subscriptions SET active=1,is_default=? WHERE stream_name=?", stream.Default, stream.Name)
		if err != nil {
			return err
		}
		updated, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if updated == 0 && stream.Default {
			if _, err := tx.ExecContext(ctx, `INSERT INTO pebble_sync_stream_subscriptions(stream_name,local_params,expires_at,active,is_default)
				VALUES (?, 'null', 0, 1, 1)`, stream.Name); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_stream_subscriptions WHERE ttl IS NULL AND NOT active"); err != nil {
		return err
	}
	if err := forSubscriptionBuckets(ctx, tx, cp, ids, func(id int64, bucket syncproto.Bucket) error {
		_, err := tx.ExecContext(ctx, `UPDATE pebble_sync_stream_subscriptions SET
			effective_priority=MAX(COALESCE(effective_priority,?),?) WHERE id=?`, bucket.Priority, bucket.Priority, id)
		return err
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func forSubscriptionBuckets(ctx context.Context, tx *sql.Tx, cp syncproto.Checkpoint, ids []int64, visit func(int64, syncproto.Bucket) error) error {
	defaults := make(map[int]int64)
	for i, stream := range cp.Streams {
		if !stream.Default {
			continue
		}
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM pebble_sync_stream_subscriptions
			WHERE stream_name=? AND active AND is_default AND ttl IS NULL ORDER BY id LIMIT 1`, stream.Name).Scan(&id)
		switch err {
		case nil:
			defaults[i] = id
		case sql.ErrNoRows:
		default:
			return err
		}
	}
	for _, bucket := range cp.Buckets {
		for _, ref := range bucket.Subscriptions {
			var id int64
			switch {
			case ref.Default != nil:
				var found bool
				id, found = defaults[*ref.Default]
				if !found {
					continue
				}
			case ref.Sub != nil && *ref.Sub >= 0 && (ids == nil || *ref.Sub < len(ids)):
				id = subscriptionID(ids, *ref.Sub)
			default:
				continue
			}
			if err := visit(id, bucket); err != nil {
				return err
			}
		}
	}
	return nil
}

func publishStreamSubscriptions(ctx context.Context, tx *sql.Tx, cp syncproto.Checkpoint, ids []int64, priority *int, now int64) error {
	if priority == nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_stream_buckets"); err != nil {
			return err
		}
	}
	if err := forSubscriptionBuckets(ctx, tx, cp, ids, func(id int64, bucket syncproto.Bucket) error {
		if priority != nil && bucket.Priority > *priority {
			return nil
		}
		_, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO pebble_sync_stream_buckets VALUES (?,?)", id, bucket.Name)
		return err
	}); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE pebble_sync_stream_subscriptions SET last_synced_at=? WHERE ? IS NULL OR effective_priority<=?", now, priority, priority)
	return err
}

func readStreamStatus(ctx context.Context, tx *sql.Tx) ([]StreamStatus, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,stream_name,local_params,effective_priority,active,is_default,ttl IS NOT NULL,
		CASE WHEN ttl IS NOT NULL THEN expires_at END,last_synced_at FROM pebble_sync_stream_subscriptions ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StreamStatus{}
	for rows.Next() {
		var stream StreamStatus
		var params string
		if err := rows.Scan(&stream.ID, &stream.Name, &params, &stream.Priority, &stream.Active, &stream.IsDefault,
			&stream.HasExplicitSubscription, &stream.ExpiresAt, &stream.LastSyncedAt); err != nil {
			return nil, err
		}
		stream.Parameters = json.RawMessage(params)
		out = append(out, stream)
	}
	return out, rows.Err()
}

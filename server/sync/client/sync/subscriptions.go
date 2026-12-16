package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"

	"pebble/server/sync/protocol"
)

const DefaultSubscriptionTTL = 24 * time.Hour

func (d *DB) Subscribe(ctx context.Context, sub syncproto.Subscription, ttl *int64) (int64, error) {
	seconds := int64(DefaultSubscriptionTTL / time.Second)
	if ttl != nil {
		seconds = *ttl
	}
	now := time.Now().UnixMicro()
	if sub.Stream == "" || (sub.Priority != nil && (*sub.Priority < 0 || *sub.Priority > 3)) ||
		seconds < 0 || seconds > (math.MaxInt64-now)/1_000_000 {
		return 0, errors.New("invalid stream subscription")
	}
	parameters, err := json.Marshal(sub.Parameters)
	if err != nil {
		return 0, err
	}
	var id int64
	err = d.sql.QueryRowContext(ctx, `INSERT INTO pebble_sync_stream_subscriptions(stream_name,local_params,local_priority,ttl,expires_at)
		VALUES(?,?,?,?,?) ON CONFLICT(stream_name,local_params) DO UPDATE SET
		local_priority=min(coalesce(excluded.local_priority,local_priority),local_priority),
		ttl=excluded.ttl,expires_at=excluded.expires_at RETURNING id`, sub.Stream, string(parameters), sub.Priority, seconds, now+seconds*1_000_000).Scan(&id)
	return id, err
}

func (d *DB) Unsubscribe(ctx context.Context, id int64) error {
	_, err := d.sql.ExecContext(ctx, "UPDATE pebble_sync_stream_subscriptions SET ttl=NULL WHERE id=?", id)
	return err
}

func (d *DB) refreshSubscriptionTTL(ctx context.Context, active []int64) error {
	if len(active) == 0 {
		return nil
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := increaseSubscriptionTTL(ctx, tx, active, time.Now().UnixMicro()); err != nil {
		return err
	}
	return tx.Commit()
}

func increaseSubscriptionTTL(ctx context.Context, tx *sql.Tx, active []int64, now int64) error {
	for _, id := range active {
		if _, err := tx.ExecContext(ctx, "UPDATE pebble_sync_stream_subscriptions SET expires_at=?+ttl*1000000 WHERE id=? AND ttl IS NOT NULL", now, id); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) SubscriptionRequest(ctx context.Context, active []int64) ([]syncproto.Subscription, []int64, time.Time, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	defer tx.Rollback()
	now := time.Now().UnixMicro()
	if err := increaseSubscriptionTTL(ctx, tx, active, now); err != nil {
		return nil, nil, time.Time{}, err
	}
	extended := make(map[int64]bool, len(active))
	for _, id := range active {
		extended[id] = true
	}
	// expires_at=0 represents NULL for subscriptions created by a checkpoint.
	if _, err := tx.ExecContext(ctx, `DELETE FROM pebble_sync_stream_subscriptions
		WHERE (ttl IS NULL AND NOT active) OR (expires_at<>0 AND expires_at<?) OR (ttl IS NOT NULL AND expires_at=0)`, now); err != nil {
		return nil, nil, time.Time{}, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_stream_buckets WHERE subscription NOT IN (SELECT id FROM pebble_sync_stream_subscriptions)"); err != nil {
		return nil, nil, time.Time{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,stream_name,local_params,local_priority,expires_at FROM pebble_sync_stream_subscriptions WHERE ttl IS NOT NULL ORDER BY id")
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	defer rows.Close()
	var subs []syncproto.Subscription
	var ids []int64
	var expiry time.Time
	for rows.Next() {
		var sub syncproto.Subscription
		var params string
		var id, expiresAt int64
		var priority sql.NullInt64
		if err := rows.Scan(&id, &sub.Stream, &params, &priority, &expiresAt); err != nil {
			return nil, nil, time.Time{}, err
		}
		if priority.Valid {
			value := int(priority.Int64)
			sub.Priority = &value
		}
		if err := json.Unmarshal([]byte(params), &sub.Parameters); err != nil {
			return nil, nil, time.Time{}, err
		}
		if next := time.UnixMicro(expiresAt); !extended[id] && (expiry.IsZero() || next.Before(expiry)) {
			expiry = next
		}
		subs = append(subs, sub)
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, time.Time{}, err
	}
	return subs, ids, expiry, tx.Commit()
}

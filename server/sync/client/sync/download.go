package sync

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"sync"

	"pebble/server/sync/protocol"
)

type DownloadProgress struct {
	Buckets map[string]BucketProgress `json:"buckets"`
}

type BucketProgress struct {
	Priority    int   `json:"priority"`
	AtLast      int64 `json:"at_last"`
	SinceLast   int64 `json:"since_last"`
	TargetCount int64 `json:"target_count"`
}

type downloadState struct {
	mu         sync.Mutex
	connected  bool
	connecting bool
	buckets    map[string]BucketProgress
	applied    *int64
	rows       CheckpointRows
}

func (d *downloadState) connection(connected, connecting bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.connected, d.connecting = connected, connecting
	if !connected {
		d.buckets = nil
		d.applied = nil
	}
}

func (d *downloadState) complete(checkpoint *int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.buckets = nil
	d.applied = checkpoint
}

func (d *downloadState) hasApplied(request int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.applied != nil && *d.applied >= request
}

func (d *downloadState) checkpoint(buckets map[string]BucketProgress) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.buckets = buckets
}

func (d *downloadState) page(data *syncproto.Data) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if bucket, ok := d.buckets[data.Bucket]; ok {
		bucket.SinceLast += int64(len(data.Operations))
		d.buckets[data.Bucket] = bucket
	}
}

func (d *downloadState) addRows(changes CheckpointRows) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rows.Upserts += changes.Upserts
	d.rows.Deletes += changes.Deletes
}

func (d *downloadState) status(status *Status) {
	d.mu.Lock()
	defer d.mu.Unlock()
	status.Connected, status.Connecting = d.connected, d.connecting
	status.AppliedCheckpointRequestID = d.applied
	status.CheckpointRows = d.rows
	if d.buckets == nil {
		return
	}
	byPriority := make(map[string]BucketProgress, 4)
	for _, partial := range d.buckets {
		name := "prio_" + strconv.Itoa(partial.Priority)
		total := byPriority[name]
		total.Priority = partial.Priority
		total.TargetCount += partial.TargetCount - partial.AtLast
		total.SinceLast += partial.SinceLast
		byPriority[name] = total
	}
	status.Downloading = &DownloadProgress{Buckets: byPriority}
}

func (d *DB) trackCheckpointProgress(ctx context.Context, checkpoint []syncproto.Bucket) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	buckets := make(map[string]BucketProgress, len(checkpoint))
	for _, bucket := range checkpoint {
		progress := BucketProgress{Priority: bucket.Priority, TargetCount: bucket.Count}
		err := tx.QueryRowContext(ctx, "SELECT at_last,since_last FROM pebble_sync_bucket_progress WHERE name=?", bucket.Name).
			Scan(&progress.AtLast, &progress.SinceLast)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if progress.TargetCount < progress.AtLast+progress.SinceLast {
			progress.AtLast, progress.SinceLast = 0, 0
			if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_bucket_progress WHERE name=?", bucket.Name); err != nil {
				return err
			}
		}
		buckets[bucket.Name] = progress
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.download.checkpoint(buckets)
	return nil
}

func removeDownloadedBucket(ctx context.Context, tx *sql.Tx, bucket string) error {
	for _, query := range []string{
		"DELETE FROM pebble_sync_oplog WHERE bucket=?",
		"DELETE FROM pebble_sync_bucket_progress WHERE name=?",
		"DELETE FROM pebble_sync_buckets WHERE name=?",
	} {
		if _, err := tx.ExecContext(ctx, query, bucket); err != nil {
			return err
		}
	}
	return nil
}

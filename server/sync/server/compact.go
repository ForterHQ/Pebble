package syncserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

const (
	compactDiscoveryBatch      = 200
	compactWriteBatch          = 4 * pageSize
	compactParameterBatch      = 500
	compactMemoryLimit         = 64 * 1024 * 1024
	checkpointRequestRetention = time.Hour
)

var errCompactionGenerationChanged = errors.New("active sync config changed during compaction")

func (s *Store) runMaintenance(ctx context.Context, logger *slog.Logger, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
			err := s.maintain(attempt)
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.Warn("同步存储维护失败", "error", err)
			}
		}
	}
}

func (s *Store) maintain(ctx context.Context) error {
	const minimumNewOperations = 10_000
	var head, compactedThrough int64
	if err := s.DB.QueryRowContext(ctx, `SELECT state.last_op, maintenance.compacted_through
		FROM _pebble_sync_state AS state JOIN _pebble_sync_maintenance AS maintenance USING(id) WHERE state.id=1`).
		Scan(&head, &compactedThrough); err != nil {
		return err
	}
	if head-compactedThrough < minimumNewOperations {
		return s.pruneCheckpointRequests(ctx, time.Now().Add(-checkpointRequestRetention))
	}
	return s.Compact(ctx, nil)
}

type compactor struct {
	store                    *Store
	version, configID, maxOp int64
}

// Compact processes the currently published generation up to its initial
// checkpoint. A nil list discovers all buckets. An empty list only expires
// write checkpoint requests.
func (s *Store) Compact(ctx context.Context, buckets []string) error {
	s.compactMu.Lock()
	defer s.compactMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c := compactor{store: s}
	err := s.DB.QueryRowContext(ctx, `SELECT config.id,replica.version,state.last_op
		FROM _pebble_sync_sync_configs AS config, _pebble_sync_replica AS replica, _pebble_sync_state AS state
		WHERE config.status='ACTIVE' AND replica.rebuild=0 AND config.digest=replica.digest`).
		Scan(&c.configID, &c.version, &c.maxOp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.pruneCheckpointRequests(ctx, time.Now().Add(-checkpointRequestRetention)); err != nil {
		return err
	}
	err = c.run(ctx, buckets)
	if err == nil && buckets == nil {
		err = c.compactParameters(ctx)
	}
	if err == nil && buckets == nil {
		err = c.writeBatch(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE _pebble_sync_maintenance SET compacted_through=MAX(compacted_through,?) WHERE id=1`, c.maxOp)
			return err
		})
	}
	if errors.Is(err, errCompactionGenerationChanged) {
		return nil
	}
	return err
}

func (c compactor) compactParameters(ctx context.Context) error {
	for {
		var done bool
		err := c.writeBatch(ctx, func(tx *sql.Tx) error {
			var cursor int64
			if err := tx.QueryRowContext(ctx, "SELECT last_op FROM _pebble_sync_parameter_compaction WHERE id=1").Scan(&cursor); err != nil {
				return err
			}
			if cursor >= c.maxOp {
				done = true
				return nil
			}
			rows, err := tx.QueryContext(ctx, `SELECT index_id,key,row_id,op_id,results='[]'
				FROM _pebble_sync_parameters WHERE op_id>? AND op_id<=? ORDER BY op_id LIMIT ?`,
				cursor, c.maxOp, compactParameterBatch)
			if err != nil {
				return err
			}
			type parameterVersion struct {
				group lookupGroup
				op    int64
				dead  bool
			}
			latest := make(map[lookupGroup]parameterVersion)
			count := 0
			for rows.Next() {
				var version parameterVersion
				if err := rows.Scan(&version.group.index, &version.group.key, &version.group.id, &version.op, &version.dead); err != nil {
					rows.Close()
					return err
				}
				latest[version.group] = version
				cursor = version.op
				count++
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return err
			}
			// Readers resolve parameters in the same snapshot as the current checkpoint.
			// Delete each tombstone together with the history it shadows.
			stmt, err := tx.PrepareContext(ctx, `DELETE FROM _pebble_sync_parameters
				WHERE index_id=? AND key=? AND row_id=? AND op_id<=?`)
			if err != nil {
				return err
			}
			defer stmt.Close()
			for group, version := range latest {
				end := version.op
				if !version.dead {
					end--
				}
				if _, err := stmt.ExecContext(ctx, group.index, group.key, group.id, end); err != nil {
					return err
				}
			}
			done = count < compactParameterBatch
			if done {
				cursor = c.maxOp
			}
			_, err = tx.ExecContext(ctx, "UPDATE _pebble_sync_parameter_compaction SET last_op=? WHERE id=1", cursor)
			return err
		})
		if err != nil || done {
			return err
		}
	}
}

func (c compactor) run(ctx context.Context, buckets []string) error {
	if buckets != nil {
		for _, bucket := range buckets {
			if err := c.compactBucket(ctx, bucket); err != nil {
				return err
			}
		}
		return nil
	}
	lastBucket := ""
	for {
		rows, err := c.store.DB.QueryContext(ctx, `SELECT name FROM _pebble_sync_buckets
			WHERE name>? AND count>0 ORDER BY name LIMIT ?`, lastBucket, compactDiscoveryBatch)
		if err != nil {
			return err
		}
		var batch []string
		for rows.Next() {
			var bucket string
			if err := rows.Scan(&bucket); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, bucket)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, bucket := range batch {
			if err := c.compactBucket(ctx, bucket); err != nil {
				return err
			}
		}
		if len(batch) < compactDiscoveryBatch {
			return nil
		}
		lastBucket = batch[len(batch)-1]
	}
}

func (c compactor) compactBucket(ctx context.Context, bucket string) error {
	var cursor int64
	for cursor < c.maxOp {
		end, err := c.markSuperseded(ctx, bucket, cursor)
		if err != nil {
			return err
		}
		if end == cursor {
			break
		}
		cursor = end
	}
	var firstLive int64
	if err := c.store.DB.QueryRowContext(ctx, `SELECT COALESCE(MIN(op_id),0)
		FROM _pebble_sync_operations WHERE bucket=? AND op_id<=? AND kind='PUT'`, bucket, c.maxOp).Scan(&firstLive); err != nil {
		return err
	}
	end := c.maxOp
	if firstLive != 0 {
		end = firstLive - 1
	}
	var through, count int64
	err := c.store.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(op_id),0),COUNT(CASE WHEN kind!='CLEAR' THEN 1 END)
		FROM _pebble_sync_operations WHERE bucket=? AND op_id<=?`, bucket, end).Scan(&through, &count)
	if err != nil || count < 2 {
		return err
	}
	for {
		done, err := c.clearBatch(ctx, bucket, through)
		if err != nil || done {
			return err
		}
	}
}

func (c compactor) markSuperseded(ctx context.Context, bucket string, after int64) (end int64, err error) {
	err = c.writeBatch(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(op_id),?2) FROM (
			SELECT op_id FROM _pebble_sync_operations
			WHERE bucket=?1 AND op_id>?2 AND op_id<=?3 ORDER BY op_id LIMIT ?4
		)`, bucket, after, c.maxOp, compactWriteBatch).Scan(&end); err != nil || end == after {
			return err
		}

		// Group by row identity once for the captured range, then update the
		// interval without keeping a reader open across the writes.
		rows, err := tx.QueryContext(ctx, `WITH latest AS MATERIALIZED (
			SELECT object_type,object_id,subkey,MAX(op_id) AS target
			FROM _pebble_sync_operations WHERE bucket=?1 AND op_id<=?4
				AND kind IN ('PUT','REMOVE')
			GROUP BY object_type,object_id,subkey
		)
		SELECT previous.op_id,latest.target FROM latest
		JOIN _pebble_sync_operations AS previous USING (object_type,object_id,subkey)
		WHERE previous.bucket=?1 AND previous.op_id>?2 AND previous.op_id<=?3
			AND previous.op_id<latest.target AND previous.kind IN ('PUT','REMOVE')`,
			bucket, after, end, c.maxOp)
		if err != nil {
			return err
		}
		type supersession struct{ sequence, replacement int64 }
		var superseded []supersession
		for rows.Next() {
			var change supersession
			if err := rows.Scan(&change.sequence, &change.replacement); err != nil {
				rows.Close()
				return err
			}
			superseded = append(superseded, change)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(superseded) == 0 {
			return err
		}
		update, err := tx.PrepareContext(ctx, `UPDATE _pebble_sync_operations
			SET kind='MOVE',object_type='',object_id='',subkey='',data='',target_op=?
			WHERE bucket=? AND op_id=?`)
		if err != nil {
			return err
		}
		defer update.Close()
		for _, change := range superseded {
			if _, err := update.ExecContext(ctx, change.replacement, bucket, change.sequence); err != nil {
				return err
			}
		}
		return nil
	})
	return end, err
}

// Each write transaction checks that it still belongs to the generation whose
// operation IDs were scanned. Publishing a new config replaces bucket storage.
func (c compactor) writeBatch(ctx context.Context, run func(*sql.Tx) error) error {
	tx, err := c.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM _pebble_sync_sync_configs AS config,_pebble_sync_replica AS replica
		WHERE config.id=? AND config.status='ACTIVE' AND replica.version=? AND replica.rebuild=0)`,
		c.configID, c.version).Scan(&current)
	if err != nil {
		return err
	}
	if !current {
		return errCompactionGenerationChanged
	}
	if err := run(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (c compactor) clearBatch(ctx context.Context, bucket string, until int64) (done bool, err error) {
	err = c.writeBatch(ctx, func(tx *sql.Tx) error {
		var last, checksum, count, nonClear, target, unexpected int64
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(op_id),0),COALESCE(SUM(checksum),0),COUNT(*),
			COUNT(CASE WHEN kind!='CLEAR' THEN 1 END),COALESCE(MAX(target_op),0),
			COUNT(CASE WHEN kind NOT IN ('MOVE','REMOVE','CLEAR') THEN 1 END)
			FROM (SELECT op_id,checksum,kind,target_op FROM _pebble_sync_operations WHERE bucket=? AND op_id<=?
				ORDER BY op_id LIMIT ?)`, bucket, until, compactWriteBatch).
			Scan(&last, &checksum, &count, &nonClear, &target, &unexpected)
		if err != nil {
			return err
		}
		if unexpected != 0 {
			return fmt.Errorf("unexpected operation in CLEAR prefix for bucket %q through %d", bucket, last)
		}
		if nonClear == 0 {
			done = true
			return nil
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM _pebble_sync_operations WHERE bucket=? AND op_id<=?", bucket, last); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO _pebble_sync_operations(bucket,op_id,kind,object_type,object_id,subkey,data,checksum,target_op)
			VALUES (?,?,'CLEAR','','','','',?,?)`, bucket, last, uint32(checksum), target); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE _pebble_sync_buckets SET count=count-? WHERE name=?", count-1, bucket)
		return err
	})
	return done, err
}

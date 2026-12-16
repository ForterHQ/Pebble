package sync

import (
	"context"
	"database/sql"
	"errors"
)

var errActiveIteration = errors.New("cannot clear or trigger resync while a sync iteration is active")

type ClearOptions struct {
	Local          bool `json:"clear_local"`
	Soft           bool `json:"soft"`
	DiscardPending bool `json:"discard_pending"`
}

func (d *DB) ClearCache(ctx context.Context) error {
	return d.Clear(ctx, ClearOptions{})
}

func (d *DB) Clear(ctx context.Context, options ClearOptions) error {
	if !d.synchronize.TryLock() {
		return errActiveIteration
	}
	defer d.synchronize.Unlock()
	d.upload.Lock()
	defer d.upload.Unlock()
	d.checkpoint.Lock()
	defer d.checkpoint.Unlock()

	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if !options.DiscardPending {
		var pending bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pebble_sync_crud) OR EXISTS(SELECT 1 FROM pebble_sync_uploaded) OR target=-1 OR target>applied FROM pebble_sync_state").Scan(&pending); err != nil {
			return err
		}
		if pending {
			return errors.New("有尚未确认的离线写入，请使用重新同步保留这些修改")
		}
	} else if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_failed"); err != nil {
		return err
	}
	if options.Soft {
		if err := refreshPublishedRows(ctx, tx); err != nil {
			return err
		}
	} else {
		for _, query := range []string{"DELETE FROM pebble_sync_oplog", "DELETE FROM pebble_sync_buckets", "DELETE FROM pebble_sync_bucket_progress"} {
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
	}
	for _, query := range []string{
		"DELETE FROM pebble_sync_crud", "DELETE FROM pebble_sync_transactions", "DELETE FROM pebble_sync_uploaded",
		"DELETE FROM pebble_sync_rows", "DELETE FROM pebble_sync_raw_projection", "DELETE FROM pebble_sync_sync_state", "DELETE FROM pebble_sync_reconcile_rows",
		"DELETE FROM pebble_sync_visible_buckets", "DELETE FROM pebble_sync_stream_buckets", "DELETE FROM pebble_sync_stream_subscriptions",
		"UPDATE pebble_sync_state SET target=0,requested=0,applied=0,last_op=0,seen_write=0",
	} {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	tables, err := managedTables(ctx, tx)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if !table.LocalOnly || options.Local {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+sqlIdentifier(table.storage())); err != nil {
				return err
			}
		}
	}
	raw, err := rawTables(ctx, tx)
	if err != nil {
		return err
	}
	for _, table := range raw {
		if table.Clear != "" {
			if _, err := tx.ExecContext(ctx, table.Clear); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.seeded = false
	return nil
}

func (d *DB) TriggerResync(ctx context.Context, clearProgress bool) error {
	return d.resync(ctx, clearProgress, false)
}

// Redownload drops bucket cursors but keeps published rows and local edits until
// a verified checkpoint can replace them.
func (d *DB) Redownload(ctx context.Context) error {
	return d.resync(ctx, true, true)
}

func (d *DB) resync(ctx context.Context, clearProgress, redownload bool) error {
	if !d.synchronize.TryLock() {
		return errActiveIteration
	}
	defer d.synchronize.Unlock()
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if redownload {
		for _, sql := range []string{"DELETE FROM pebble_sync_oplog", "DELETE FROM pebble_sync_buckets", "DELETE FROM pebble_sync_bucket_progress"} {
			if _, err := tx.ExecContext(ctx, sql); err != nil {
				return err
			}
		}
	} else if err := refreshPublishedRows(ctx, tx); err != nil {
		return err
	}
	if clearProgress {
		for _, query := range []string{"DELETE FROM pebble_sync_sync_state", "UPDATE pebble_sync_stream_subscriptions SET last_synced_at=NULL"} {
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func refreshPublishedRows(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "UPDATE pebble_sync_buckets SET refresh=1")
	return err
}

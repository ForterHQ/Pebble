package syncserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// CDC encodes columns in physical order, matching assetColumns. Ignore staging
// progress and let record events handle all attachment lifecycle transitions.
var assetStatusIndex = slices.Index(strings.Split(assetColumns, ","), "status")

func (b *replicaBatch) trackAssetUpdate(event sourceEvent) error {
	var id string
	for _, image := range [][]byte{event.before, event.after} {
		values, err := decodeRecord(image)
		if err != nil || len(values) <= assetStatusIndex {
			return errCDCGap
		}
		if values[assetStatusIndex] != "attached" {
			return nil
		}
		id, _ = values[0].(string)
	}
	if id != "" {
		b.assetUpdates = append(b.assetUpdates, id)
	}
	return nil
}

// An asset inherits the source key and partition of each projection exposing
// its file field. Normal membership removal also handles partial unsubscription.
func projectAssets(ctx context.Context, tx *sql.Tx, p sourceProjection, row Row, args []any, members map[rowKey]Row) error {
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(row.Data), &values); err != nil {
		return err
	}
	var record string
	for i, c := range p.Columns {
		if c.Name == "id" {
			record, _ = args[i].(string)
			break
		}
	}
	for name, c := range p.files {
		value := values[name]
		if len(value) == 0 {
			continue
		}
		var ids []string
		if c.LogicalType == "file_array" {
			if err := json.Unmarshal(value, &ids); err != nil {
				return err
			}
		} else {
			var single string
			if err := json.Unmarshal(value, &single); err != nil {
				return err
			}
			if single == "" {
				continue
			}
			ids = []string{single}
		}
		for _, id := range ids {
			if !assetPattern.MatchString(id) {
				continue
			}
			a, err := assetProjection(ctx, tx, id, true)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if a.Record != record || a.Field != c.FileID || !strings.EqualFold(a.Table, p.Table) {
				continue
			}
			data, err := a.encode(c.FileProtected)
			if err != nil {
				return err
			}
			members[rowKey{assetTable, id, row.Subkey}] = Row{Table: assetTable, ID: id, Subkey: row.Subkey, Data: data}
		}
	}
	return nil
}

type projectedAsset struct {
	asset
	Table  string `json:"-"`
	Fields string `json:"-"`
}

// A CDC batch can end before an already committed detach. Retained metadata
// can still describe the historical row. Download authorization always uses
// the current binding. Independent metadata updates require a live binding.
func assetProjection(ctx context.Context, tx *sql.Tx, id string, historical bool) (projectedAsset, error) {
	var a projectedAsset
	err := tx.QueryRowContext(ctx, `SELECT a.id,a.collection_id,a.record_id,a.field_id,a.name,a.size,a.checksum,a.mime,a.metadata,a.created_at,c.name,c.fields
        FROM _pebble_assets a JOIN _collections c ON c.id=a.collection_id
        WHERE a.id=? AND (a.status='attached' OR (? AND a.status='detached'))`, id, historical).Scan(&a.ID, &a.Collection, &a.Record, &a.Field, &a.Name, &a.Size, &a.Checksum, &a.Mime, &a.Metadata, &a.Created, &a.Table, &a.Fields)
	return a, err
}

func (a projectedAsset) encode(protected bool) (string, error) {
	raw, err := json.Marshal(struct {
		asset
		Protected bool            `json:"protected"`
		Info      json.RawMessage `json:"metadata"`
	}{a.asset, protected, json.RawMessage(a.Metadata)})
	return string(raw), err
}

func refreshAssetMembers(ctx context.Context, tx *sql.Tx, id string, head int64, last *int64) error {
	a, err := assetProjection(ctx, tx, id, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var fields []struct {
		ID        string
		Protected bool
		Hidden    bool
	}
	if err = json.Unmarshal([]byte(a.Fields), &fields); err != nil {
		return err
	}
	for _, f := range fields {
		if f.ID != a.Field || f.Hidden {
			continue
		}
		data, err := a.encode(f.Protected)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT bucket,subkey FROM _pebble_sync_members_by_source WHERE object_type=? AND object_id=?", assetTable, id)
		if err != nil {
			return err
		}
		updates := newReplicaChanges()
		for rows.Next() {
			var bucket, source string
			if err := rows.Scan(&bucket, &source); err != nil {
				rows.Close()
				return err
			}
			if updates.buckets[bucket] == nil {
				updates.buckets[bucket] = map[rowKey]Row{}
			}
			updates.buckets[bucket][rowKey{assetTable, id, source}] = Row{Table: assetTable, ID: id, Subkey: source, Data: data}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		return publishBuckets(ctx, tx, head, updates.buckets, last)
	}
	return nil
}

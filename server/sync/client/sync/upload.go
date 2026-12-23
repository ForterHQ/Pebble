package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"pebble/server/sync/protocol"
)

// RequestCheckpoint creates a durable wait marker without changing the gate
// used to reconcile locally uploaded changes.
func (d *DB) RequestCheckpoint(ctx context.Context, transport Transport) (int64, error) {
	d.checkpoint.Lock()
	defer d.checkpoint.Unlock()

	client, err := d.ClientID(ctx)
	if err != nil {
		return 0, err
	}
	if err := d.seedCheckpoint(ctx, transport, client, false); err != nil {
		return 0, err
	}
	requested, err := d.nextCheckpointID(ctx)
	if err != nil {
		return 0, err
	}
	return requestWriteCheckpoint(ctx, transport, client, requested)
}

func (d *DB) CurrentCheckpointRequestID(ctx context.Context) (id int64, err error) {
	err = d.sql.QueryRowContext(ctx, "SELECT requested FROM pebble_sync_state").Scan(&id)
	return
}

func (d *DB) CheckpointChanges() <-chan struct{} { return d.checkpointChanges }

func (d *DB) notifyCheckpoint() {
	select {
	case d.checkpointChanges <- struct{}{}:
	default:
	}
}

func (d *DB) PendingCheckpointRequestID(ctx context.Context) (int64, error) {
	d.checkpoint.Lock()
	defer d.checkpoint.Unlock()
	if !d.seeded {
		return 0, nil
	}
	id, err := d.CurrentCheckpointRequestID(ctx)
	if err != nil || d.download.hasApplied(id) {
		return 0, err
	}
	return id, nil
}

// RetryCheckpoint reaffirms a request that is still current after the retry delay.
func (d *DB) RetryCheckpoint(ctx context.Context, transport Transport, requested int64) error {
	d.checkpoint.Lock()
	defer d.checkpoint.Unlock()
	if !d.seeded || requested <= 0 || d.download.hasApplied(requested) {
		return nil
	}
	current, err := d.CurrentCheckpointRequestID(ctx)
	if err != nil {
		return err
	}
	if current != requested {
		return nil
	}
	client, err := d.ClientID(ctx)
	if err != nil {
		return err
	}
	_, err = requestWriteCheckpoint(ctx, transport, client, requested)
	return err
}

// Upload sends whole CRUD transactions before requesting their write
// checkpoint. The persisted request counter allows reconnections and the retry
// loop to reaffirm the latest ID.
func (d *DB) Upload(ctx context.Context, transport Transport) error {
	return d.UploadWithStatus(ctx, transport, nil)
}

// UploadWithStatus reports active uploads and committed queue changes.
func (d *DB) UploadWithStatus(ctx context.Context, transport Transport, onStatusChanged func(uploading bool)) error {
	d.upload.Lock()
	defer d.upload.Unlock()
	uploading := false
	defer func() {
		if uploading && onStatusChanged != nil {
			onStatusChanged(false)
		}
	}()
	client, err := d.ClientID(ctx)
	if err != nil {
		return err
	}
	for {
		request, err := d.nextUpload(ctx, client)
		if err != nil {
			return err
		}
		if len(request.Entries) == 0 {
			break
		}
		if !uploading {
			uploading = true
			if onStatusChanged != nil {
				onStatusChanged(true)
			}
		}
		rejection, err := sendUpload(ctx, transport, request)
		if err != nil {
			return err
		}
		if err := d.completeUpload(ctx, request, rejection); err != nil {
			return err
		}
		if onStatusChanged != nil {
			onStatusChanged(true)
		}
	}
	if err := d.postCheckpoint(ctx, transport, client); err != nil {
		return err
	}
	d.notifyUpload()
	return nil
}

func sendUpload(ctx context.Context, transport Transport, request syncproto.Upload) (string, error) {
	response, err := transport.Do(ctx, "/sync/upload", request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK, http.StatusNoContent:
		return "", nil
	case http.StatusRequestEntityTooLarge:
		raw, _ := json.Marshal(map[string]string{"code": "TRANSACTION_TOO_LARGE", "message": syncproto.ErrUploadTooLarge.Error()})
		return string(raw), nil
	}
	failure := responseError(response)
	if response.StatusCode == http.StatusUnprocessableEntity {
		var details struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal([]byte(failure.Body), &details) == nil && details.Code != "" && details.Message != "" {
			return failure.Body, nil
		}
	}
	return "", failure
}

func (d *DB) nextUpload(ctx context.Context, client string) (syncproto.Upload, error) {
	return loadUpload(ctx, d.sql, client, 0)
}

func loadUpload(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, client string, id int64) (syncproto.Upload, error) {
	out := syncproto.Upload{ClientID: client}
	rows, err := q.QueryContext(ctx, `SELECT c.tx_id,c.kind,c.object_type,c.object_id,c.data,c.old_values,c.metadata,s.definition
		FROM pebble_sync_crud c LEFT JOIN pebble_sync_managed_schema s ON s.name=c.object_type
		WHERE c.tx_id=COALESCE(NULLIF(?,0),(SELECT MIN(tx_id) FROM pebble_sync_crud)) ORDER BY c.id`, id)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var entry syncproto.Entry
		var data string
		var old, metadata, schema sql.NullString
		if err := rows.Scan(&out.TxID, &entry.Op, &entry.Table, &entry.ID, &data, &old, &metadata, &schema); err != nil {
			return out, err
		}
		if entry.Op != "DELETE" {
			if err := json.Unmarshal([]byte(data), &entry.Data); err != nil {
				return out, err
			}
		}
		if schema.Valid && len(entry.Data) != 0 {
			var table Table
			if err := json.Unmarshal([]byte(schema.String), &table); err != nil {
				return out, err
			}
			for _, column := range table.Columns {
				if column.LogicalType != "enum_int_array" && column.LogicalType != "enum_text_array" {
					continue
				}
				if entry.Op == "PUT" && string(entry.Data[column.Name]) == "null" {
					entry.Data[column.Name] = json.RawMessage("[]")
					continue
				}
				var text string
				if json.Unmarshal(entry.Data[column.Name], &text) == nil && strings.HasPrefix(text, "[") && json.Valid([]byte(text)) {
					entry.Data[column.Name] = json.RawMessage(text)
				}
			}
		}
		if old.Valid {
			entry.Old = json.RawMessage(old.String)
		}
		if metadata.Valid {
			entry.Metadata = &metadata.String
		}
		out.Entries = append(out.Entries, entry)
	}
	return out, rows.Err()
}

func (d *DB) completeUpload(ctx context.Context, request syncproto.Upload, rejection string) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := finishUpload(ctx, tx, request, rejection); err != nil {
		return err
	}
	return tx.Commit()
}

func finishUpload(ctx context.Context, tx *sql.Tx, request syncproto.Upload, rejection string) error {
	if rejection != "" {
		raw, err := json.Marshal(request.Entries)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO pebble_sync_failed VALUES (?,?,?) ON CONFLICT DO NOTHING", request.TxID, string(raw), rejection); err != nil {
			return err
		}
	}
	// Priority zero can publish while the write checkpoint is still pending.
	// Keep the optimistic edits available until a full checkpoint supersedes them.
	if _, err := tx.ExecContext(ctx, "INSERT INTO pebble_sync_uploaded SELECT id,kind,object_type,object_id,data FROM pebble_sync_crud WHERE tx_id=? AND manual=0", request.TxID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_crud WHERE tx_id=?", request.TxID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_transactions WHERE id=?", request.TxID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE pebble_sync_state SET target=-1")
	return err
}

func (d *DB) postCheckpoint(ctx context.Context, transport Transport, client string) error {
	var target int64
	var sequence sql.NullInt64
	var queued bool
	if err := d.sql.QueryRowContext(ctx, `SELECT target,
		(SELECT seq FROM sqlite_sequence WHERE name='pebble_sync_crud'),
		EXISTS(SELECT 1 FROM pebble_sync_crud) FROM pebble_sync_state`).Scan(&target, &sequence, &queued); err != nil {
		return err
	}
	if target != -1 || !sequence.Valid || queued {
		return nil
	}
	d.checkpoint.Lock()
	defer d.checkpoint.Unlock()
	if err := d.seedCheckpoint(ctx, transport, client, false); err != nil {
		return err
	}
	requested, err := d.nextCheckpointID(ctx)
	if err != nil {
		return err
	}
	accepted, err := requestWriteCheckpoint(ctx, transport, client, requested)
	if err != nil {
		return err
	}
	// Any CRUD added during the request needs a fresh source checkpoint.
	_, err = d.sql.ExecContext(ctx, `UPDATE pebble_sync_state SET target=?
		WHERE target=-1 AND NOT EXISTS(SELECT 1 FROM pebble_sync_crud)
		AND (SELECT seq FROM sqlite_sequence WHERE name='pebble_sync_crud')=?`, accepted, sequence.Int64)
	return err
}

func (d *DB) seedCheckpoint(ctx context.Context, transport Transport, client string, reconnect bool) error {
	if d.seeded && !reconnect {
		return nil
	}
	var requested, target int64
	if err := d.sql.QueryRowContext(ctx, "SELECT requested,target FROM pebble_sync_state").Scan(&requested, &target); err != nil {
		return err
	}
	accepted, err := requestWriteCheckpoint(ctx, transport, client, max(requested, target, 1))
	if err != nil {
		return err
	}
	if _, err := d.sql.ExecContext(ctx, "UPDATE pebble_sync_state SET requested=MAX(requested,?)", accepted); err != nil {
		return err
	}
	d.seeded = true
	d.notifyCheckpoint()
	return nil
}

func (d *DB) nextCheckpointID(ctx context.Context) (int64, error) {
	var id int64
	err := d.sql.QueryRowContext(ctx, `UPDATE pebble_sync_state SET requested=requested+1
		WHERE requested<? RETURNING requested`, maxCheckpointID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errors.New("write checkpoint counter exhausted")
	}
	if err == nil {
		d.notifyCheckpoint()
	}
	return id, err
}

func requestWriteCheckpoint(ctx context.Context, transport Transport, client string, requested int64) (int64, error) {
	response, err := transport.Do(ctx, "/sync/checkpoint-request", syncproto.CheckpointRequest{ClientID: client, ID: requested})
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, responseError(response)
	}
	var accepted syncproto.CheckpointResponse
	if err := json.NewDecoder(response.Body).Decode(&accepted); err != nil {
		return 0, err
	}
	if accepted.Data.ID < requested {
		return 0, errors.New("invalid checkpoint acceptance")
	}
	return accepted.Data.ID, nil
}

func (d *DB) notifyUpload() {
	select {
	case d.uploaded <- struct{}{}:
	default:
	}
}

func (d *DB) Failures(ctx context.Context) ([]json.RawMessage, error) {
	rows, err := d.sql.QueryContext(ctx, "SELECT tx_id,data,rejection FROM pebble_sync_failed ORDER BY tx_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var sequence int64
		var data, rejection string
		if err := rows.Scan(&sequence, &data, &rejection); err != nil {
			return nil, err
		}
		item, err := json.Marshal(map[string]any{"tx_id": sequence, "crud": json.RawMessage(data), "error": rejection})
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

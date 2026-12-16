// Package sync implements the Pebble client synchronization engine.
package sync

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/mattn/go-sqlite3"

	"pebble/server/sync/protocol"
)

type DB struct {
	sql               *sql.DB
	identity          string
	synchronize       sync.Mutex
	download          downloadState
	upload            sync.Mutex
	checkpoint        sync.Mutex
	seeded            bool // Protected by checkpoint.
	uploaded          chan struct{}
	crud              chan struct{}
	checkpointChanges chan struct{}
}

type sqliteConnector string

const sqliteRecursive = 33 // SQLITE_RECURSIVE from sqlite3.h.

func (c sqliteConnector) Driver() driver.Driver { return &sqlite3.SQLiteDriver{} }

func (c sqliteConnector) Connect(context.Context) (driver.Conn, error) {
	raw, err := c.Driver().Open(string(c))
	if err != nil {
		return nil, err
	}
	conn := &sqliteConnection{SQLiteConn: raw.(*sqlite3.SQLiteConn)}
	for name, fn := range map[string]any{
		"pebble_diff":          diffObjects,
		"pebble_json_merge":    mergeObjects,
		"pebble_strip_subtype": func(value any) any { return value },
	} {
		if err := conn.RegisterFunc(name, fn, true); err != nil {
			raw.Close()
			return nil, err
		}
	}
	conn.RegisterAuthorizer(func(action int, name, _, database string) int {
		if conn.readTables != nil {
			switch action {
			case sqlite3.SQLITE_READ:
				if database == "main" {
					conn.readTables[name] = struct{}{}
				}
			case sqlite3.SQLITE_SELECT, sqlite3.SQLITE_FUNCTION, sqliteRecursive:
			default:
				return sqlite3.SQLITE_DENY
			}
		}
		// Application statements run in a transaction owned by the SDK.
		if conn.executingStatements && (action == sqlite3.SQLITE_TRANSACTION || action == sqlite3.SQLITE_SAVEPOINT) {
			return sqlite3.SQLITE_DENY
		}
		return sqlite3.SQLITE_OK
	})
	return conn, nil
}

type sqliteConnection struct {
	*sqlite3.SQLiteConn
	executingStatements bool
	readTables          map[string]struct{}
}

func Open(path, identity string) (*DB, error) {
	if identity == "" || strings.ContainsAny(path, "?#") {
		return nil, errors.New("sync requires an account identity and a plain SQLite path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	db := sql.OpenDB(sqliteConnector(path + "?_journal_mode=WAL&_busy_timeout=10000&_txlock=immediate"))
	db.SetMaxOpenConns(1)
	d := &DB{sql: db, identity: identity, uploaded: make(chan struct{}, 1), crud: make(chan struct{}, 1),
		checkpointChanges: make(chan struct{}, 1)}
	if err := d.init(); err != nil {
		db.Close()
		return nil, err
	}
	return d, nil
}

func (d *DB) Close() error { return d.sql.Close() }

// CRUDChanges wakes the uploader after a local write or the first line of a stream.
func (d *DB) CRUDChanges() <-chan struct{} { return d.crud }

// NotifyLocalWrite wakes the uploader after a transaction on an SDK connection.
func (d *DB) NotifyLocalWrite() { d.notifyCRUD() }

func (d *DB) notifyCRUD() {
	select {
	case d.crud <- struct{}{}:
	default:
	}
}

func (d *DB) init() error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS pebble_sync_identity (id INTEGER PRIMARY KEY CHECK(id=1), account TEXT NOT NULL, client_id TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_state (id INTEGER PRIMARY KEY CHECK(id=1), capture_tx INTEGER NOT NULL DEFAULT 0,
			target INTEGER NOT NULL DEFAULT 0, requested INTEGER NOT NULL DEFAULT 0,
			applied INTEGER NOT NULL DEFAULT 0, last_op INTEGER NOT NULL DEFAULT 0,
			seen_write INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO pebble_sync_state(id) VALUES (1) ON CONFLICT DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_transactions (id INTEGER PRIMARY KEY AUTOINCREMENT)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_crud (id INTEGER PRIMARY KEY AUTOINCREMENT, tx_id INTEGER NOT NULL, kind TEXT NOT NULL,
			object_type TEXT NOT NULL, object_id TEXT NOT NULL, data TEXT NOT NULL,
			old_values TEXT, metadata TEXT, manual INTEGER NOT NULL DEFAULT 0)`,
		`CREATE INDEX IF NOT EXISTS pebble_sync_crud_tx ON pebble_sync_crud(tx_id,id)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_uploaded (id INTEGER PRIMARY KEY, kind TEXT NOT NULL,
			object_type TEXT NOT NULL, object_id TEXT NOT NULL, data TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_failed (tx_id INTEGER PRIMARY KEY, data TEXT NOT NULL, rejection TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_rows (object_type TEXT NOT NULL,id TEXT NOT NULL,data TEXT NOT NULL,PRIMARY KEY(object_type,id))`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_managed_schema (name TEXT PRIMARY KEY, definition TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_managed_versions (name TEXT PRIMARY KEY, version INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_query_versions (name TEXT PRIMARY KEY, version INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_raw_schema (name TEXT PRIMARY KEY, definition TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_raw_projection (object_type TEXT NOT NULL,id TEXT NOT NULL,data TEXT NOT NULL,PRIMARY KEY(object_type,id))`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_sync_state (priority INTEGER PRIMARY KEY, last_synced_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_bucket_progress (name TEXT PRIMARY KEY, at_last INTEGER NOT NULL, since_last INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_buckets (name TEXT PRIMARY KEY, last_op INTEGER NOT NULL DEFAULT 0, checksum INTEGER NOT NULL DEFAULT 0,
			refresh INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_oplog (bucket TEXT NOT NULL,object_type TEXT NOT NULL,id TEXT NOT NULL,subkey TEXT NOT NULL,
			op_id INTEGER NOT NULL,data TEXT NOT NULL,PRIMARY KEY(bucket,object_type,id,subkey))`,
		`CREATE INDEX IF NOT EXISTS pebble_sync_oplog_rows ON pebble_sync_oplog(object_type,id,op_id)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_stream_buckets (subscription INTEGER NOT NULL, bucket TEXT NOT NULL, PRIMARY KEY(subscription,bucket))`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_stream_subscriptions (id INTEGER PRIMARY KEY AUTOINCREMENT, stream_name TEXT NOT NULL,
			local_params TEXT NOT NULL, local_priority INTEGER, ttl INTEGER, expires_at INTEGER NOT NULL,
			active INTEGER NOT NULL DEFAULT 0, is_default INTEGER NOT NULL DEFAULT 0, effective_priority INTEGER, last_synced_at INTEGER,
			UNIQUE(stream_name,local_params))`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_visible_buckets (bucket TEXT NOT NULL,object_type TEXT NOT NULL,id TEXT NOT NULL,
			subkey TEXT NOT NULL,op_id INTEGER NOT NULL,data TEXT NOT NULL,PRIMARY KEY(bucket,object_type,id,subkey))`,
		`CREATE INDEX IF NOT EXISTS pebble_sync_visible_rows ON pebble_sync_visible_buckets(object_type,id,op_id)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_publish_buckets (name TEXT PRIMARY KEY)`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_publish_rows (object_type TEXT NOT NULL,id TEXT NOT NULL,PRIMARY KEY(object_type,id))`,
		`CREATE TABLE IF NOT EXISTS pebble_sync_reconcile_rows (object_type TEXT NOT NULL,id TEXT NOT NULL,PRIMARY KEY(object_type,id))`,
		`CREATE VIEW IF NOT EXISTS pebble_sync_data AS SELECT object_type,id,data,'PUT' AS kind FROM pebble_sync_rows`,
		`CREATE TRIGGER IF NOT EXISTS pebble_sync_put INSTEAD OF INSERT ON pebble_sync_data BEGIN
			INSERT INTO pebble_sync_crud(tx_id,kind,object_type,object_id,data)
				SELECT capture_tx,NEW.kind,NEW.object_type,NEW.id,NEW.data FROM pebble_sync_state;
		END`,
		`CREATE TRIGGER IF NOT EXISTS pebble_sync_patch INSTEAD OF UPDATE ON pebble_sync_data BEGIN
			INSERT INTO pebble_sync_crud(tx_id,kind,object_type,object_id,data)
				SELECT capture_tx,'PATCH',OLD.object_type,OLD.id,NEW.data FROM pebble_sync_state;
		END`,
		`CREATE TRIGGER IF NOT EXISTS pebble_sync_delete INSTEAD OF DELETE ON pebble_sync_data BEGIN
			INSERT INTO pebble_sync_crud(tx_id,kind,object_type,object_id,data)
				SELECT capture_tx,'DELETE',OLD.object_type,OLD.id,'{}' FROM pebble_sync_state;
		END`,
		// Local table triggers and SDK writes both enqueue here. Apply the pending
		// view and invalidate the previous write receipt in the same transaction.
		`CREATE TRIGGER IF NOT EXISTS pebble_sync_preview_mutation AFTER INSERT ON pebble_sync_crud
			WHEN NEW.manual=0
		BEGIN
			INSERT INTO pebble_sync_rows(object_type,id,data)
			SELECT NEW.object_type,NEW.object_id,NEW.data WHERE NEW.kind='PUT'
			ON CONFLICT(object_type,id) DO UPDATE SET data=excluded.data;
			UPDATE pebble_sync_rows SET data=(SELECT json_group_object(key,json(raw)) FROM (
				SELECT key,pebble_sync_rows.data -> fullkey AS raw FROM json_each(pebble_sync_rows.data)
				WHERE key NOT IN (SELECT key FROM json_each(NEW.data))
				UNION ALL SELECT key,NEW.data -> fullkey FROM json_each(NEW.data)))
			WHERE NEW.kind='PATCH' AND object_type=NEW.object_type AND id=NEW.object_id;
			DELETE FROM pebble_sync_rows WHERE NEW.kind='DELETE' AND object_type=NEW.object_type AND id=NEW.object_id;
			UPDATE pebble_sync_state SET target=-1,seen_write=0,applied=0 WHERE id=1;
		END`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	var seen string
	err = tx.QueryRow("SELECT account FROM pebble_sync_identity WHERE id=1").Scan(&seen)
	if errors.Is(err, sql.ErrNoRows) {
		var key [16]byte
		if _, err = rand.Read(key[:]); err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO pebble_sync_identity VALUES(1,?,?)", d.identity, hex.EncodeToString(key[:]))
	} else if err == nil && seen != d.identity {
		return errors.New("sync database belongs to another account")
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// NewID uses Pebble's default ID alphabet and length.
func NewID() (string, error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	var id [15]byte
	for i := range id {
		var b [1]byte
		for {
			if _, err := rand.Read(b[:]); err != nil {
				return "", err
			}
			if b[0] < 252 {
				break
			}
		}
		id[i] = alphabet[int(b[0])%len(alphabet)]
	}
	return string(id[:]), nil
}

var tablePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

func (d *DB) Write(ctx context.Context, entries []syncproto.Entry) (int64, error) {
	if len(entries) == 0 {
		return 0, errors.New("invalid CRUD transaction size")
	}
	return d.writeTransaction(ctx, func(tx *sql.Tx) error {
		tables, err := managedTables(ctx, tx)
		if err != nil {
			return err
		}
		managed := make(map[string]Table, len(tables))
		for _, table := range tables {
			managed[table.Name] = table
		}
		for _, entry := range entries {
			table, exists := managed[entry.Table]
			if exists {
				err = writeManagedEntry(ctx, tx, entry, table)
			} else {
				err = writeEntry(ctx, tx, entry)
			}
			if err != nil {
				return err
			}
		}
		// Disable local capture while mirroring API writes into raw tables.
		if _, err := tx.ExecContext(ctx, "UPDATE pebble_sync_state SET capture_tx=0"); err != nil {
			return err
		}
		return projectTables(ctx, tx)
	})
}

func writeManagedEntry(ctx context.Context, tx *sql.Tx, entry syncproto.Entry, table Table) error {
	relation := sqlIdentifier(table.view())
	columns := slices.Sorted(maps.Keys(entry.Data))
	fields, values := make([]string, 0, len(columns)+2), make([]any, 0, len(columns)+2)
	for _, column := range columns {
		if strings.EqualFold(column, "id") {
			return errors.New("id cannot be patched")
		}
		raw := bytes.TrimSpace(entry.Data[column])
		if !json.Valid(raw) {
			return fmt.Errorf("invalid JSON value for %s", column)
		}
		value := rawColumnValue(raw)
		if raw[0] == '{' || raw[0] == '[' {
			value = string(raw)
		}
		fields, values = append(fields, sqlIdentifier(column)), append(values, value)
	}
	metadata := table.IncludeMetadata && !table.Direct && entry.Metadata != nil
	if metadata {
		fields, values = append(fields, "_metadata"), append(values, *entry.Metadata)
	}
	query := ""
	switch entry.Op {
	case "PUT":
		fields, values = append(fields, "id"), append(values, entry.ID)
		query = "INSERT INTO " + relation + "(" + strings.Join(fields, ",") + ") VALUES (" +
			strings.TrimSuffix(strings.Repeat("?,", len(fields)), ",") + ")"
	case "PATCH":
		if len(fields) == 0 {
			query = "UPDATE " + relation + " SET id=id WHERE id=?"
		} else {
			query = "UPDATE " + relation + " SET " + strings.Join(fields, "=?,") + "=? WHERE id=?"
		}
		values = append(values, entry.ID)
	case "DELETE":
		if len(columns) != 0 {
			return errors.New("DELETE does not accept data")
		}
		if metadata {
			query = "UPDATE " + relation + " SET _deleted=TRUE,_metadata=? WHERE id=?"
		} else {
			query = "DELETE FROM " + relation + " WHERE id=?"
		}
		values = append(values, entry.ID)
	default:
		return errors.New("unknown CRUD operation")
	}
	_, err := tx.ExecContext(ctx, query, values...)
	return err
}

// Statement is a parameterized statement in a local SQLite transaction.
type Statement struct {
	SQL  string `json:"sql"`
	Args []any  `json:"args"`
}

func (s *Statement) UnmarshalJSON(raw []byte) error {
	type statement Statement
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode((*statement)(s)); err != nil {
		return err
	}
	for i, arg := range s.Args {
		if number, ok := arg.(json.Number); ok {
			if integer, err := number.Int64(); err == nil {
				s.Args[i] = integer
			} else if real, err := number.Float64(); err == nil {
				s.Args[i] = real
			} else {
				return err
			}
		}
	}
	return nil
}

// WriteSQL groups SQL changes and their captured CRUD in one transaction.
func (d *DB) WriteSQL(ctx context.Context, statements []Statement) (int64, error) {
	return d.writeTransaction(ctx, func(tx *sql.Tx) error {
		for _, statement := range statements {
			if _, err := tx.ExecContext(ctx, statement.SQL, statement.Args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// QuerySQL executes one SQL statement and returns its rows, capturing writes
// from statements that return rows in the same way as WriteSQL.
func (d *DB) QuerySQL(ctx context.Context, input Statement) ([]map[string]any, error) {
	var rows []map[string]any
	_, err := d.writeTransaction(ctx, func(tx *sql.Tx) error {
		statement, err := tx.PrepareContext(ctx, input.SQL)
		if err != nil {
			return err
		}
		defer statement.Close()
		rows, err = selectRows(func() (*sql.Rows, error) {
			return statement.QueryContext(ctx, input.Args...)
		})
		return err
	})
	return rows, err
}

func (d *DB) writeTransaction(ctx context.Context, write func(*sql.Tx) error) (int64, error) {
	conn, err := d.sql.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var sequence int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name='pebble_sync_transactions'),0)+1").Scan(&sequence); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE pebble_sync_state SET capture_tx=?", sequence); err != nil {
		return 0, err
	}
	if err := executeStatements(conn, tx, write); err != nil {
		return 0, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM pebble_sync_crud WHERE tx_id=?", sequence).Scan(&count); err != nil {
		return 0, err
	}
	if count == 0 {
		sequence = 0
	} else {
		var client string
		if err := tx.QueryRowContext(ctx, "SELECT client_id FROM pebble_sync_identity").Scan(&client); err != nil {
			return 0, err
		}
		upload, err := loadUpload(ctx, tx, client, sequence)
		if err != nil {
			return 0, err
		}
		if err := upload.ValidateSize(); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO pebble_sync_transactions(id) VALUES(?)", sequence); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE pebble_sync_state SET capture_tx=0"); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if count != 0 {
		d.notifyCRUD()
	}
	return sequence, nil
}

func executeStatements(conn *sql.Conn, tx *sql.Tx, write func(*sql.Tx) error) (err error) {
	setRunning := func(running bool) error {
		return conn.Raw(func(raw any) error {
			raw.(*sqliteConnection).executingStatements = running
			return nil
		})
	}
	if err := setRunning(true); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, setRunning(false)) }()
	return write(tx)
}

func writeEntry(ctx context.Context, tx *sql.Tx, entry syncproto.Entry) error {
	if !tablePattern.MatchString(entry.Table) || entry.ID == "" || len(entry.ID) > 255 {
		return errors.New("invalid local table or record ID")
	}
	if entry.Op == "DELETE" && len(entry.Data) != 0 {
		return errors.New("DELETE does not accept data")
	}
	if _, ok := entry.Data["id"]; ok {
		return errors.New("id cannot be patched")
	}
	data := entry.Data
	if data == nil {
		data = map[string]json.RawMessage{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	switch entry.Op {
	case "PUT":
		_, err = tx.ExecContext(ctx, "INSERT INTO pebble_sync_data(object_type,id,data,kind) VALUES (?,?,?,'PUT')", entry.Table, entry.ID, string(raw))
	case "PATCH", "DELETE":
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pebble_sync_rows WHERE object_type=? AND id=?)", entry.Table, entry.ID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("record %s/%s does not exist locally", entry.Table, entry.ID)
		}
		if entry.Op == "PATCH" {
			_, err = tx.ExecContext(ctx, "UPDATE pebble_sync_data SET data=? WHERE object_type=? AND id=?", string(raw), entry.Table, entry.ID)
		} else {
			_, err = tx.ExecContext(ctx, "DELETE FROM pebble_sync_data WHERE object_type=? AND id=?", entry.Table, entry.ID)
		}
	default:
		return errors.New("unknown CRUD operation")
	}
	return err
}

func (d *DB) Rows(ctx context.Context, table, bucket string) ([]map[string]json.RawMessage, error) {
	return d.rows(ctx, table, bucket, nil)
}

func (d *DB) StreamRows(ctx context.Context, table string, index int64) ([]map[string]json.RawMessage, error) {
	return d.rows(ctx, table, "", &index)
}

func (d *DB) ResetStreamBindings(ctx context.Context) error {
	_, err := d.sql.ExecContext(ctx, "DELETE FROM pebble_sync_stream_buckets WHERE subscription NOT IN (SELECT id FROM pebble_sync_stream_subscriptions WHERE ttl IS NOT NULL OR active)")
	return err
}

func (d *DB) rows(ctx context.Context, table, bucket string, index *int64) ([]map[string]json.RawMessage, error) {
	query := "SELECT id,data FROM pebble_sync_rows WHERE object_type=? ORDER BY id"
	args := []any{table}
	if bucket != "" {
		query = `SELECT r.id,r.data FROM pebble_sync_rows r WHERE r.object_type=? AND EXISTS(
			SELECT 1 FROM pebble_sync_visible_buckets b WHERE b.bucket=? AND b.object_type=r.object_type AND b.id=r.id) ORDER BY r.id`
		args = append(args, bucket)
	}
	if index != nil {
		query = `SELECT r.id,r.data FROM pebble_sync_rows r WHERE r.object_type=? AND EXISTS(
			SELECT 1 FROM pebble_sync_visible_buckets b JOIN pebble_sync_stream_buckets s ON s.bucket=b.bucket
			WHERE s.subscription=? AND b.object_type=r.object_type AND b.id=r.id) ORDER BY r.id`
		args = append(args, *index)
	}
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []map[string]json.RawMessage{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var data map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			return nil, err
		}
		encoded, _ := json.Marshal(id)
		data["id"] = encoded
		result = append(result, data)
	}
	return result, rows.Err()
}

type Status struct {
	Connected                  bool              `json:"connected"`
	Connecting                 bool              `json:"connecting"`
	Downloading                *DownloadProgress `json:"downloading"`
	Queued                     int64             `json:"queued"`
	Target                     int64             `json:"target"`
	Applied                    int64             `json:"applied"`
	CheckpointRows             CheckpointRows    `json:"checkpoint_rows"`
	AppliedCheckpointRequestID *int64            `json:"confirmed_write_request,omitempty"`
	LastOp                     int64             `json:"last_op"`
	Failed                     int64             `json:"failed"`
	SubscriptionErrors         map[int64]string  `json:"subscription_errors,omitempty"`
	PriorityStatus             []PriorityStatus  `json:"priority_status"`
	Streams                    []StreamStatus    `json:"streams"`
}

type PriorityStatus struct {
	Priority    int   `json:"priority"`
	PublishedAt int64 `json:"published_at"`
}

func (d *DB) Status(ctx context.Context) (s Status, err error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return s, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(DISTINCT tx_id) FROM pebble_sync_crud),target,applied,last_op,
		(SELECT COUNT(*) FROM pebble_sync_failed) FROM pebble_sync_state`).Scan(&s.Queued, &s.Target, &s.Applied, &s.LastOp, &s.Failed)
	if err != nil {
		return s, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT priority,last_synced_at FROM pebble_sync_sync_state ORDER BY priority")
	if err != nil {
		return s, err
	}
	defer rows.Close()
	s.PriorityStatus = []PriorityStatus{}
	for rows.Next() {
		var status PriorityStatus
		if err := rows.Scan(&status.Priority, &status.PublishedAt); err != nil {
			return s, err
		}
		s.PriorityStatus = append(s.PriorityStatus, status)
	}
	if err := rows.Err(); err != nil {
		return s, err
	}
	s.Streams, err = readStreamStatus(ctx, tx)
	if err != nil {
		return s, err
	}
	d.download.status(&s)
	return s, nil
}

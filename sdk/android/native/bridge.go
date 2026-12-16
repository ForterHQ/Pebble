// Package android binds the shared Pebble sync client for the Kotlin SDK.
package android

import (
	"context"
	"encoding/json"
	"sync"

	"pebble/server/sync/client/mobile"
	local "pebble/server/sync/client/sync"
	syncproto "pebble/server/sync/protocol"
)

// Wake receives notifications without inspecting or calling back into the client.
type Wake interface {
	Signal(dataChanged bool)
}

type Client struct {
	core          *mobile.Client
	wake          Wake
	mu            sync.Mutex
	applied       json.RawMessage
	updates       int64
	warnings      int64
	uploading     bool
	uploadError   syncError
	downloadError syncError
}

type syncError struct {
	Status    int    `json:"status"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

func Open(path, identity, base, environment string, wake Wake) (*Client, error) {
	core, err := mobile.Open(path, identity, base, environment)
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	_, err = core.Database().WriteSQL(ctx, []local.Statement{{SQL: `CREATE TABLE IF NOT EXISTS pebble_sync_sync_settings (
		id INTEGER PRIMARY KEY CHECK (id = 1), enabled INTEGER NOT NULL CHECK (enabled IN (0,1))
	)`}})
	if err != nil {
		core.Close()
		return nil, err
	}
	return &Client{core: core, wake: wake}, nil
}

func (c *Client) Close() error { return c.core.Close() }
func (c *Client) Start(options string, generation int64) error {
	c.Stop()
	return c.core.Start([]byte(options), listener{c}, uint64(generation))
}
func (c *Client) Stop() {
	c.core.Stop()
	c.mu.Lock()
	c.applied, c.uploadError, c.downloadError = nil, syncError{}, syncError{}
	c.uploading = false
	c.mu.Unlock()
}
func (c *Client) Credentials(access, keyID, key string) error {
	// Clear stale 401s before the credential change wakes the transport.
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.core.SetCredentials(access, keyID, key); err != nil {
		return err
	}
	if c.uploadError.Status == 401 {
		c.uploadError = syncError{}
	}
	if c.downloadError.Status == 401 {
		c.downloadError = syncError{}
	}
	return nil
}
func (c *Client) UpdateSubscriptions(ids string) (bool, error) {
	var values []int64
	if err := json.Unmarshal([]byte(ids), &values); err != nil {
		return false, err
	}
	return c.core.UpdateActiveSubscriptions(values), nil
}
func (c *Client) Subscribe(selection string) (int64, error) {
	return c.core.Subscribe([]byte(selection))
}
func (c *Client) Unsubscribe(id int64) error        { return c.core.Unsubscribe(id) }
func (c *Client) ReplaceSchema(schema string) error { return c.core.ReplaceSchema([]byte(schema)) }
func (c *Client) ReplaceRawTables(tables string) error {
	return c.core.ReplaceRawTables([]byte(tables))
}
func (c *Client) CreateRawTableCRUDTriggers(table string) error {
	return c.core.CreateRawTableCRUDTriggers(table)
}
func (c *Client) Clear(clearLocal, soft, discardPending bool) error {
	return c.core.Clear(clearLocal, soft, discardPending)
}
func (c *Client) TriggerResync(clearProgress, redownload bool) error {
	return c.core.TriggerResync(clearProgress, redownload)
}
func (c *Client) RequestCheckpoint(generation int64) (string, error) {
	result, err := c.core.RequestCheckpoint(uint64(generation))
	return string(result), err
}
func (c *Client) WakeUpload() { c.core.NotifyLocalWrite() }
func NewID() (string, error)  { return mobile.NewID() }
func (c *Client) Rows(table string) (string, error) {
	raw, err := c.core.Rows(table)
	return string(raw), err
}
func (c *Client) StreamRows(table string, id int64) (string, error) {
	raw, err := c.core.StreamRows(table, id)
	return string(raw), err
}
func (c *Client) Failures() (string, error) {
	raw, err := c.core.Failures()
	return string(raw), err
}
func (c *Client) Read(queries string, observe bool) (string, error) {
	var inputs []local.Statement
	if err := json.Unmarshal([]byte(queries), &inputs); err != nil {
		return "", err
	}
	value, err := c.core.Database().ReadSnapshot(context.Background(), inputs, observe)
	return encode(value, err)
}
func (c *Client) Query(query string) (string, error) {
	var input local.Statement
	if err := json.Unmarshal([]byte(query), &input); err != nil {
		return "", err
	}
	ctx := context.Background()
	db := c.core.Database()
	readOnly, err := db.IsReadOnly(ctx, input.SQL)
	if err != nil {
		return "", err
	}
	if readOnly {
		// SELECTs use the read path so they never allocate CRUD transactions.
		result, err := db.ReadSnapshot(ctx, []local.Statement{input}, false)
		if err != nil {
			return "", err
		}
		return encode(map[string]any{"rows": result.Rows[0], "wrote": false}, nil)
	}
	value, err := db.QuerySQL(ctx, input)
	return encode(map[string]any{"rows": value, "wrote": true}, err)
}
func (c *Client) Write(statements string) (int64, error) {
	var input []local.Statement
	if err := json.Unmarshal([]byte(statements), &input); err != nil {
		return 0, err
	}
	return c.core.Database().WriteSQL(context.Background(), input)
}
func (c *Client) Mutate(payload string) (int64, error) {
	var entry syncproto.Entry
	if err := json.Unmarshal([]byte(payload), &entry); err != nil {
		return 0, err
	}
	return c.core.Mutate(entry)
}
func (c *Client) TrackApplicationTables() error {
	return c.core.Database().TrackApplicationTables(context.Background())
}
func (c *Client) ObservationVersion() (string, error) {
	return encode(c.core.Database().ObservationVersion(context.Background()))
}
func (c *Client) SyncEnabled() (bool, error) {
	result, err := c.core.Database().ReadSnapshot(context.Background(), []local.Statement{{SQL: "SELECT enabled FROM pebble_sync_sync_settings WHERE id=1"}}, false)
	if err != nil || len(result.Rows[0]) == 0 {
		return false, err
	}
	return result.Rows[0][0]["enabled"] == int64(1), nil
}
func (c *Client) SetSyncEnabled(value bool) error {
	_, err := c.core.Database().WriteSQL(context.Background(), []local.Statement{{
		SQL:  "INSERT INTO pebble_sync_sync_settings VALUES (1,?) ON CONFLICT(id) DO UPDATE SET enabled=excluded.enabled WHERE enabled<>excluded.enabled",
		Args: []any{value},
	}})
	return err
}
func (c *Client) Status() (string, error) {
	c.mu.Lock()
	snapshot := map[string]any{"applied": c.applied, "updates": c.updates, "credential_warnings": c.warnings,
		"uploading": c.uploading, "upload_error": c.uploadError, "download_error": c.downloadError}
	c.mu.Unlock()
	raw, err := c.core.Status()
	snapshot["store"] = json.RawMessage(raw)
	return encode(snapshot, err)
}

func encode(value any, err error) (string, error) {
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(value)
	return string(raw), err
}

type listener struct{ c *Client }

func (l listener) signal(data bool) {
	if l.c.wake != nil {
		l.c.wake.Signal(data)
	}
}
func (l listener) OnDataChanged()   { l.signal(true) }
func (l listener) OnStatusChanged() { l.signal(false) }
func (l listener) OnApplied(value []byte) {
	l.c.mu.Lock()
	l.c.applied, l.c.downloadError = value, syncError{}
	l.c.updates++
	l.c.mu.Unlock()
	l.signal(false)
}
func (l listener) OnCredentialsExpiring() {
	l.c.mu.Lock()
	l.c.warnings++
	l.c.mu.Unlock()
	l.signal(false)
}
func (l listener) OnUploadChanged(uploading bool) {
	l.c.mu.Lock()
	l.c.uploading = uploading
	l.c.mu.Unlock()
	l.signal(false)
}
func (l listener) OnSyncError(direction mobile.SyncDirection, status int, message string, retryable bool) {
	l.c.mu.Lock()
	current := &l.c.downloadError
	if direction == mobile.Upload {
		current = &l.c.uploadError
	}
	value := syncError{status, message, retryable}
	changed := *current != value
	*current = value
	l.c.mu.Unlock()
	if changed {
		l.signal(false)
	}
}

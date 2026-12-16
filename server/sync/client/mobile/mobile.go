// Package mobile manages sync connections for the mobile SDKs.
package mobile

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	signing "pebble/server/auth/signature/request"
	local "pebble/server/sync/client/sync"
	"pebble/server/sync/protocol"
)

type Client struct {
	db          *local.DB
	transport   transport
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	streams     *activeSubscriptions
	ctx         context.Context
	generation  uint64
	checkpoints sync.WaitGroup
}

type activeSubscriptions struct {
	mu      sync.Mutex
	ids     []int64
	changes chan []int64
}

func (s *activeSubscriptions) snapshot() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.changes:
	default:
	}
	return s.ids
}

func (c *Client) UpdateActiveSubscriptions(ids []int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.streams == nil {
		return false
	}
	s := c.streams
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids = slices.Clone(ids)
	select {
	case <-s.changes:
	default:
	}
	s.changes <- s.ids
	return true
}

type transport struct {
	mu                 sync.RWMutex
	base               *url.URL
	environment        string
	access             string
	keyID              string
	key                []byte
	http               *http.Client
	credentialsChanged chan struct{}
	cancelReceive      context.CancelFunc
}

func Open(path, identity, base, environment string) (*Client, error) {
	address, err := url.Parse(base)
	if err != nil || address.Host == "" || address.User != nil || (address.Scheme != "https" && address.Scheme != "http") {
		return nil, errors.New("invalid sync server URL")
	}
	db, err := local.Open(path, identity)
	if err != nil {
		return nil, err
	}
	return &Client{db: db, transport: transport{
		base: address, environment: environment, credentialsChanged: make(chan struct{}),
		http: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}}, nil
}

func (c *Client) SetCredentials(access, keyID, encodedKey string) error {
	key, err := base64.RawURLEncoding.DecodeString(encodedKey)
	if err != nil || len(key) != 32 || access == "" || keyID == "" {
		return errors.New("invalid sync credentials")
	}
	c.transport.mu.Lock()
	defer c.transport.mu.Unlock()
	if c.transport.access == access && c.transport.keyID == keyID && bytes.Equal(c.transport.key, key) {
		return nil
	}
	c.transport.access, c.transport.keyID, c.transport.key = access, keyID, key
	close(c.transport.credentialsChanged)
	c.transport.credentialsChanged = make(chan struct{})
	if c.transport.cancelReceive != nil {
		c.transport.cancelReceive()
		c.transport.cancelReceive = nil
	}
	return nil
}

func (t *transport) beginReceive(ctx context.Context) (context.Context, context.CancelFunc, <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	attempt, cancel := context.WithCancel(ctx)
	t.cancelReceive = cancel
	return attempt, cancel, t.credentialsChanged
}

func (t *transport) credentialChanges() <-chan struct{} {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.credentialsChanged
}

func (t *transport) Do(ctx context.Context, path string, body any) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	address := *t.base
	address.Path = strings.TrimRight(address.Path, "/") + path
	address.RawPath = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address.String(), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Sync-Environment", t.environment)
	req.Header.Set("Accept", syncproto.NDJSONContentType)
	if path == "/sync/stream" {
		req.Header.Set("Accept-Encoding", "zstd, gzip")
	}
	t.mu.RLock()
	access, keyID, key := t.access, t.keyID, t.key
	t.mu.RUnlock()
	if access == "" {
		return nil, errors.New("sync credentials unavailable")
	}
	req.Header.Set("Authorization", "Bearer "+access)
	if err := signing.Sign(req, keyID, key, time.Now()); err != nil {
		return nil, err
	}
	return t.http.Do(req)
}

func (c *Client) ReplaceSchema(data []byte) error {
	var schema local.Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		return err
	}
	return c.db.ReplaceSchema(context.Background(), schema)
}

func (c *Client) ReplaceRawTables(data []byte) error {
	var tables []local.RawTable
	if err := json.Unmarshal(data, &tables); err != nil {
		return err
	}
	return c.db.ReplaceRawTables(context.Background(), tables)
}

func (c *Client) CreateRawTableCRUDTriggers(table string) error {
	return c.db.CreateRawTableCRUDTriggers(context.Background(), table)
}

func (c *Client) NotifyLocalWrite() { c.db.NotifyLocalWrite() }

func (c *Client) Rows(table string) ([]byte, error) {
	return c.RowsInBucket(table, "")
}

func (c *Client) RowsInBucket(table, bucket string) ([]byte, error) {
	rows, err := c.db.Rows(context.Background(), table, bucket)
	if err != nil {
		return nil, err
	}
	return json.Marshal(rows)
}

func (c *Client) StreamRows(table string, index int64) ([]byte, error) {
	rows, err := c.db.StreamRows(context.Background(), table, index)
	if err != nil {
		return nil, err
	}
	return json.Marshal(rows)
}

func (c *Client) Status() ([]byte, error) {
	status, err := c.db.Status(context.Background())
	if err != nil {
		return nil, err
	}
	return json.Marshal(status)
}

func (c *Client) Failures() ([]byte, error) {
	failures, err := c.db.Failures(context.Background())
	if err != nil {
		return nil, err
	}
	return json.Marshal(failures)
}

func (c *Client) ClearCache() error { return c.db.ClearCache(context.Background()) }

func (c *Client) Clear(clearLocal, soft, discardPending bool) error {
	return c.db.Clear(context.Background(), local.ClearOptions{Local: clearLocal, Soft: soft, DiscardPending: discardPending})
}

func (c *Client) TriggerResync(clearProgress, redownload bool) error {
	if redownload {
		return c.db.Redownload(context.Background())
	}
	return c.db.TriggerResync(context.Background(), clearProgress)
}

func (c *Client) RequestCheckpoint(generation uint64) ([]byte, error) {
	c.mu.Lock()
	if c.ctx == nil || c.generation != generation {
		c.mu.Unlock()
		return nil, context.Canceled
	}
	ctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
	c.checkpoints.Add(1)
	c.mu.Unlock()
	defer cancel()
	defer c.checkpoints.Done()
	id, err := c.db.RequestCheckpoint(ctx, &c.transport)
	if err != nil {
		return nil, err
	}
	return json.Marshal(id)
}

func (c *Client) Subscribe(data []byte) (int64, error) {
	var request struct {
		syncproto.Subscription
		TTL *int64 `json:"ttl"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return 0, err
	}
	return c.db.Subscribe(context.Background(), request.Subscription, request.TTL)
}

func (c *Client) Unsubscribe(id int64) error {
	return c.db.Unsubscribe(context.Background(), id)
}

type Listener interface {
	OnApplied(status []byte)
	OnDataChanged()
	OnSyncError(direction SyncDirection, status int, message string, retryable bool)
	OnCredentialsExpiring()
	OnStatusChanged()
	OnUploadChanged(uploading bool)
}

type SyncDirection int

const (
	Download SyncDirection = iota
	Upload
)

func (c *Client) Start(data []byte, listener Listener, generation uint64) error {
	var requested local.SyncOptions
	if err := json.Unmarshal(data, &requested); err != nil {
		return err
	}
	var onUploadChanged func(bool)
	if listener != nil {
		requested.OnCredentialsExpiring = listener.OnCredentialsExpiring
		requested.OnDataChanged = listener.OnDataChanged
		requested.OnStatusChanged = listener.OnStatusChanged
		requested.OnConnected = func() { report(listener, Download, nil) }
		onUploadChanged = listener.OnUploadChanged
	}
	c.Stop()
	if err := c.db.ResetStreamBindings(context.Background()); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	streams := &activeSubscriptions{ids: requested.ActiveSubscriptions, changes: make(chan []int64, 1)}
	requested.SubscriptionChanges = streams.changes
	c.mu.Lock()
	c.cancel, c.done, c.streams = cancel, done, streams
	c.ctx, c.generation = ctx, generation
	c.mu.Unlock()
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				requested, err := c.db.PendingCheckpointRequestID(ctx)
				if err != nil {
					if ctx.Err() == nil {
						report(listener, Download, err)
					}
					waitFor(ctx, 10*time.Second, c.db.CheckpointChanges())
					continue
				}
				if requested <= 0 {
					select {
					case <-ctx.Done():
					case <-c.db.CheckpointChanges():
					}
					continue
				}
				if !waitFor(ctx, 10*time.Second, c.db.CheckpointChanges()) {
					continue
				}
				attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
				err = c.db.RetryCheckpoint(attempt, &c.transport, requested)
				cancel()
				if err != nil && ctx.Err() == nil {
					// A failed reaffirmation does not invalidate the active stream.
					if status, _, _ := classifySyncError(err); status == http.StatusUnauthorized {
						report(listener, Download, err)
					}
					wait(ctx, 10*time.Second)
				}
			}
		}()
		go func() {
			defer wg.Done()
			failures := 0
			for ctx.Err() == nil {
				start := time.Now()
				changed := c.transport.credentialChanges()
				select {
				case <-c.db.CRUDChanges():
				default:
				}
				uploadCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				err := c.db.UploadWithStatus(uploadCtx, &c.transport, onUploadChanged)
				cancel()
				if err != nil {
					if ctx.Err() == nil {
						report(listener, Upload, err)
					}
					waitForRetry(ctx, err, failures, changed, nil)
					failures++
					continue
				}
				failures = 0
				report(listener, Upload, nil)
				waitFor(ctx, time.Until(start.Add(time.Second)), changed)
				select {
				case <-ctx.Done():
				case <-changed:
				case <-c.db.CRUDChanges():
				}
			}
		}()
		go func() {
			defer wg.Done()
			failures := 0
			for ctx.Err() == nil {
				requested.ActiveSubscriptions = streams.snapshot()
				attempt, cancel, changed := c.transport.beginReceive(ctx)
				err := c.db.Receive(attempt, &c.transport, requested, func(status local.Status) bool {
					failures = 0
					if listener != nil {
						raw, _ := json.Marshal(status)
						listener.OnApplied(raw)
					}
					return false
				})
				cancel()
				select {
				case <-changed:
					failures = 0
					continue
				default:
				}
				if errors.Is(err, local.ErrSubscriptionsChanged) {
					failures = 0
					continue
				}
				if err != nil && ctx.Err() == nil {
					report(listener, Download, err)
				}
				waitForRetry(ctx, err, failures, changed, streams.changes)
				failures++
			}
		}()
		wg.Wait()
	}()
	return nil
}

func wait(ctx context.Context, delay time.Duration) {
	waitFor(ctx, delay, nil)
}

func waitFor(ctx context.Context, delay time.Duration, changed <-chan struct{}) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-changed:
	case <-timer.C:
		return true
	}
	return false
}

func waitForRetry(ctx context.Context, err error, failures int, credentials <-chan struct{}, subscriptions <-chan []int64) {
	var timer *time.Timer
	var retry <-chan time.Time
	status, _, retryable := classifySyncError(err)
	// A rejected HTTP request needs changed credentials, subscriptions or an
	// explicit restart. Retrying an identical malformed request cannot fix it.
	if status == 0 || retryable {
		delay := time.Second << min(failures, 6)
		delay = delay/2 + time.Duration(rand.Int64N(int64(delay/2)))
		var response *local.HTTPError
		if errors.As(err, &response) {
			delay = max(delay, response.RetryAfter)
		}
		timer = time.NewTimer(delay)
		defer timer.Stop()
		retry = timer.C
	}
	select {
	case <-ctx.Done():
	case <-credentials:
	case <-subscriptions:
	case <-retry:
	}
}

func report(listener Listener, direction SyncDirection, err error) {
	if listener != nil {
		status, message, retryable := classifySyncError(err)
		listener.OnSyncError(direction, status, message, retryable)
	}
}

func classifySyncError(err error) (status int, message string, retryable bool) {
	if err == nil {
		return 0, "", false
	}
	var httpErr *local.HTTPError
	if errors.As(err, &httpErr) {
		status = httpErr.Status
		return status, err.Error(), status == 408 || status == 429 || (status >= 500 && status < 600)
	}
	var requestErr *url.Error
	var networkErr net.Error
	retryable = errors.As(err, &requestErr) || errors.As(err, &networkErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, local.ErrCheckpointChecksum)
	return 0, err.Error(), retryable
}

func (c *Client) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
		<-c.done
		c.checkpoints.Wait()
		c.cancel, c.done, c.streams = nil, nil, nil
		c.ctx = nil
	}
}

func (c *Client) Close() error {
	c.Stop()
	return c.db.Close()
}

func NewID() (string, error) { return local.NewID() }

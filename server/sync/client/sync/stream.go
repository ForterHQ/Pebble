package sync

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"pebble/server/sync/protocol"
)

type Transport interface {
	Do(context.Context, string, any) (*http.Response, error)
}

type HTTPError struct {
	Status     int
	Body       string
	RetryAfter time.Duration
}

var ErrSubscriptionsChanged = errors.New("local stream subscription expired")
var ErrCheckpointChecksum = errors.New("checkpoint checksum mismatch")

func (e *HTTPError) Error() string { return fmt.Sprintf("sync HTTP %d: %s", e.Status, e.Body) }

func responseError(response *http.Response) *HTTPError {
	body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	var delay time.Duration
	header := response.Header.Get("Retry-After")
	if seconds, err := strconv.ParseInt(header, 10, 32); err == nil && seconds > 0 {
		delay = time.Duration(seconds) * time.Second
	} else if date, err := http.ParseTime(header); err == nil {
		delay = max(0, time.Until(date))
	}
	return &HTTPError{Status: response.StatusCode, Body: string(body), RetryAfter: delay}
}

func (d *DB) ClientID(ctx context.Context) (id string, err error) {
	err = d.sql.QueryRowContext(ctx, "SELECT client_id FROM pebble_sync_identity").Scan(&id)
	return
}

type SyncOptions struct {
	Streams               syncproto.Streams          `json:"streams"`
	Parameters            map[string]json.RawMessage `json:"parameters,omitempty"`
	AppMetadata           map[string]string          `json:"app_metadata,omitempty"`
	ActiveSubscriptions   []int64                    `json:"active_subscriptions,omitempty"`
	OnCredentialsExpiring func()                     `json:"-"`
	OnDataChanged         func()                     `json:"-"`
	OnStatusChanged       func()                     `json:"-"`
	OnConnected           func()                     `json:"-"`
	SubscriptionChanges   <-chan []int64             `json:"-"`
	subscriptionIDs       []int64
}

// Receive resumes from the local bucket oplog. onApplied returns true to end
// the current connection after publishing a complete checkpoint.
func (d *DB) Receive(ctx context.Context, transport Transport, options SyncOptions, onApplied func(Status) bool) error {
	d.synchronize.Lock()
	defer d.synchronize.Unlock()
	if options.ActiveSubscriptions != nil {
		subs, ids, _, err := d.SubscriptionRequest(ctx, options.ActiveSubscriptions)
		if err != nil {
			return err
		}
		options.Streams.Subscriptions, options.subscriptionIDs = subs, ids
	}
	id, err := d.ClientID(ctx)
	if err != nil {
		return err
	}
	request := syncproto.Request{ClientID: id, Streams: options.Streams, Parameters: options.Parameters, AppMetadata: options.AppMetadata, Buckets: []syncproto.Offset{}}
	rows, err := d.sql.QueryContext(ctx, "SELECT name,last_op FROM pebble_sync_buckets ORDER BY name")
	if err != nil {
		return err
	}
	for rows.Next() {
		var offset syncproto.Offset
		if err := rows.Scan(&offset.Bucket, &offset.After); err != nil {
			rows.Close()
			return err
		}
		request.Buckets = append(request.Buckets, offset)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	statusChanged := options.OnStatusChanged
	if statusChanged == nil {
		statusChanged = func() {}
	}
	d.download.connection(false, true)
	statusChanged()
	defer func() {
		d.download.connection(false, false)
		statusChanged()
	}()
	seedCtx, cancelSeed := context.WithCancel(ctx)
	seedResult := make(chan error, 1)
	seedDone := make(chan struct{})
	defer func() {
		cancelSeed()
		<-seedDone
	}()
	go func() {
		defer close(seedDone)
		d.checkpoint.Lock()
		defer d.checkpoint.Unlock()
		seedResult <- d.seedCheckpoint(seedCtx, transport, id, true)
	}()
	response, err := transport.Do(ctx, "/sync/stream", request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return responseError(response)
	}
	d.download.connection(true, false)
	statusChanged()
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	body, err := decodeStreamBody(response)
	if err != nil {
		return err
	}
	lines := readLines(readCtx, body, contentType == syncproto.BSONContentType)
	defer func() {
		// Cancel delivery and unblock reads before releasing the decoder.
		cancel()
		_ = response.Body.Close()
		for range lines {
		}
		if body != response.Body {
			_ = body.Close()
		}
	}()
	var target *syncproto.Checkpoint
	trackedBuckets := make(map[string]bool, len(request.Buckets))
	for _, offset := range request.Buckets {
		trackedBuckets[offset.Bucket] = true
	}
	var pendingComplete bool
	var receivedLine bool
	updateSubscriptions := func(active []int64) error {
		subs, _, _, err := d.SubscriptionRequest(ctx, active)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(subs, options.Streams.Subscriptions, sameSubscription) {
			return ErrSubscriptionsChanged
		}
		options.ActiveSubscriptions = active
		return nil
	}
	publishComplete := func() (bool, error) {
		applied, err := d.publishCheckpoint(ctx, *target, nil, options.subscriptionIDs, options.OnDataChanged)
		if err != nil || !applied {
			return false, err
		}
		pendingComplete = false
		d.download.complete(target.Write)
		d.notifyCheckpoint()
		if onApplied == nil {
			return false, nil
		}
		status, err := d.Status(ctx)
		if err != nil {
			return false, err
		}
		described := make(map[string]bool, len(target.Streams))
		markError := func(index int, message string) {
			if status.SubscriptionErrors == nil {
				status.SubscriptionErrors = make(map[int64]string)
			}
			status.SubscriptionErrors[subscriptionID(options.subscriptionIDs, index)] = message
		}
		for _, stream := range target.Streams {
			described[stream.Name] = true
			for _, issue := range stream.Errors {
				if index := issue.Subscription; index != nil && *index >= 0 && *index < len(options.Streams.Subscriptions) {
					markError(*index, issue.Message)
				}
			}
		}
		for i, sub := range options.Streams.Subscriptions {
			if !described[sub.Stream] {
				markError(i, "Unknown sync stream")
			}
		}
		return onApplied(status), nil
	}
	for {
		var line syncproto.Line
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-seedResult:
			if err != nil {
				return err
			}
			seedResult = nil
			continue
		case active, ok := <-options.SubscriptionChanges:
			if !ok {
				options.SubscriptionChanges = nil
			} else if err := updateSubscriptions(active); err != nil {
				return err
			}
			continue
		case <-d.uploaded:
			if pendingComplete {
				var writeTarget int64
				if err := d.sql.QueryRowContext(ctx, "SELECT target FROM pebble_sync_state").Scan(&writeTarget); err != nil {
					return err
				}
				// An upload with a newer barrier must wait for a new checkpoint.
				if writeTarget != 0 && (writeTarget == -1 || target.Write == nil || *target.Write < writeTarget) {
					continue
				}
				done, err := publishComplete()
				if err != nil || done {
					return err
				}
			}
			continue
		case next, ok := <-lines:
			if !ok {
				return io.EOF
			}
			if next.err != nil {
				return next.err
			}
			if !receivedLine {
				receivedLine = true
				if options.OnConnected != nil {
					options.OnConnected()
				}
				d.notifyCRUD()
			}
			line = next.line
		}
		switch {
		case line.Checkpoint != nil:
			target = line.Checkpoint
			target.Buckets = applyDiff(nil, &syncproto.Diff{Updated: target.Buckets})
			pendingComplete = false
			next := make(map[string]bool, len(target.Buckets))
			for _, bucket := range target.Buckets {
				next[bucket.Name] = true
			}
			var removed []string
			for name := range trackedBuckets {
				if !next[name] {
					removed = append(removed, name)
				}
			}
			if err := d.deleteBuckets(ctx, removed); err != nil {
				return err
			}
			trackedBuckets = next
			if err := d.resolveSubscriptions(ctx, *target, options.subscriptionIDs); err != nil {
				return err
			}
			if err := d.trackCheckpointProgress(ctx, target.Buckets); err != nil {
				return err
			}
			statusChanged()
		case line.Diff != nil:
			if target == nil {
				return errors.New("received a delta without a snapshot")
			}
			pendingComplete = false
			target.Target = line.Diff.Target
			target.Buckets = applyDiff(target.Buckets, line.Diff)
			for _, name := range line.Diff.Removed {
				delete(trackedBuckets, name)
			}
			for _, bucket := range line.Diff.Updated {
				trackedBuckets[bucket.Name] = true
			}
			if err := d.deleteBuckets(ctx, line.Diff.Removed); err != nil {
				return err
			}
			if err := d.resolveSubscriptions(ctx, *target, options.subscriptionIDs); err != nil {
				return err
			}
			if err := d.trackCheckpointProgress(ctx, target.Buckets); err != nil {
				return err
			}
			statusChanged()
		case line.Data != nil:
			if err := d.acceptPage(ctx, line.Data); err != nil {
				return err
			}
			d.download.page(line.Data)
			statusChanged()
		case line.Expires != nil:
			if *line.Expires > 30 && options.ActiveSubscriptions != nil {
				if err := updateSubscriptions(options.ActiveSubscriptions); err != nil {
					return err
				}
			} else if err := d.refreshSubscriptionTTL(ctx, options.ActiveSubscriptions); err != nil {
				return err
			}
			switch {
			case *line.Expires <= 0:
				return &HTTPError{Status: http.StatusUnauthorized, Body: "stream credentials expired"}
			case *line.Expires <= 30:
				if options.OnCredentialsExpiring != nil {
					options.OnCredentialsExpiring()
				}
			}
		case line.Partial != nil:
			if target == nil || line.Partial.LastOp != target.LastOp {
				return errors.New("priority publication has no matching sync revision")
			}
			applied, err := d.publishCheckpoint(ctx, *target, &line.Partial.Priority, options.subscriptionIDs, options.OnDataChanged)
			if err != nil {
				return err
			}
			if applied {
				pendingComplete = false
			}
			statusChanged()
		case line.Complete != nil:
			if target == nil || line.Complete.LastOp != target.LastOp {
				return errors.New("publication has no matching sync revision")
			}
			pendingComplete = true
			done, err := publishComplete()
			if err != nil || done {
				return err
			}
		}
	}
}

func sameSubscription(a, b syncproto.Subscription) bool {
	return a.Stream == b.Stream && (a.Parameters == nil) == (b.Parameters == nil) &&
		(a.Priority == nil && b.Priority == nil || a.Priority != nil && b.Priority != nil && *a.Priority == *b.Priority) &&
		maps.EqualFunc(a.Parameters, b.Parameters, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) })
}

func decodeStreamBody(response *http.Response) (io.ReadCloser, error) {
	switch strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Encoding"))) {
	case "", "identity":
		return response.Body, nil
	case "gzip":
		return gzip.NewReader(response.Body)
	case "zstd":
		reader, err := zstd.NewReader(response.Body, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64<<20))
		if err != nil {
			return nil, err
		}
		return reader.IOReadCloser(), nil
	default:
		return nil, errors.New("unsupported sync content encoding")
	}
}

type receivedLine struct {
	line syncproto.Line
	err  error
}

func readLines(ctx context.Context, body io.Reader, useBSON bool) <-chan receivedLine {
	out := make(chan receivedLine)
	go func() {
		defer close(out)
		send := func(line receivedLine) bool {
			select {
			case out <- line:
				return true
			case <-ctx.Done():
				return false
			}
		}
		if useBSON {
			reader := bufio.NewReader(body)
			for {
				line, err := syncproto.ReadBSON(reader)
				if err == io.EOF {
					return
				}
				if !send(receivedLine{line: line, err: err}) || err != nil {
					return
				}
			}
		}
		reader := bufio.NewScanner(body)
		reader.Buffer(make([]byte, 64<<10), syncproto.MaxLineSize)
		for reader.Scan() {
			var line receivedLine
			line.line, line.err = syncproto.DecodeLine(reader.Bytes())
			if !send(line) || line.err != nil {
				return
			}
		}
		if err := reader.Err(); err != nil {
			send(receivedLine{err: err})
		}
	}()
	return out
}

func applyDiff(buckets []syncproto.Bucket, diff *syncproto.Diff) []syncproto.Bucket {
	byName := make(map[string]syncproto.Bucket, len(buckets)+len(diff.Updated))
	for _, bucket := range buckets {
		byName[bucket.Name] = bucket
	}
	for _, name := range diff.Removed {
		delete(byName, name)
	}
	for _, changed := range diff.Updated {
		byName[changed.Name] = changed
	}
	return slices.SortedFunc(maps.Values(byName), func(a, b syncproto.Bucket) int {
		return strings.Compare(a.Name, b.Name)
	})
}

func (d *DB) deleteBuckets(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, name := range names {
		if err := removeDownloadedBucket(ctx, tx, name); err != nil {
			return err
		}
	}
	// Visible bucket removal is staged until the checkpoint is published.
	return tx.Commit()
}

func (d *DB) acceptPage(ctx context.Context, page *syncproto.Data) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO pebble_sync_buckets(name) VALUES (?) ON CONFLICT DO NOTHING", page.Bucket); err != nil {
		return err
	}
	var checksum uint32
	if err := tx.QueryRowContext(ctx, "SELECT checksum FROM pebble_sync_buckets WHERE name=?", page.Bucket).Scan(&checksum); err != nil {
		return err
	}
	if len(page.Operations) == 0 {
		return tx.Commit()
	}
	for _, op := range page.Operations {
		if op.Kind == "CLEAR" {
			checksum = op.Checksum
		} else {
			checksum += op.Checksum
		}
		if err := applyBucketOperation(ctx, tx, page.Bucket, op); err != nil {
			return err
		}
	}
	after := page.Operations[len(page.Operations)-1].ID
	if _, err := tx.ExecContext(ctx, "UPDATE pebble_sync_buckets SET last_op=?,checksum=? WHERE name=?", after, checksum, page.Bucket); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO pebble_sync_bucket_progress VALUES(?,0,?)
		ON CONFLICT(name) DO UPDATE SET since_last=since_last+excluded.since_last`,
		page.Bucket, len(page.Operations)); err != nil {
		return err
	}
	return tx.Commit()
}

func applyBucketOperation(ctx context.Context, tx *sql.Tx, bucket string, op syncproto.Operation) error {
	var err error
	switch op.Kind {
	case "PUT":
		var data map[string]json.RawMessage
		if op.Table == "" || json.Unmarshal([]byte(op.Data), &data) != nil || data == nil {
			return errors.New("invalid bucket PUT")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO pebble_sync_oplog VALUES (?,?,?,?,?,?)
			ON CONFLICT(bucket,object_type,id,subkey) DO UPDATE SET op_id=excluded.op_id,data=excluded.data`,
			bucket, op.Table, op.RowID, op.Subkey, op.ID, op.Data)
	case "REMOVE":
		_, err = tx.ExecContext(ctx, "DELETE FROM pebble_sync_oplog WHERE bucket=? AND object_type=? AND id=? AND subkey=?", bucket, op.Table, op.RowID, op.Subkey)
	case "CLEAR":
		_, err = tx.ExecContext(ctx, "DELETE FROM pebble_sync_oplog WHERE bucket=?", bucket)
	case "MOVE":
	default:
		err = errors.New("unknown bucket operation")
	}
	return err
}

func (d *DB) publish(ctx context.Context, cp syncproto.Checkpoint, priority *int) (bool, error) {
	return d.publishCheckpoint(ctx, cp, priority, nil, nil)
}

func subscriptionID(ids []int64, index int) int64 {
	if index >= 0 && index < len(ids) {
		return ids[index]
	}
	return int64(index)
}

func (d *DB) publishCheckpoint(ctx context.Context, cp syncproto.Checkpoint, priority *int, ids []int64, onDataChanged func()) (bool, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var count, target, seen int64
	if err := tx.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM pebble_sync_crud),target,seen_write FROM pebble_sync_state").Scan(&count, &target, &seen); err != nil {
		return false, err
	}
	var invalid []string
	for _, b := range cp.Buckets {
		if priority != nil && b.Priority > *priority {
			continue
		}
		var checksum uint32
		err := tx.QueryRowContext(ctx, "SELECT checksum FROM pebble_sync_buckets WHERE name=?", b.Name).Scan(&checksum)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if int32(checksum) != b.Checksum {
			invalid = append(invalid, b.Name)
		}
	}
	if len(invalid) > 0 {
		for _, name := range invalid {
			if err := removeDownloadedBucket(ctx, tx, name); err != nil {
				return false, err
			}
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		return false, fmt.Errorf("%w in %d buckets", ErrCheckpointChecksum, len(invalid))
	}
	// A verified checkpoint advances each covered download cursor even when
	// local CRUD delays publication.
	for _, b := range cp.Buckets {
		if priority != nil && b.Priority > *priority {
			continue
		}
		if _, err := tx.ExecContext(ctx, "UPDATE pebble_sync_buckets SET last_op=? WHERE name=?", cp.LastOp, b.Name); err != nil {
			return false, err
		}
	}
	if priority == nil && cp.Write != nil {
		seen = *cp.Write
		if _, err := tx.ExecContext(ctx, "UPDATE pebble_sync_state SET seen_write=?", seen); err != nil {
			return false, err
		}
	}
	fallback := false
	if (priority == nil || *priority != 0) && (count != 0 || target == -1 || target > seen) {
		// A checkpoint containing only priority-zero buckets can publish those
		// rows while the local write queue delays full publication.
		if priority != nil || len(cp.Buckets) == 0 || slices.ContainsFunc(cp.Buckets, func(bucket syncproto.Bucket) bool {
			return bucket.Priority != 0
		}) {
			return false, tx.Commit()
		}
		zero := 0
		priority = &zero
		fallback = true
	}

	changes, err := materializeCheckpoint(ctx, tx, cp, priority)
	if err != nil {
		return false, err
	}
	var versionBefore int64
	if onDataChanged != nil {
		if err := tx.QueryRowContext(ctx, projectionVersionSQL).Scan(&versionBefore); err != nil {
			return false, err
		}
	}
	if err := projectTables(ctx, tx); err != nil {
		return false, err
	}
	var versionAfter int64
	if onDataChanged != nil {
		if err := tx.QueryRowContext(ctx, projectionVersionSQL).Scan(&versionAfter); err != nil {
			return false, err
		}
	}
	if err := clearPublishState(ctx, tx); err != nil {
		return false, err
	}
	now := time.Now().UnixMicro()
	if err := publishStreamSubscriptions(ctx, tx, cp, ids, priority, now); err != nil {
		return false, err
	}
	if priority == nil {
		for _, bucket := range cp.Buckets {
			if _, err := tx.ExecContext(ctx, `INSERT INTO pebble_sync_bucket_progress VALUES(?,?,0)
				ON CONFLICT(name) DO UPDATE SET at_last=excluded.at_last,since_last=0`,
				bucket.Name, bucket.Count); err != nil {
				return false, err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE pebble_sync_state SET last_op=?,applied=COALESCE(?,applied)", cp.LastOp, cp.Write); err != nil {
			return false, err
		}
	}
	completedPriority := math.MaxInt32
	if priority != nil {
		completedPriority = *priority
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pebble_sync_sync_state WHERE priority<?", completedPriority); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO pebble_sync_sync_state VALUES (?,?)", completedPriority, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	d.download.addRows(changes)
	if versionAfter != versionBefore {
		onDataChanged()
	}
	return !fallback, nil
}

const projectionVersionSQL = `SELECT
	(SELECT COALESCE(SUM(version),0) FROM pebble_sync_managed_versions) +
	(SELECT COALESCE(SUM(version),0) FROM pebble_sync_query_versions)`

const maxCheckpointID = math.MaxInt64

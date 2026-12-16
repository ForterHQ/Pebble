package syncserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"reflect"
	"sort"
	"time"

	"pebble/server/sync/protocol"
	"pebble/server/sync/streams"
)

var ErrSessionEnded = errors.New("sync session ended")
var errReplicaUnavailable = errors.New("sync config has no published checkpoint")

const checkpointSupersessionThreshold = 1000
const tokenExpiryWarning = 20 * time.Second
const checkpointFallbackInterval = 5 * time.Second

func nextTokenEvent(now, expiry time.Time) time.Time {
	keepalive := now.Add(18*time.Second + time.Duration(rand.Int64N(int64(4*time.Second))))
	warning := expiry.Add(-tokenExpiryWarning)
	switch {
	case now.Before(warning) && warning.Before(keepalive):
		return warning
	case expiry.Before(keepalive):
		return expiry
	default:
		return keepalive
	}
}

// Stream sends complete checkpoints and incremental updates over NDJSON or BSON.
func (s *Store) Stream(ctx context.Context, principal string, request syncproto.Request,
	identity func() (map[string]any, int64, error), response http.ResponseWriter, contentType, encoding string) error {
	s.activeStreams.Add(1)
	defer s.activeStreams.Add(-1)
	controller := http.NewResponseController(response)
	positions := make(map[string]int64)
	for _, bucket := range request.Buckets {
		positions[bucket.Bucket] = bucket.After
	}
	var output io.Writer = response
	var compressor streamCompressor
	defer func() {
		if compressor != nil {
			_ = controller.SetWriteDeadline(time.Now().Add(15 * time.Second))
			_ = compressor.Close()
		}
	}()
	var enc *json.Encoder
	write := func(line syncproto.Line) error {
		_ = controller.SetWriteDeadline(time.Now().Add(15 * time.Second))
		var err error
		switch {
		case contentType == syncproto.BSONContentType:
			err = syncproto.WriteBSON(output, line)
		default:
			err = enc.Encode(line)
		}
		if err != nil {
			return err
		}
		if compressor != nil {
			if err := compressor.Flush(); err != nil {
				return err
			}
		}
		return controller.Flush()
	}

	var previous *syncproto.Checkpoint
	var observed *streamCheckpoint
	pending := make(map[string]bool)
	var previousVersion int64
	var replacement *streamCheckpoint
	var checked <-chan struct{}
	var lastChecked time.Time
	heartbeat := time.NewTicker(time.Second)
	defer heartbeat.Stop()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var expiry, nextToken time.Time
	sendToken := func() error {
		now := time.Now()
		left := max(int64((expiry.Sub(now)+time.Second-1)/time.Second), 0)
		if err := write(syncproto.Line{Expires: &left}); err != nil {
			return err
		}
		if left == 0 {
			return ErrSessionEnded
		}
		nextToken = nextTokenEvent(time.Now(), expiry)
		return nil
	}
	send := func(line syncproto.Line) error {
		if !time.Now().Before(nextToken) {
			if err := sendToken(); err != nil {
				return err
			}
		}
		return write(line)
	}
	for {
		updated := s.watch()
		claims, expiresAt, err := identity()
		if err != nil {
			if errors.Is(err, ErrSessionEnded) && previous != nil {
				zero := int64(0)
				_ = write(syncproto.Line{Expires: &zero})
			}
			return err
		}
		var snapshot streamCheckpoint
		var advanced bool
		if previous == nil {
			expiry = time.Unix(expiresAt, 0)
			nextToken = nextTokenEvent(time.Now(), expiry)
		}
		// An expired token emits its terminal event without loading a checkpoint.
		if previous != nil || time.Now().Before(expiry) {
			if replacement != nil && reflect.DeepEqual(replacement.claims, claims) {
				snapshot, updated = *replacement, replacement.updated
				advanced = true
			} else if observed == nil || checked != updated || !reflect.DeepEqual(observed.claims, claims) ||
				time.Since(lastChecked) >= checkpointFallbackInterval {
				snapshot, advanced, err = s.checkpointAfter(ctx, principal, request, nil, claims, observed)
				if err != nil {
					return err
				}
				checked, lastChecked = updated, time.Now()
			} else {
				snapshot = *observed
			}
		}
		replacement = nil
		if previous == nil {
			response.Header().Set("Content-Type", contentType)
			response.Header().Add("Vary", "Accept, Accept-Encoding")
			compressor, err = compressStream(response, encoding)
			if err != nil {
				return err
			}
			if compressor != nil {
				response.Header().Set("Content-Encoding", encoding)
				output = compressor
			}
			enc = json.NewEncoder(output)
			response.Header().Set("Cache-Control", "no-store")
			response.Header().Set("X-Accel-Buffering", "no")
		}
		if !time.Now().Before(nextToken) {
			if err := sendToken(); err != nil {
				return err
			}
		}
		current, version := snapshot.checkpoint, snapshot.version
		if previous != nil && (previousVersion != version || observed.configID != snapshot.configID) {
			return nil
		}
		if advanced {
			snapshot.updated = updated
			observed = &snapshot
		}
		if advanced && (previous == nil || checkpointChanged(*previous, current)) {
			if previous == nil {
				if err := send(syncproto.Line{Checkpoint: &current}); err != nil {
					return err
				}
				clear(pending)
				for _, bucket := range current.Buckets {
					pending[bucket.Name] = true
				}
			} else {
				delta := diff(*previous, current)
				if err := send(syncproto.Line{Diff: &delta}); err != nil {
					return err
				}
				for _, bucket := range delta.Updated {
					pending[bucket.Name] = true
				}
				for _, bucket := range delta.Removed {
					delete(pending, bucket)
				}
			}
			advancePositions(positions, current.Buckets)
			var valid bool
			valid, replacement, err = s.streamOperations(ctx, principal, request,
				snapshot, positions, pending, send)
			if err != nil {
				return err
			}
			previous, previousVersion = &current, version
			if !valid || replacement != nil {
				continue
			}
		}
		timer.Reset(time.Until(nextToken))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-updated:
		case <-heartbeat.C:
		case <-timer.C:
			if err := sendToken(); err != nil {
				return err
			}
		}
	}
}

type streamCheckpoint struct {
	checkpoint        syncproto.Checkpoint
	version, configID int64
	updated           <-chan struct{}
	claims            map[string]any
	lookups           *streams.ParameterLookupCache
}

func (s *Store) streamOperations(ctx context.Context, principal string, request syncproto.Request,
	current streamCheckpoint, positions map[string]int64, pending map[string]bool,
	send func(syncproto.Line) error) (bool, *streamCheckpoint, error) {
	watchCtx, cancel := context.WithCancel(ctx)
	var done chan struct{}
	defer func() {
		cancel()
		if done != nil {
			<-done
		}
	}()
	var next *streamCheckpoint
	type result struct {
		checkpoint *streamCheckpoint
		err        error
	}
	var updates chan result
	stale := func() (bool, error) {
		if done == nil {
			done = make(chan struct{})
			updates = make(chan result, 1)
			// A candidate can be computed while the current checkpoint is sending
			// data. Only the stream goroutine advances cursors or the diff baseline.
			go func() {
				defer close(done)
				updated := current.updated
				observed := current
				for {
					select {
					case <-watchCtx.Done():
						return
					case <-updated:
						updated = s.watch()
					}
					snapshot, advanced, err := s.checkpointAfter(watchCtx, principal, request, nil, current.claims, &observed)
					if err != nil {
						updates <- result{err: err}
						return
					}
					if advanced {
						snapshot.updated = updated
						observed = snapshot
						if snapshot.version != current.version || snapshot.configID != current.configID || checkpointChanged(current.checkpoint, snapshot.checkpoint) {
							updates <- result{checkpoint: &observed}
							return
						}
					}
				}
			}()
		}
		select {
		case candidate := <-updates:
			next = candidate.checkpoint
			return next != nil, candidate.err
		default:
			return false, nil
		}
	}
	valid, err := s.sendOperations(ctx, current.checkpoint, current.version, positions, pending, send, stale, current.configID)
	if err == nil && valid && done != nil {
		_, err = stale()
	}
	return valid, next, err
}

// Buckets, parameter lookups, checksums and the write checkpoint are read at
// the same published replication checkpoint.
func (s *Store) checkpoint(ctx context.Context, principal string, request syncproto.Request, plan *streams.Plan, claims map[string]any) (syncproto.Checkpoint, int64, error) {
	snapshot, _, err := s.checkpointAfter(ctx, principal, request, plan, claims, nil)
	return snapshot.checkpoint, snapshot.version, err
}

func (s *Store) checkpointAfter(ctx context.Context, principal string, request syncproto.Request, plan *streams.Plan, claims map[string]any,
	observed *streamCheckpoint) (streamCheckpoint, bool, error) {
	s.checkpointChecks.Add(1)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return streamCheckpoint{}, false, err
	}
	defer tx.Rollback()
	state, err := loadReplicaState(ctx, tx)
	if err != nil {
		return streamCheckpoint{}, false, err
	}
	var configID int64
	if plan == nil {
		config, err := readConfig(ctx, tx, active)
		if errors.Is(err, sql.ErrNoRows) {
			return streamCheckpoint{}, false, errReplicaUnavailable
		}
		if err != nil {
			return streamCheckpoint{}, false, err
		}
		configID = config.ID
		plan, err = s.planForConfig(config, active)
		if err != nil {
			return streamCheckpoint{}, false, err
		}
	}
	if state.rebuild || state.digest != plan.Digest {
		return streamCheckpoint{}, false, errReplicaUnavailable
	}
	current, err := loadCheckpointTarget(ctx, tx, principal, request.ClientID, state.head)
	if err != nil {
		return streamCheckpoint{}, false, err
	}
	snapshot := streamCheckpoint{version: state.version, configID: configID, claims: claims}
	sameConfig := observed != nil && observed.version == state.version && observed.configID == configID
	sameClaims := sameConfig && reflect.DeepEqual(observed.claims, claims)
	if sameClaims && observed.checkpoint.LastOp == current.LastOp &&
		equalWriteCheckpoint(observed.checkpoint.Write, current.Write) {
		return snapshot, false, tx.Commit()
	}
	var previousLookups *streams.ParameterLookupCache
	var changed map[streams.ParameterLookup]bool
	if sameClaims && observed.lookups != nil {
		changed, err = parameterChanges(ctx, tx, observed.checkpoint.LastOp, current.LastOp)
		if err != nil {
			return streamCheckpoint{}, false, err
		}
		if changed != nil {
			previousLookups = observed.lookups
		}
	}
	snapshot.lookups = streams.NewParameterLookupCache(previousLookups, changed)
	buckets, descriptions, err := plan.ResolveWithLookups(ctx, tx, state.version, current.LastOp, claims, request, snapshot.lookups)
	snapshot.lookups.Finish()
	if err != nil {
		return streamCheckpoint{}, false, err
	}
	if err := s.checksums.load(ctx, tx, state.version, current.LastOp, buckets); err != nil {
		return streamCheckpoint{}, false, err
	}
	snapshot.checkpoint = syncproto.Checkpoint{Target: current, Buckets: buckets, Streams: descriptions}
	return snapshot, true, tx.Commit()
}

func equalWriteCheckpoint(previous, current *int64) bool {
	if previous == nil || current == nil {
		return previous == current
	}
	return *previous == *current
}

func checkpointChanged(previous, current syncproto.Checkpoint) bool {
	if !equalWriteCheckpoint(previous.Write, current.Write) || len(previous.Buckets) != len(current.Buckets) {
		return true
	}
	before := make(map[string]syncproto.Bucket, len(previous.Buckets))
	for _, bucket := range previous.Buckets {
		before[bucket.Name] = bucket
	}
	for _, bucket := range current.Buckets {
		if old, exists := before[bucket.Name]; !exists || !equalChecksum(old, bucket) {
			return true
		}
	}
	return false
}

func equalChecksum(a, b syncproto.Bucket) bool { return a.Checksum == b.Checksum && a.Count == b.Count }

func diff(a, b syncproto.Checkpoint) syncproto.Diff {
	d := syncproto.Diff{Target: b.Target, Updated: []syncproto.Bucket{}, Removed: []string{}}
	old := make(map[string]syncproto.Bucket)
	for _, bucket := range a.Buckets {
		old[bucket.Name] = bucket
	}
	for _, bucket := range b.Buckets {
		if previous, ok := old[bucket.Name]; !ok || !equalChecksum(previous, bucket) {
			d.Updated = append(d.Updated, bucket)
		}
		delete(old, bucket.Name)
	}
	for _, bucket := range a.Buckets {
		if _, removed := old[bucket.Name]; removed {
			d.Removed = append(d.Removed, bucket.Name)
		}
	}
	return d
}

func advancePositions(positions map[string]int64, buckets []syncproto.Bucket) {
	present := make(map[string]bool)
	for _, bucket := range buckets {
		present[bucket.Name] = true
		if _, exists := positions[bucket.Name]; !exists {
			positions[bucket.Name] = 0
		}
	}
	for name := range positions {
		if !present[name] {
			delete(positions, name)
		}
	}
}

func (s *Store) sendOperations(ctx context.Context, cp syncproto.Checkpoint, version int64, positions map[string]int64, pending map[string]bool,
	send func(syncproto.Line) error, stale func() (bool, error), configID int64) (bool, error) {
	var buckets []syncproto.Bucket
	for _, bucket := range cp.Buckets {
		if pending[bucket.Name] {
			buckets = append(buckets, bucket)
		}
	}
	sort.SliceStable(buckets, func(i, j int) bool {
		if buckets[i].Priority != buckets[j].Priority {
			return buckets[i].Priority < buckets[j].Priority
		}
		return buckets[i].Name < buckets[j].Name
	})
	operations := 0
	checkSuperseded := func() (bool, error) {
		if operations < checkpointSupersessionThreshold {
			return false, nil
		}
		return stale()
	}
	for start := 0; start < len(buckets); {
		end := start + 1
		for end < len(buckets) && buckets[end].Priority == buckets[start].Priority {
			end++
		}
		for {
			if stop, err := checkSuperseded(); err != nil || stop {
				return false, err
			}
			chunks, more, valid, err := s.operationBatch(ctx, cp.LastOp, version, buckets[start:end], positions, configID)
			if err != nil || !valid {
				return false, err
			}
			var targetOp int64
			for _, chunk := range chunks {
				if len(chunk.Operations) > 0 {
					if err := send(syncproto.Line{Data: &chunk.Data}); err != nil {
						return false, err
					}
				}
				positions[chunk.Bucket] = chunk.Next
				if !chunk.More {
					delete(pending, chunk.Bucket)
				}
				targetOp = max(targetOp, chunk.targetOp)
				operations += len(chunk.Operations)
				if stop, err := checkSuperseded(); err != nil || stop {
					return false, err
				}
			}
			if !more {
				if targetOp > cp.LastOp {
					return false, nil
				}
				break
			}
		}
		if end < len(buckets) {
			partial := syncproto.Partial{Target: syncproto.Target{LastOp: cp.LastOp}, Priority: buckets[start].Priority}
			if err := send(syncproto.Line{Partial: &partial}); err != nil {
				return false, err
			}
		}
		start = end
	}
	if err := send(syncproto.Line{Complete: &syncproto.Target{LastOp: cp.LastOp}}); err != nil {
		return false, err
	}
	return true, nil
}

// Read each storage batch from one replica snapshot. Release the read
// transaction before writing its chunks to the network.
func (s *Store) operationBatch(ctx context.Context, until, version int64, buckets []syncproto.Bucket,
	positions map[string]int64, configID int64) (chunks []operationChunk, more, valid bool, err error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, false, err
	}
	defer tx.Rollback()
	state, err := loadReplicaState(ctx, tx)
	if err != nil || state.rebuild || state.version != version {
		return nil, false, false, err
	}
	if configID != 0 {
		var current int64
		err := tx.QueryRowContext(ctx, "SELECT id FROM _pebble_sync_sync_configs WHERE status IN ('ACTIVE','ERRORED')").Scan(&current)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && current != configID) {
			return nil, false, false, nil
		}
		if err != nil {
			return nil, false, false, err
		}
	}
	remaining := pageSize
	for _, bucket := range buckets {
		pages, err := readBucketChunks(ctx, tx, bucket.Name, positions[bucket.Name], until, remaining)
		if err != nil {
			return nil, false, false, err
		}
		chunks = append(chunks, pages...)
		for _, page := range pages {
			remaining -= len(page.Operations)
		}
		if remaining == 0 {
			break
		}
	}
	return chunks, remaining == 0, true, tx.Commit()
}

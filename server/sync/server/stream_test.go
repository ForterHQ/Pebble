package syncserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"pebble/server/storage/tursodb"
	"pebble/server/sync/protocol"
	"pebble/server/sync/streams"
)

type streamObserver struct {
	*httptest.ResponseRecorder
	inspect func(syncproto.Line)
}

func (w streamObserver) Flush() {
	w.ResponseRecorder.Flush()
	var line syncproto.Line
	if err := json.NewDecoder(bytes.NewReader(w.Body.Bytes())).Decode(&line); err != nil {
		panic(err)
	}
	w.Body.Reset()
	w.inspect(line)
}

func streamFixture(t *testing.T, ctx context.Context) (*Store, func(string), func(configStatus)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sync.db")
	writer, err := tursodb.Connect(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	db, err := tursodb.OpenInternal(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	store := &Store{DB: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := writer.NewQuery(statement).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE docs(id TEXT PRIMARY KEY, category TEXT)")
	replicate := func(status configStatus) {
		t.Helper()
		replica := Replicator{store: store, status: status, source: db}
		if _, err := replica.replicateConfig(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return store, exec, replicate
}

func TestIdleStreamsSkipUnchangedCheckpointsAndWakeOnCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, exec, replicate := streamFixture(t, ctx)
	if _, err := store.stageConfig(ctx, []byte("version: 1\nstreams:\n  feed:\n    auto_subscribe: true\n    query: SELECT * FROM docs\n"), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)

	const connections = 16
	initial := make(chan struct{}, connections)
	changed := make(chan struct{}, connections)
	exited := make(chan error, connections)
	for range connections {
		go func() {
			first := true
			observer := streamObserver{httptest.NewRecorder(), func(line syncproto.Line) {
				if line.Complete == nil {
					return
				}
				if first {
					first = false
					initial <- struct{}{}
				} else {
					changed <- struct{}{}
				}
			}}
			exited <- store.Stream(ctx, "user", syncproto.Request{}, func() (map[string]any, int64, error) {
				return nil, time.Now().Add(time.Hour).Unix(), nil
			}, observer, syncproto.NDJSONContentType, "")
		}()
	}
	defer func() {
		cancel()
		for range connections {
			if err := <-exited; !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("stream exited: %v", err)
			}
		}
	}()
	waitFor := func(completed <-chan struct{}) {
		t.Helper()
		for range connections {
			select {
			case <-completed:
			case <-ctx.Done():
				t.Fatal("not all connections received a checkpoint")
			}
		}
	}
	waitFor(initial)
	checks := store.checkpointChecks.Load()
	time.Sleep(1100 * time.Millisecond)
	if got := store.checkpointChecks.Load(); got != checks || checks != connections {
		t.Fatalf("idle connections loaded unchanged checkpoints: before %d, after %d", checks, got)
	}
	exec("INSERT INTO docs VALUES ('new','new')")
	replicate(active)
	waitFor(changed)
}

func TestCheckpointDiffCarriesPendingBucketsAcrossPriorities(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, exec, replicate := streamFixture(t, ctx)
	exec("INSERT INTO docs VALUES ('high-a','high'),('low-a','low')")
	exec(`WITH RECURSIVE numbered(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM numbered WHERE n<999)
		INSERT INTO docs SELECT 'middle-' || n,'middle' FROM numbered`)
	config := []byte(`version: 1
streams:
  high:
    priority: 1
    auto_subscribe: true
    query: SELECT * FROM docs WHERE category = 'high'
  middle:
    priority: 2
    auto_subscribe: true
    query: SELECT * FROM docs WHERE category = 'middle'
  low:
    priority: 3
    auto_subscribe: true
    query: SELECT * FROM docs WHERE category = 'low'
`)
	if _, err := store.stageConfig(ctx, config, false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	var partials []int
	var initial, replacement int64
	var completed []int64
	var lowDownloads int
	var afterDiff []string
	writerObserver := streamObserver{ResponseRecorder: httptest.NewRecorder(), inspect: func(line syncproto.Line) {
		switch {
		case line.Checkpoint != nil:
			initial = line.Checkpoint.LastOp
		case line.Diff != nil:
			replacement = line.Diff.LastOp
			if len(line.Diff.Updated) != 1 || !strings.Contains(line.Diff.Updated[0].Name, "#high|") {
				t.Fatalf("updated buckets = %+v", line.Diff.Updated)
			}
		case line.Partial != nil:
			partials = append(partials, line.Partial.Priority)
			if line.Partial.Priority == 2 {
				exec("INSERT INTO docs VALUES ('high-b','high')")
				replicate(active)
			}
		case line.Data != nil:
			if strings.Contains(line.Data.Bucket, "#low|") {
				lowDownloads += len(line.Data.Operations)
			}
			if replacement != 0 {
				for _, op := range line.Data.Operations {
					afterDiff = append(afterDiff, op.RowID)
				}
			}
		case line.Complete != nil:
			completed = append(completed, line.Complete.LastOp)
			if line.Complete.LastOp == replacement {
				cancel()
			}
		}
	}}
	err := store.Stream(ctx, "account", syncproto.Request{}, func() (map[string]any, int64, error) {
		return nil, time.Now().Add(time.Hour).Unix(), nil
	}, writerObserver, syncproto.NDJSONContentType, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stream returned %v", err)
	}
	if initial != 1001 || replacement != 1002 || lowDownloads != 1 {
		t.Fatalf("checkpoint %d → %d, low-priority downloads %d", initial, replacement, lowDownloads)
	}
	// The checksum calculation and the last batch race. The low-priority
	// bucket is inherited only if the candidate wins before that data is sent.
	if slices.Equal(afterDiff, []string{"high-b", "low-a"}) {
		if !slices.Equal(completed, []int64{replacement}) || !slices.Equal(partials, []int{1, 2, 1}) {
			t.Fatalf("resumed download completed %v, partials %v", completed, partials)
		}
	} else if !slices.Equal(afterDiff, []string{"high-b"}) || len(completed) == 0 || completed[len(completed)-1] != replacement ||
		!slices.Equal(partials, []int{1, 2}) {
		t.Fatalf("completed %v, partials %v, resumed rows %v", completed, partials, afterDiff)
	}
}

func TestCompactedHighPriorityCheckpointStopsBeforeLowPriority(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, exec, replicate := streamFixture(t, ctx)
	exec("INSERT INTO docs VALUES ('high-1','high'),('high-2','high'),('low','low')")
	exec("ALTER TABLE docs ADD COLUMN description TEXT")
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  high:
    priority: 1
    auto_subscribe: true
    query: SELECT * FROM docs WHERE category = 'high'
  low:
    priority: 2
    auto_subscribe: true
    query: SELECT * FROM docs WHERE category = 'low'
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	var first, replacement, completed int64
	var rows []string
	w := streamObserver{ResponseRecorder: httptest.NewRecorder(), inspect: func(line syncproto.Line) {
		switch {
		case line.Checkpoint != nil:
			first = line.Checkpoint.LastOp
			exec("UPDATE docs SET description = 'updated' WHERE category = 'high'")
			replicate(active)
			if err := store.Compact(ctx, nil); err != nil {
				t.Fatal(err)
			}
		case line.Diff != nil:
			replacement = line.Diff.LastOp
		case line.Data != nil && strings.Contains(line.Data.Bucket, "#low|"):
			if replacement == 0 {
				t.Fatal("low priority data sent for the invalidated checkpoint")
			}
			for _, op := range line.Data.Operations {
				rows = append(rows, op.RowID)
			}
		case line.Partial != nil && replacement == 0:
			t.Fatal("invalidated high priority checkpoint was published")
		case line.Complete != nil:
			completed = line.Complete.LastOp
			cancel()
		}
	}}
	err := store.Stream(ctx, "account", syncproto.Request{}, func() (map[string]any, int64, error) {
		return nil, time.Now().Add(time.Hour).Unix(), nil
	}, w, syncproto.NDJSONContentType, "")
	if !errors.Is(err, context.Canceled) || first != 3 || replacement != 5 || completed != replacement || !slices.Equal(rows, []string{"low"}) {
		t.Fatalf("compaction stream: first %d replacement %d completed %d rows %v err %v", first, replacement, completed, rows, err)
	}
}

func TestCompactionAfterBatchReadDoesNotInvalidateItsSnapshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, exec, replicate := streamFixture(t, ctx)
	exec("INSERT INTO docs VALUES ('first','old')")
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  feed:
    auto_subscribe: true
    query: SELECT * FROM docs
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	var completed []int64
	changed := false
	w := streamObserver{ResponseRecorder: httptest.NewRecorder(), inspect: func(line syncproto.Line) {
		switch {
		case line.Data != nil && !changed:
			changed = true
			exec("UPDATE docs SET category='new' WHERE id='first'")
			replicate(active)
			if err := store.Compact(ctx, nil); err != nil {
				t.Fatal(err)
			}
		case line.Complete != nil:
			completed = append(completed, line.Complete.LastOp)
			if line.Complete.LastOp == 2 {
				cancel()
			}
		}
	}}
	err := store.Stream(ctx, "account", syncproto.Request{}, func() (map[string]any, int64, error) {
		return nil, time.Now().Add(time.Hour).Unix(), nil
	}, w, syncproto.NDJSONContentType, "")
	if !errors.Is(err, context.Canceled) || !slices.Equal(completed, []int64{1, 2}) {
		t.Fatalf("completed checkpoints %v, stream error: %v", completed, err)
	}
}

func TestCompactionAloneDoesNotAdvanceObservedCheckpoint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, exec, replicate := streamFixture(t, ctx)
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  feed:
    auto_subscribe: true
    query: SELECT * FROM docs
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	exec("INSERT INTO docs VALUES ('item','first')")
	exec("UPDATE docs SET category='second' WHERE id='item'")
	exec("UPDATE docs SET category='third' WHERE id='item'")
	replicate(active)
	const principal, client = "account", "client"
	completed, checks := 0, 0
	requested := false
	w := streamObserver{ResponseRecorder: httptest.NewRecorder(), inspect: func(line syncproto.Line) {
		switch {
		case line.Checkpoint != nil:
			if len(line.Checkpoint.Buckets) != 1 || line.Checkpoint.Buckets[0].Count != 3 {
				t.Fatalf("initial checkpoint %+v", line.Checkpoint)
			}
		case line.Diff != nil:
			delta := line.Diff
			if !requested || delta.LastOp != 3 || delta.Write == nil || *delta.Write != 1 ||
				len(delta.Updated) != 0 || len(delta.Removed) != 0 {
				t.Fatalf("unexpected checkpoint diff %+v", delta)
			}
		case line.Complete != nil:
			completed++
			if completed == 1 {
				if err := store.Compact(ctx, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
		}
	}}
	err := store.Stream(ctx, principal, syncproto.Request{ClientID: client}, func() (map[string]any, int64, error) {
		checks++
		if checks == 3 {
			if _, err := store.RequestCheckpoint(ctx, principal, client, 1); err != nil {
				t.Fatal(err)
			}
			requested = true
		}
		return nil, time.Now().Add(time.Hour).Unix(), nil
	}, w, syncproto.NDJSONContentType, "")
	if !errors.Is(err, context.Canceled) || completed != 2 {
		t.Fatalf("completed checkpoints %d, stream error: %v", completed, err)
	}
}

func TestTokenExpiresBetweenDownloadPages(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, exec, replicate := streamFixture(t, ctx)
	exec(`WITH RECURSIVE numbered(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM numbered WHERE n<200)
		INSERT INTO docs SELECT 'doc-' || n,'test' FROM numbered`)
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  docs:
    auto_subscribe: true
    query: SELECT * FROM docs
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	expires := time.Now().Truncate(time.Second).Add(2 * time.Second)
	var pages, terminal int
	w := streamObserver{ResponseRecorder: httptest.NewRecorder(), inspect: func(line syncproto.Line) {
		switch {
		case line.Data != nil:
			pages++
			time.Sleep(time.Until(expires))
		case line.Expires != nil && *line.Expires == 0:
			terminal++
		case line.Complete != nil:
			t.Fatal("checkpoint completed after credentials expired")
		}
	}}
	err := store.Stream(ctx, "account", syncproto.Request{}, func() (map[string]any, int64, error) {
		return nil, expires.Unix(), nil
	}, w, syncproto.NDJSONContentType, "")
	if !errors.Is(err, ErrSessionEnded) || pages != 1 || terminal != 1 {
		t.Fatalf("expiry stream: %d pages, %d terminal events, %v", pages, terminal, err)
	}
	now := time.Now()
	if want := now.Add(5 * time.Second); !nextTokenEvent(now, now.Add(25*time.Second)).Equal(want) {
		t.Fatal("expiry warning was not scheduled 20 seconds before expiration")
	}
}

func TestUnrelatedBucketWriteDoesNotSupersedeCheckpoint(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, exec, replicate := streamFixture(t, ctx)
	exec(`WITH RECURSIVE numbered(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM numbered WHERE n<1200)
		INSERT INTO docs SELECT 'doc-' || n,'visible' FROM numbered`)
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  visible:
    auto_subscribe: true
    query: SELECT * FROM docs WHERE category = 'visible'
  unrelated:
    query: SELECT * FROM docs WHERE category = 'unrelated'
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	var sent int
	var checkpoint, completed int64
	changed := false
	w := streamObserver{ResponseRecorder: httptest.NewRecorder(), inspect: func(line syncproto.Line) {
		switch {
		case line.Checkpoint != nil:
			checkpoint = line.Checkpoint.LastOp
		case line.Diff != nil:
			t.Fatal("unrelated bucket caused a checkpoint diff")
		case line.Data != nil:
			sent += len(line.Data.Operations)
			if !changed && sent >= checkpointSupersessionThreshold {
				changed = true
				exec("INSERT INTO docs VALUES ('other','unrelated')")
				replicate(active)
			}
		case line.Complete != nil:
			completed = line.Complete.LastOp
			cancel()
		}
	}}
	err := store.Stream(ctx, "account", syncproto.Request{}, func() (map[string]any, int64, error) {
		return nil, time.Now().Add(time.Hour).Unix(), nil
	}, w, syncproto.NDJSONContentType, "")
	if !errors.Is(err, context.Canceled) || !changed || sent != 1200 || checkpoint != 1200 || completed != checkpoint {
		t.Fatalf("unrelated write: %d ops, checkpoint %d complete %d, %v", sent, checkpoint, completed, err)
	}
}

func TestWriteCheckpointWaitsForTheReplicatedSourceHead(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, exec, replicate := streamFixture(t, ctx)
	if _, err := store.stageConfig(ctx, []byte("version: 1\nstreams: {}\n"), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	request := syncproto.Request{ClientID: "client"}
	var completions int
	var acknowledged bool
	w := streamObserver{ResponseRecorder: httptest.NewRecorder(), inspect: func(line syncproto.Line) {
		switch {
		case line.Checkpoint != nil:
			if line.Checkpoint.Write != nil || line.Checkpoint.LastOp != 0 {
				t.Fatalf("unexpected initial checkpoint: %+v", line.Checkpoint)
			}
		case line.Complete != nil:
			completions++
			if completions == 2 {
				cancel()
				return
			}
			exec("INSERT INTO docs VALUES ('other','unrelated')")
			if accepted, err := store.RequestCheckpoint(ctx, "account", request.ClientID, 1); err != nil || accepted != 1 {
				t.Fatalf("checkpoint request: %d, %v", accepted, err)
			}
			cp, _, err := store.checkpoint(ctx, "account", request, nil, nil)
			if err != nil || cp.Write != nil {
				t.Fatalf("write checkpoint exposed before replication: %+v, %v", cp, err)
			}
			replicate(active)
		case line.Diff != nil:
			acknowledged = line.Diff.Write != nil && *line.Diff.Write == 1 && line.Diff.LastOp == 0 &&
				len(line.Diff.Updated) == 0 && len(line.Diff.Removed) == 0
		case line.Data != nil:
			t.Fatal("write checkpoint emitted bucket data")
		}
	}}
	err := store.Stream(ctx, "account", request, func() (map[string]any, int64, error) {
		return nil, time.Now().Add(time.Hour).Unix(), nil
	}, w, syncproto.NDJSONContentType, "")
	if !errors.Is(err, context.Canceled) || !acknowledged || completions != 2 {
		t.Fatalf("write checkpoint acknowledged %t with %d completions, %v", acknowledged, completions, err)
	}
}

func TestParameterBudgetCountsSourceRowsAcrossStreams(t *testing.T) {
	ctx := context.Background()
	store, exec, replicate := streamFixture(t, ctx)
	exec("CREATE TABLE memberships(id TEXT PRIMARY KEY, project TEXT, role TEXT)")
	exec("INSERT INTO docs VALUES ('p','test')")
	exec(`WITH RECURSIVE numbered(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM numbered WHERE n<1200)
		INSERT INTO memberships SELECT 'member-' || n,'p',IIF(n<=600,'owner','viewer') FROM numbered`)
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  owned:
    auto_subscribe: true
    query: SELECT * FROM docs WHERE id IN (SELECT project FROM memberships WHERE role = 'owner')
  viewed:
    query: SELECT * FROM docs WHERE id IN (SELECT project FROM memberships WHERE role = 'viewer')
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	request := syncproto.Request{}
	cp, _, err := store.checkpoint(ctx, "account", request, nil, nil)
	if err != nil || len(cp.Buckets) != 1 {
		t.Fatalf("duplicate parameters should resolve to one bucket: %+v %v", cp.Buckets, err)
	}
	request.Streams.Subscriptions = []syncproto.Subscription{{Stream: "viewed"}}
	if _, _, err := store.checkpoint(ctx, "account", request, nil, nil); !errors.Is(err, streams.ErrTooManyParameterResults) {
		t.Fatalf("parameter budget exceeded by two streams: %v", err)
	}
}

func TestParameterLookupLimitPrecedesRowReads(t *testing.T) {
	ctx := context.Background()
	store, exec, replicate := streamFixture(t, ctx)
	exec("CREATE TABLE memberships(id TEXT PRIMARY KEY, project TEXT, role INTEGER)")
	if _, err := store.stageConfig(ctx, []byte(`version: 1
streams:
  visible:
    auto_subscribe: true
    query: SELECT * FROM docs WHERE id IN (SELECT project FROM memberships WHERE role IN auth.parameter('roles'))
`), false); err != nil {
		t.Fatal(err)
	}
	replicate(processing)
	roles := make([]any, 1200)
	for i := range roles {
		roles[i] = i
	}
	_, _, err := store.checkpoint(ctx, "account", syncproto.Request{}, nil, map[string]any{"roles": roles})
	var exceeded streams.ParameterLookupLimitError
	if !errors.As(err, &exceeded) || exceeded.Count != 1200 {
		t.Fatalf("expected 1200 lookups to exceed the budget, got %v", err)
	}
}

func TestSupersededCheckpointResumesAtLastSentOperation(t *testing.T) {
	ctx := context.Background()
	db, err := tursodb.OpenInternal(filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := Store{DB: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	const bucket = "feed"
	const originalCount = checkpointSupersessionThreshold + 2*pageSize
	partitions := map[string]map[rowKey]Row{bucket: {}}
	for i := 0; i < originalCount; i++ {
		id := strconv.Itoa(i)
		partitions[bucket][rowKey{"docs", id, id}] = Row{Table: "docs", ID: id, Data: "{}", Subkey: id}
	}
	version := int64(1)
	first := replicaState{head: 1, version: version}
	if err := store.publishReplica(ctx, replicaState{}, first, false, replicaBatch{replicaChanges: replicaChanges{buckets: partitions}}); err != nil {
		t.Fatal(err)
	}
	buckets := []syncproto.Bucket{{Name: bucket}}
	cp := syncproto.Checkpoint{Target: syncproto.Target{LastOp: originalCount}, Buckets: buckets}
	positions := make(map[string]int64)
	pending := map[string]bool{bucket: true}
	sent, completed := 0, int64(0)
	send := func(line syncproto.Line) error {
		switch {
		case line.Data != nil:
			if line.Data.After != int64(sent) {
				t.Fatalf("page starts at %d, last sent operation was %d", line.Data.After, sent)
			}
			sent += len(line.Data.Operations)
		case line.Complete != nil:
			completed = line.Complete.LastOp
		}
		return nil
	}
	hasNewCheckpoint := func() (bool, error) {
		return true, nil
	}
	ok, err := store.sendOperations(ctx, cp, version, positions, pending, send, hasNewCheckpoint, 0)
	if err != nil || ok || sent < checkpointSupersessionThreshold || sent >= originalCount || completed != 0 {
		t.Fatalf("superseded checkpoint: sent %d complete %d ok %t err %v", sent, completed, ok, err)
	}

	added := Row{Table: "docs", ID: "new", Data: "{}", Subkey: "new"}
	second := replicaState{head: 2, version: version}
	if err := store.publishReplica(ctx, first, second, false, replicaBatch{
		replicaChanges: replicaChanges{buckets: map[string]map[rowKey]Row{bucket: {{"docs", "new", "new"}: added}}},
	}); err != nil {
		t.Fatal(err)
	}
	cp.LastOp++
	ok, err = store.sendOperations(ctx, cp, version, positions, pending, send, func() (bool, error) { return false, nil }, 0)
	if err != nil || !ok || sent != originalCount+1 || completed != cp.LastOp {
		t.Fatalf("replacement checkpoint: sent %d complete %d ok %t err %v", sent, completed, ok, err)
	}
}

func TestSamePriorityBucketsShareTheStorageBatchLimit(t *testing.T) {
	ctx := context.Background()
	store, _, _ := streamFixture(t, ctx)
	const lower = `1#feed|["a"]`
	const upper = `1#feed|["A"]`
	const empty = `1#_empty|[]`
	partitions := make(map[string]map[rowKey]Row)
	for bucket, size := range map[string]int{lower: pageSize - 1, upper: 2} {
		partitions[bucket] = make(map[rowKey]Row, size)
		for i := 0; i < size; i++ {
			id := bucket + strconv.Itoa(i)
			partitions[bucket][rowKey{"docs", id, id}] = Row{Table: "docs", ID: id, Data: "{}", Subkey: id}
		}
	}
	state := replicaState{head: 1, version: 1}
	if err := store.publishReplica(ctx, replicaState{}, state, false, replicaBatch{replicaChanges: replicaChanges{buckets: partitions}}); err != nil {
		t.Fatal(err)
	}
	cp := syncproto.Checkpoint{Target: syncproto.Target{LastOp: pageSize + 1},
		Buckets: []syncproto.Bucket{{Name: upper, Priority: 3}, {Name: lower, Priority: 3}, {Name: empty, Priority: 3}}}
	type chunk struct {
		bucket string
		count  int
		more   bool
	}
	var pages []chunk
	pending := map[string]bool{lower: true, upper: true, empty: true}
	positions := make(map[string]int64)
	advancePositions(positions, cp.Buckets)
	ok, err := store.sendOperations(ctx, cp, state.version, positions,
		pending, func(line syncproto.Line) error {
			if line.Data != nil {
				pages = append(pages, chunk{line.Data.Bucket, len(line.Data.Operations), line.Data.More})
			}
			return nil
		}, func() (bool, error) { return false, nil }, 0)
	want := []chunk{{upper, 2, false}, {lower, pageSize - 2, true}, {lower, 1, false}}
	if err != nil || !ok || !slices.Equal(pages, want) {
		t.Fatalf("pages = %+v, want %+v, completed = %v, error = %v", pages, want, ok, err)
	}
	if len(pending) != 1 || !pending[empty] || positions[empty] != 0 {
		t.Fatalf("unexpected empty-partition state: pending %v, positions %v", pending, positions)
	}
}

func TestCompactedTargetOnlyInvalidatesTheFinalStorageBatch(t *testing.T) {
	ctx := context.Background()
	store, _, _ := streamFixture(t, ctx)
	const bucket = "feed"
	if _, err := store.DB.ExecContext(ctx, `WITH RECURSIVE numbered(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM numbered WHERE n<1000)
		INSERT INTO _pebble_sync_operations(bucket,op_id,kind,object_type,object_id,subkey,data,checksum,target_op)
		SELECT 'feed', n, CASE n WHEN 1 THEN 'MOVE' ELSE 'PUT' END, '', '', '', '{}', 0,
			CASE n WHEN 1 THEN 1001 ELSE 0 END FROM numbered`); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		lastOp   int64
		complete bool
	}{
		{"final batch contains a future target", pageSize - 1, false},
		{"full batch followed by an empty batch", pageSize, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			cp := syncproto.Checkpoint{Target: syncproto.Target{LastOp: test.lastOp}, Buckets: []syncproto.Bucket{{Name: bucket}}}
			positions := map[string]int64{bucket: 0}
			pending := map[string]bool{bucket: true}
			var more, complete bool
			var dataLines int
			ok, err := store.sendOperations(ctx, cp, 0, positions, pending, func(line syncproto.Line) error {
				if line.Data != nil {
					dataLines++
					more = line.Data.More
				}
				complete = complete || line.Complete != nil
				return nil
			}, func() (bool, error) { return false, nil }, 0)
			if err != nil || ok != test.complete || complete != test.complete || dataLines != 1 ||
				positions[bucket] != test.lastOp || more != test.complete || pending[bucket] != test.complete {
				t.Fatalf("ok=%v complete=%v dataLines=%d cursor=%d more=%v pending=%v err=%v",
					ok, complete, dataLines, positions[bucket], more, pending, err)
			}
		})
	}
}

func TestCheckpointRequestRetryRefreshesRetentionWithoutMovingHead(t *testing.T) {
	ctx := context.Background()
	db, err := tursodb.OpenInternal(filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := Store{DB: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA capture_data_changes_conn('full,turso_cdc')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE docs (id TEXT)"); err != nil {
		t.Fatal(err)
	}
	request := func(id int64) {
		t.Helper()
		got, err := store.RequestCheckpoint(ctx, "user", "client", id)
		if err != nil || got != 2 {
			t.Fatalf("request %d got %d: %v", id, got, err)
		}
	}
	stored := func() (int64, int64) {
		t.Helper()
		var head, timestamp int64
		err := db.QueryRowContext(ctx, "SELECT source_head,requested_at FROM _pebble_sync_write_checkpoints").Scan(&head, &timestamp)
		if err != nil {
			t.Fatal(err)
		}
		return head, timestamp
	}
	request(2)
	head, _ := stored()
	if _, err := db.ExecContext(ctx, "UPDATE _pebble_sync_write_checkpoints SET requested_at=1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO docs VALUES ('new')"); err != nil {
		t.Fatal(err)
	}
	request(1)
	if got, timestamp := stored(); got != head || timestamp != 1 {
		t.Fatalf("stale request changed [%d, %d]", got, timestamp)
	}
	request(2)
	if got, timestamp := stored(); got != head || timestamp <= 1 {
		t.Fatalf("equal retry stored [%d, %d]", got, timestamp)
	}
	if err := store.pruneCheckpointRequests(ctx, time.UnixMilli(2)); err != nil {
		t.Fatal(err)
	}
	stored()
	if err := store.pruneCheckpointRequests(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM _pebble_sync_write_checkpoints").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("expired checkpoints: %d %v", rows, err)
	}
}

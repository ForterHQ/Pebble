// Package syncserver implements Pebble synchronization backed by Turso CDC.
package syncserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pebble/server/sync/protocol"
)

type Store struct {
	DB *sql.DB
	// Set before starting replication. Local database writes from the handler
	// commit together with the corresponding bucket and CDC progress.
	HandleReplicationEvent func(context.Context, *sql.Tx, ReplicationEvent) error
	mu                     sync.Mutex
	compactMu              sync.Mutex
	checksums              checksumCache
	updated                chan struct{}
	sourceChanged          chan struct{}
	activeStreams          atomic.Int64
	checkpointChecks       atomic.Uint64
	replicationChecks      atomic.Uint64
	activePlan             configPlan
	processingPlan         configPlan
}

func (s *Store) Init(ctx context.Context) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, statement := range []string{
		assetDDL,
		"CREATE INDEX IF NOT EXISTS _pebble_assets_record ON _pebble_assets(collection_id,record_id,status)",
		"CREATE INDEX IF NOT EXISTS _pebble_assets_due ON _pebble_assets(due)",
		"CREATE INDEX IF NOT EXISTS _pebble_assets_owner ON _pebble_assets(owner,status)",
		`CREATE TABLE IF NOT EXISTS _pebble_sync_state (id INTEGER PRIMARY KEY CHECK(id=1), last_op INTEGER NOT NULL)`,
		`INSERT INTO _pebble_sync_state VALUES (1,0) ON CONFLICT DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS _pebble_sync_buckets (name TEXT PRIMARY KEY, source_head INTEGER NOT NULL, checksum INTEGER NOT NULL DEFAULT 0, count INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS _pebble_sync_members_by_source (bucket TEXT NOT NULL, object_type TEXT NOT NULL, object_id TEXT NOT NULL, subkey TEXT NOT NULL, PRIMARY KEY(bucket,object_type,object_id,subkey))`,
		`CREATE TABLE IF NOT EXISTS _pebble_sync_operations (bucket TEXT NOT NULL, op_id INTEGER NOT NULL, kind TEXT NOT NULL, object_type TEXT NOT NULL, object_id TEXT NOT NULL, subkey TEXT NOT NULL, data TEXT NOT NULL, checksum INTEGER NOT NULL, target_op INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(bucket,op_id))`,
		`CREATE INDEX IF NOT EXISTS _pebble_sync_operation_replacements
			ON _pebble_sync_operations(bucket,object_type,object_id,subkey,op_id) WHERE kind IN ('PUT','REMOVE')`,
		`CREATE TABLE IF NOT EXISTS _pebble_sync_write_checkpoints (principal TEXT NOT NULL, client_id TEXT NOT NULL, request_id INTEGER NOT NULL, source_head INTEGER NOT NULL, requested_at INTEGER NOT NULL, guard INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(principal,client_id))`,
		`CREATE INDEX IF NOT EXISTS _pebble_sync_checkpoint_requested_at ON _pebble_sync_write_checkpoints(requested_at)`,
		`CREATE TABLE IF NOT EXISTS _pebble_sync_replica (id INTEGER PRIMARY KEY CHECK(id=1), source_head INTEGER NOT NULL, version INTEGER NOT NULL, digest TEXT NOT NULL, rebuild INTEGER NOT NULL)`,
		`INSERT INTO _pebble_sync_replica VALUES (1,0,0,'',0) ON CONFLICT DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS _pebble_sync_capture_guard (id INTEGER PRIMARY KEY AUTOINCREMENT, source TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS _pebble_sync_source_state (id INTEGER PRIMARY KEY CHECK(id=1), guard INTEGER NOT NULL, catalog TEXT NOT NULL, schema_version INTEGER NOT NULL)`,
		`INSERT INTO _pebble_sync_source_state VALUES (1,0,'',0) ON CONFLICT DO NOTHING`,
		createConfigsSQL,
		"CREATE UNIQUE INDEX IF NOT EXISTS _pebble_sync_published_config ON _pebble_sync_sync_configs((1)) WHERE status IN ('ACTIVE','ERRORED')",
		"CREATE UNIQUE INDEX IF NOT EXISTS _pebble_sync_processing_config ON _pebble_sync_sync_configs(status) WHERE status='PROCESSING'",
		createParameterVersionsSQL,
		`CREATE INDEX IF NOT EXISTS _pebble_sync_source_members ON _pebble_sync_members_by_source(subkey)`,
		`CREATE INDEX IF NOT EXISTS _pebble_sync_parameter_source ON _pebble_sync_parameters(row_id,index_id,key,op_id DESC)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS _pebble_sync_parameter_op ON _pebble_sync_parameters(op_id)`,
		`CREATE TABLE IF NOT EXISTS _pebble_sync_parameter_compaction (id INTEGER PRIMARY KEY CHECK(id=1), last_op INTEGER NOT NULL)`,
		`INSERT INTO _pebble_sync_parameter_compaction VALUES (1,0) ON CONFLICT DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS _pebble_sync_maintenance (id INTEGER PRIMARY KEY CHECK(id=1), compacted_through INTEGER NOT NULL)`,
		`INSERT INTO _pebble_sync_maintenance VALUES (1,0) ON CONFLICT DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS _pebble_sync_uploads (principal TEXT NOT NULL, client_id TEXT NOT NULL, tx_id INTEGER NOT NULL, digest TEXT NOT NULL, PRIMARY KEY(principal,client_id,tx_id))`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	for _, query := range []string{
		`SELECT checkpoints.guard FROM _pebble_sync_write_checkpoints AS checkpoints LIMIT 0`,
		`SELECT configs.rule_mapping FROM _pebble_sync_sync_configs AS configs LIMIT 0`,
	} {
		rows, err := tx.QueryContext(ctx, query)
		if err != nil {
			return fmt.Errorf("同步存储结构已过期，请使用当前版本初始化的数据目录：%w", err)
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.updated = make(chan struct{})
	s.sourceChanged = make(chan struct{})
	return nil
}

func (s *Store) watch() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updated
}

func (s *Store) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.updated)
	s.updated = make(chan struct{})
}

func (s *Store) watchSource() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sourceChanged
}

func (s *Store) notifySource() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.sourceChanged)
	s.sourceChanged = make(chan struct{})
}

type Row struct {
	Table  string
	ID     string
	Data   string
	Subkey string
}

type rowKey struct{ table, id, subkey string }

func loadReplicaState(ctx context.Context, tx *sql.Tx) (state replicaState, err error) {
	err = tx.QueryRowContext(ctx, "SELECT source_head,version,digest,rebuild,guard,catalog,schema_version FROM _pebble_sync_replica JOIN _pebble_sync_source_state USING(id) WHERE id=1").
		Scan(&state.head, &state.version, &state.digest, &state.rebuild, &state.guard, &state.catalog, &state.schemaVersion)
	return
}

// publishReplica commits the bucket operations, parameter indexes and source checkpoint together.
func (s *Store) publishReplica(ctx context.Context, previous, target replicaState, baseline bool, batch replicaBatch) error {
	return s.publishConfigReplica(ctx, previous, target, baseline, batch, 0, "", nil)
}

func (s *Store) publishConfigReplica(ctx context.Context, previous, target replicaState, baseline bool, batch replicaBatch, id int64, status configStatus, deployment *incrementalDeployment) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := loadReplicaState(ctx, tx)
	if err != nil {
		return err
	}
	if id != 0 {
		config, err := readConfig(ctx, tx, status)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if config.ID != id || config.Status != status {
			return nil
		}
	}
	switch {
	case status == processing && deployment == nil:
		// The active worker may advance during the initial snapshot. Only publish
		// snapshots at or beyond that worker's last committed source position.
		if current.version != previous.version || (current != previous && (current.head > target.head || current.guard > target.guard)) {
			return nil
		}
	case current != previous:
		return nil
	}
	if baseline {
		for _, table := range []string{"_pebble_sync_buckets", "_pebble_sync_members_by_source", "_pebble_sync_operations", "_pebble_sync_parameters"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
				return err
			}
		}
	}
	var last int64
	if err := tx.QueryRowContext(ctx, "SELECT last_op FROM _pebble_sync_state WHERE id=1").Scan(&last); err != nil {
		return err
	}
	if err := publishBuckets(ctx, tx, target.head, batch.buckets, &last); err != nil {
		return err
	}
	if err := publishParameters(ctx, tx, batch.lookups, &last); err != nil {
		return err
	}
	for _, change := range batch.changes {
		for _, source := range change.sources {
			if err := loadSourceMemberships(ctx, tx, source, change); err != nil {
				return err
			}
		}
		if err := publishBuckets(ctx, tx, target.head, change.buckets, &last); err != nil {
			return err
		}
		if err := publishParameters(ctx, tx, change.lookups, &last); err != nil {
			return err
		}
	}
	for _, id := range batch.assetUpdates {
		if err := refreshAssetMembers(ctx, tx, id, target.head, &last); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE _pebble_sync_state SET last_op=? WHERE id=1", last); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE _pebble_sync_replica SET source_head=?,version=?,digest=?,rebuild=0 WHERE id=1", target.head, target.version, target.digest); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE _pebble_sync_source_state SET guard=?,catalog=?,schema_version=? WHERE id=1", target.guard, target.catalog, target.schemaVersion); err != nil {
		return err
	}
	if target.guard > previous.guard {
		if _, err := tx.ExecContext(ctx, "DELETE FROM _pebble_sync_capture_guard WHERE id<=?", target.guard); err != nil {
			return err
		}
	}
	if s.HandleReplicationEvent != nil {
		for _, event := range batch.events {
			if err := s.HandleReplicationEvent(ctx, tx, event); err != nil {
				return err
			}
		}
	}
	if status == processing {
		var mapping string
		if deployment != nil {
			mapping = deployment.mapping
			if err := dropRetiredDefinitions(ctx, tx, target.version, deployment); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE _pebble_sync_sync_configs SET status=? WHERE status IN (?,?)", stopped, active, errored); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE _pebble_sync_sync_configs SET status=?,digest=?,rule_mapping=?,last_error=NULL,last_error_at=NULL WHERE id=?", active, target.digest, mapping, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.notify()
	if status == active || status == processing {
		s.notifySource()
	}
	return nil
}

func dropRetiredDefinitions(ctx context.Context, tx *sql.Tx, generation int64, deployment *incrementalDeployment) error {
	for _, name := range deployment.retiredBuckets {
		prefix := strconv.FormatInt(generation, 10) + "#" + name
		for _, storage := range []struct{ table, column string }{
			{"_pebble_sync_members_by_source", "bucket"}, {"_pebble_sync_operations", "bucket"}, {"_pebble_sync_buckets", "name"},
		} {
			// Partition keys start with '['. The range is exact even for names
			// with a shared prefix or SQL LIKE metacharacters.
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+storage.table+" WHERE "+storage.column+">=? AND "+storage.column+"<?",
				prefix+"[", prefix+"\\"); err != nil {
				return err
			}
		}
	}
	for _, index := range deployment.retiredIndexes {
		if _, err := tx.ExecContext(ctx, "DELETE FROM _pebble_sync_parameters WHERE index_id=?", index); err != nil {
			return err
		}
	}
	return nil
}

func loadSourceMemberships(ctx context.Context, tx *sql.Tx, source string, change replicaChanges) error {
	rows, err := tx.QueryContext(ctx, `SELECT bucket,object_type,object_id FROM _pebble_sync_members_by_source WHERE subkey=?`, source)
	if err != nil {
		return err
	}
	for rows.Next() {
		row := Row{Subkey: source}
		var bucket string
		if err := rows.Scan(&bucket, &row.Table, &row.ID); err != nil {
			rows.Close()
			return err
		}
		if change.buckets[bucket] == nil {
			change.buckets[bucket] = make(map[rowKey]Row)
		}
		key := rowKey{row.Table, row.ID, row.Subkey}
		if _, exists := change.buckets[bucket][key]; !exists {
			change.buckets[bucket][key] = row
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	rows, err = tx.QueryContext(ctx, `SELECT index_id,key FROM _pebble_sync_parameters
		WHERE row_id=? GROUP BY index_id,key HAVING results<>'[]' AND op_id=MAX(op_id)`, source)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		group := lookupGroup{id: source}
		if err := rows.Scan(&group.index, &group.key); err != nil {
			return err
		}
		if _, exists := change.lookups[group]; !exists {
			change.lookups[group] = nil
		}
	}
	return rows.Err()
}

const createParameterVersionsSQL = `CREATE TABLE IF NOT EXISTS _pebble_sync_parameters (
	index_id TEXT NOT NULL, key TEXT NOT NULL, row_id TEXT NOT NULL, op_id INTEGER NOT NULL, results TEXT NOT NULL,
	PRIMARY KEY(index_id,key,row_id,op_id DESC))`

func publishParameters(ctx context.Context, tx *sql.Tx, lookups map[lookupGroup][]string, last *int64) error {
	for _, group := range sortedLookupGroups(lookups) {
		// An empty row is the removal marker. Reads take the most recent
		// result for each source row at or before the published operation ID.
		*last = *last + 1
		results := "[" + strings.Join(lookups[group], ",") + "]"
		if _, err := tx.ExecContext(ctx, "INSERT INTO _pebble_sync_parameters VALUES (?,?,?,?,?)", group.index, group.key, group.id, *last, results); err != nil {
			return err
		}
	}
	return nil
}

func publishBuckets(ctx context.Context, tx *sql.Tx, head int64, buckets map[string]map[rowKey]Row, last *int64) error {
	names := make([]string, 0, len(buckets))
	for name := range buckets {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := publishBucket(ctx, tx, name, head, sortedMembers(buckets[name]), last); err != nil {
			return err
		}
	}
	return nil
}

func publishBucket(ctx context.Context, tx *sql.Tx, name string, head int64, rows []Row, last *int64) error {
	var count int64
	var sum uint32
	err := tx.QueryRowContext(ctx, "SELECT checksum,count FROM _pebble_sync_buckets WHERE name=?", name).Scan(&sum, &count)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, "INSERT INTO _pebble_sync_buckets(name,source_head) VALUES (?,-1)", name); err != nil {
			return err
		}
	case err != nil:
		return err
	}
	previous := make(map[rowKey]bool, len(rows))
	for _, r := range rows {
		if r.Data != "" {
			continue
		}
		key := rowKey{r.Table, r.ID, r.Subkey}
		var exists bool
		err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM _pebble_sync_members_by_source WHERE bucket=? AND object_type=? AND object_id=? AND subkey=?)", name, r.Table, r.ID, r.Subkey).Scan(&exists)
		if err == nil {
			previous[key] = exists
		} else {
			return err
		}
	}
	appendOperation := func(op syncproto.Operation) error {
		*last = *last + 1
		sum += op.Checksum
		count++
		_, err := tx.ExecContext(ctx, "INSERT INTO _pebble_sync_operations(bucket,op_id,kind,object_type,object_id,subkey,data,checksum) VALUES (?,?,?,?,?,?,?,?)",
			name, *last, op.Kind, op.Table, op.RowID, op.Subkey, op.Data, op.Checksum)
		return err
	}
	for _, r := range rows {
		if r.Data == "" {
			continue
		}
		if r.Table == assetTable {
			var previousData string
			err := tx.QueryRowContext(ctx, "SELECT data FROM _pebble_sync_operations WHERE bucket=? AND object_type=? AND object_id=? AND subkey=? AND kind IN ('PUT','REMOVE') ORDER BY op_id DESC LIMIT 1", name, r.Table, r.ID, r.Subkey).Scan(&previousData)
			if err == nil && previousData == r.Data {
				continue
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if err := appendOperation(syncproto.Operation{Kind: "PUT", Table: r.Table, RowID: r.ID, Subkey: r.Subkey, Data: r.Data, Checksum: syncproto.PutChecksum(r.Table, r.ID, r.Data)}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO _pebble_sync_members_by_source VALUES (?,?,?,?) ON CONFLICT DO NOTHING", name, r.Table, r.ID, r.Subkey); err != nil {
			return err
		}
	}
	for _, r := range rows {
		key := rowKey{r.Table, r.ID, r.Subkey}
		if !previous[key] {
			continue
		}
		if err := appendOperation(syncproto.Operation{Kind: "REMOVE", Table: key.table, RowID: key.id, Subkey: key.subkey, Checksum: syncproto.DeleteChecksum(key.subkey)}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM _pebble_sync_members_by_source WHERE bucket=? AND object_type=? AND object_id=? AND subkey=?", name, key.table, key.id, key.subkey); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "UPDATE _pebble_sync_buckets SET source_head=?,checksum=?,count=? WHERE name=?", head, sum, count, name)
	return err
}

// RequestCheckpoint captures the committed source head on the same connection
// used to persist the monotonically increasing client request.
func (s *Store) RequestCheckpoint(ctx context.Context, principal, client string, id int64) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var accepted int64
	// Capture the source head inside the write statement. A separate SELECT
	// would leave a read snapshot that can no longer acquire the writer lock.
	err = tx.QueryRowContext(ctx, `INSERT INTO _pebble_sync_write_checkpoints(principal,client_id,request_id,source_head,requested_at,guard)
		VALUES (?,?,?,(`+sourceHeadSQL+`),?,(`+sourceGuardHeadSQL+`))
		ON CONFLICT(principal,client_id) DO UPDATE SET
		source_head=CASE WHEN excluded.request_id > request_id THEN excluded.source_head ELSE source_head END,
		guard=CASE WHEN excluded.request_id > request_id THEN excluded.guard ELSE guard END,
		request_id=excluded.request_id,requested_at=excluded.requested_at
		WHERE excluded.request_id >= request_id
		RETURNING request_id`, principal, client, id, time.Now().UnixMilli()).Scan(&accepted)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, "SELECT request_id FROM _pebble_sync_write_checkpoints WHERE principal=? AND client_id=?", principal, client).Scan(&accepted)
	}
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.notify()
	return accepted, nil
}

func (s *Store) pruneCheckpointRequests(ctx context.Context, cutoff time.Time) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM _pebble_sync_write_checkpoints
		WHERE requested_at < ?`, cutoff.UnixMilli())
	return err
}

func loadCheckpointTarget(ctx context.Context, tx *sql.Tx, principal, client string, sourceHead int64) (syncproto.Target, error) {
	var target syncproto.Target
	if err := tx.QueryRowContext(ctx, "SELECT last_op FROM _pebble_sync_state WHERE id=1").Scan(&target.LastOp); err != nil {
		return target, err
	}
	var write int64
	err := tx.QueryRowContext(ctx, "SELECT request_id FROM _pebble_sync_write_checkpoints WHERE principal=? AND client_id=? AND source_head<=? AND guard<=(SELECT guard FROM _pebble_sync_source_state WHERE id=1)", principal, client, sourceHead).Scan(&write)
	if err == nil {
		target.Write = &write
	} else if !errors.Is(err, sql.ErrNoRows) {
		return target, err
	}
	return target, nil
}

const pageSize = 1000
const chunkSizeBytes = 1 << 20

type operationChunk struct {
	syncproto.Data
	targetOp int64
}

func (s *Store) Page(ctx context.Context, bucket string, after, until int64) (syncproto.Data, error) {
	chunks, err := readBucketChunks(ctx, s.DB, bucket, after, until, pageSize)
	if len(chunks) != 0 {
		return chunks[0].Data, err
	}
	return emptyChunk(bucket, after).Data, err
}

func emptyChunk(bucket string, after int64) operationChunk {
	return operationChunk{Data: syncproto.Data{Bucket: bucket, After: after, Next: after, Operations: []syncproto.Operation{}}}
}

type bucketQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readBucketChunks(ctx context.Context, q bucketQuerier, bucket string, after, until int64, limit int) ([]operationChunk, error) {
	rows, err := q.QueryContext(ctx, `SELECT op_id,kind,object_type,object_id,subkey,data,checksum,target_op
		FROM _pebble_sync_operations WHERE bucket=? AND op_id>? AND op_id<=? ORDER BY op_id LIMIT ?`, bucket, after, until, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var chunks []operationChunk
	chunk := emptyChunk(bucket, after)
	size, count := 0, 0
	for rows.Next() {
		var op syncproto.Operation
		var target int64
		if err := rows.Scan(&op.ID, &op.Kind, &op.Table, &op.RowID, &op.Subkey, &op.Data, &op.Checksum, &target); err != nil {
			return nil, err
		}
		rowSize := len(op.Data)
		if len(chunk.Operations) != 0 && (size >= chunkSizeBytes || size+rowSize > chunkSizeBytes) {
			chunk.More = true
			chunks = append(chunks, chunk)
			chunk = emptyChunk(bucket, chunk.Next)
			size = 0
		}
		chunk.Operations = append(chunk.Operations, op)
		chunk.Next = op.ID
		chunk.targetOp = max(chunk.targetOp, target)
		count++
		size += rowSize
	}
	if count != 0 {
		chunk.More = count == limit
		chunks = append(chunks, chunk)
	}
	return chunks, rows.Err()
}

// Keep a recent window for diagnosis. The persisted checkpoint is the
// authoritative consumer position and changes newer than it are untouched.
func (s *Store) pruneCDC(ctx context.Context) error {
	const retainedChanges = 16384
	_, err := s.DB.ExecContext(ctx, `DELETE FROM turso_cdc WHERE change_id <= (
		SELECT source_head - ? FROM _pebble_sync_replica WHERE id=1 AND rebuild=0)`, retainedChanges)
	return err
}

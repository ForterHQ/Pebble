package syncserver

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"pebble/server/sync/streams"
)

// Other connections only see committed CDC rows. Turso appends the commit
// marker as the last row of every captured change transaction.
const sourceHeadSQL = "SELECT COALESCE(MAX(change_id),0) FROM turso_cdc"
const replayBatch = 2048

type replicaState struct {
	head, version, guard, schemaVersion int64
	digest, catalog                     string
	rebuild                             bool
}

type Replicator struct {
	store    *Store
	plan     *streams.Plan
	source   *sql.DB
	configID int64
	status   configStatus
}

func (r Replicator) run(ctx context.Context, logger *slog.Logger) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	retention := time.NewTicker(30 * time.Second)
	defer retention.Stop()
	for ctx.Err() == nil {
		changed := r.store.watchSource()
		more, err := r.replicateConfig(ctx)
		if err != nil && ctx.Err() == nil {
			logger.Warn("同步复制失败", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
		if more && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-ticker.C:
		case <-retention.C:
			if r.status == active {
				err := errors.Join(r.store.pruneCDC(ctx), r.store.terminateStoppedConfigs(ctx))
				if err != nil && ctx.Err() == nil {
					logger.Warn("同步复制清理失败", "error", err)
				}
			}
		}
	}
}

func (r Replicator) replicateConfig(ctx context.Context) (bool, error) {
	r.store.replicationChecks.Add(1)
	tx, err := r.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	config, err := readConfig(ctx, tx, r.status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if r.status == active && config.Status == errored {
		return false, r.store.recoverActiveConfig(ctx, config.ID, nil)
	}
	r.configID = config.ID
	r.plan, err = r.store.planForConfig(config, r.status)
	if err != nil {
		return false, err
	}
	if r.status == active && config.Digest != r.plan.Digest {
		return false, r.store.recoverActiveConfig(ctx, config.ID, nil)
	}
	more, err := r.replicate(ctx)
	if err != nil && r.status == processing && ctx.Err() == nil {
		err = errors.Join(err, r.store.recordConfigError(ctx, r.configID, err))
	}
	return more, err
}

func (r Replicator) replicate(ctx context.Context) (bool, error) {
	source := r.source
	if source == nil {
		source = r.store.DB
	}
	tx, err := source.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var head int64
	if err := tx.QueryRowContext(ctx, sourceHeadSQL).Scan(&head); err != nil {
		return false, err
	}
	previous, err := loadReplicaState(ctx, tx)
	if err != nil {
		return false, err
	}
	var pending syncConfig
	if r.configID != 0 {
		current, err := readConfig(ctx, tx, r.status)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if current.ID != r.configID || current.Status != r.status {
			return false, nil
		}
		pending = current
	}
	full := r.status == processing || previous.rebuild || previous.digest != r.plan.Digest || head < previous.head || previous.catalog == ""
	var guard, schemaVersion int64
	if err := tx.QueryRowContext(ctx, sourceGuardHeadSQL).Scan(&guard); err != nil {
		return false, err
	}
	if err := tx.QueryRowContext(ctx, sourceSchemaVersionSQL).Scan(&schemaVersion); err != nil {
		return false, err
	}
	if !full && previous.head == head && previous.guard == guard && previous.schemaVersion == schemaVersion {
		return false, nil
	}
	relations, err := r.sourceRelations(ctx, tx)
	if err != nil {
		return false, err
	}
	installed, catalog, err := installSourceGuards(ctx, tx, relations)
	if err != nil {
		return false, err
	}
	if installed {
		if err := tx.QueryRowContext(ctx, sourceSchemaVersionSQL).Scan(&schemaVersion); err != nil {
			return false, err
		}
	}
	var deployment *incrementalDeployment
	if r.status == processing {
		deployment, err = r.incrementalDeployment(ctx, tx, pending, previous, head)
		if err != nil {
			return false, err
		}
		if deployment != nil && (previous.head != head || previous.guard != guard) {
			// Reused definitions must cover the same source snapshot as new ones.
			return false, tx.Commit()
		}
	}
	if !full {
		full = installed || guard < previous.guard
		if !full && guard != previous.guard {
			full, err = guardUncaptured(ctx, tx, previous, catalog)
			if err != nil {
				return false, err
			}
		}
	}
	var schemas map[string][]sourceSchema
	if !full && previous.head < head {
		var present bool
		err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM turso_cdc WHERE change_id=?)", previous.head+1).Scan(&present)
		if err != nil {
			return false, err
		}
		full = !present
		if !full {
			schemas, full, err = r.sourceSchemas(ctx, tx, previous.head, relations)
			if err != nil {
				return false, err
			}
		}
	}
	if !full && previous.catalog != catalog {
		full, err = uncoveredSourceSchema(previous.catalog, catalog, schemas)
		if err != nil {
			return false, err
		}
	}
	target := replicaState{head: head, version: previous.version, digest: r.plan.Digest,
		guard: guard, catalog: catalog, schemaVersion: schemaVersion}
	if deployment != nil {
		delta := r
		delta.plan = deployment.delta
		relations, err = delta.sourceRelations(ctx, tx)
		if err != nil {
			return false, err
		}
		full = false
	} else if full {
		target.version++
	}
	for name, relation := range relations {
		columns := relation.columns
		if history := schemas[name]; len(history) != 0 && !full {
			columns = history[0].before
		}
		relation.prepare(columns)
	}
	batch := replicaBatch{replicaChanges: newReplicaChanges(), snapshot: tx}
	switch {
	case full || deployment != nil:
		if err := batch.baseline(ctx, tx, target.version, relations, r.status == active); err != nil {
			if ctx.Err() == nil && r.status != processing {
				err = errors.Join(err, r.recoverReplica(ctx, tx, previous, err))
			}
			return false, err
		}
		for _, relation := range relations {
			if len(relation.eventQueries) > 0 {
				if err := batch.snapshotEvents(ctx, tx, relation.eventQueries); err != nil {
					return false, err
				}
			}
		}
	case previous.head < head:
		target.head, err = batch.replay(ctx, tx, previous.head, head, target.version, relations, schemas)
		if err != nil {
			if errors.Is(err, errCDCGap) {
				// The next run takes a new baseline if the CDC sequence was pruned.
				return false, r.recoverReplica(ctx, tx, previous, err)
			}
			return false, err
		}
	}
	if target.head < head {
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(id),?) FROM turso_cdc WHERE change_id>? AND change_id<=? AND table_name='_pebble_sync_capture_guard' AND change_type=1",
			previous.guard, previous.head, target.head).Scan(&target.guard); err != nil {
			return false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return false, err
	}
	return target.head < head, r.store.publishConfigReplica(ctx, previous, target, full, batch, r.configID, r.status, deployment)
}

func (r Replicator) recoverReplica(ctx context.Context, tx *sql.Tx, previous replicaState, failure error) error {
	if err := tx.Rollback(); err != nil {
		return err
	}
	if r.configID != 0 && r.status == active {
		return r.store.recoverActiveConfig(ctx, r.configID, failure)
	}
	_, err := r.store.DB.ExecContext(ctx, "UPDATE _pebble_sync_replica SET rebuild=1 WHERE id=1 AND version=? AND source_head=?",
		previous.version, previous.head)
	if err == nil {
		r.store.notify()
	}
	return err
}

type sourceProjection struct {
	files         map[string]streams.Column
	source, table string
	streams.Projection
}

type lookupProjection struct {
	index string
	streams.IndexProjection
}

type lookupGroup struct{ index, key, id string }

type replicaChanges struct {
	buckets map[string]map[rowKey]Row
	lookups map[lookupGroup][]string
	sources []string
}

func newReplicaChanges() replicaChanges {
	return replicaChanges{
		buckets: make(map[string]map[rowKey]Row),
		lookups: make(map[lookupGroup][]string),
	}
}

type replicaBatch struct {
	snapshot     *sql.Tx
	assetUpdates []string
	replicaChanges
	changes []replicaChanges
	events  []ReplicationEvent
}

func sourceTables(ctx context.Context, tx *sql.Tx, pattern string) ([]string, error) {
	if !strings.HasSuffix(pattern, "%") {
		return []string{pattern}, nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT name FROM sqlite_schema WHERE type='table' ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prefix := strings.TrimSuffix(pattern, "%")
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if strings.HasPrefix(name, prefix) && streams.IsSourceTable(name) {
			tables = append(tables, name)
		}
	}
	return tables, rows.Err()
}

func tableColumns(ctx context.Context, tx *sql.Tx, table string) ([]streams.Column, error) {
	var kind string
	if err := tx.QueryRowContext(ctx, "SELECT type FROM sqlite_schema WHERE name=? COLLATE NOCASE AND type IN ('table','view')", table).Scan(&kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if kind != "table" {
		return nil, fmt.Errorf("同步源 %s 必须是表", table)
	}
	rows, err := tx.QueryContext(ctx, `SELECT name,type,pk FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []streams.Column
	for rows.Next() {
		var c streams.Column
		if err := rows.Scan(&c.Name, &c.Type, &c.PrimaryKey); err != nil {
			return nil, err
		}
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	// An INTEGER PRIMARY KEY aliases rowid only when SQLite did not create
	// a separate primary-key index. CDC omits this alias from its record.
	for i := range columns {
		if columns[i].PrimaryKey != 1 || !strings.EqualFold(columns[i].Type, "INTEGER") {
			continue
		}
		err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM pragma_index_list(?) WHERE origin='pk')`, table).
			Scan(&columns[i].RowIDAlias)
		if err != nil {
			return nil, err
		}
		break
	}
	if err := annotateClientColumns(ctx, tx, table, columns); err != nil {
		return nil, err
	}
	return columns, nil
}

func annotateClientColumns(ctx context.Context, tx *sql.Tx, table string, columns []streams.Column) error {
	var hasCollections bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='_collections' AND type='table')").Scan(&hasCollections); err != nil || !hasCollections {
		return err
	}
	var fields, collectionType string
	var system bool
	err := tx.QueryRowContext(ctx, "SELECT fields,type,system FROM _collections WHERE name=? COLLATE NOCASE", table).Scan(&fields, &collectionType, &system)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var schema []struct {
		ID            string
		Protected     bool
		RelationCount bool
		Name          string
		Type          string
		ValueType     string
		MaxSelect     int
		Hidden        bool
		CollectionID  string `json:"collectionId"`
	}
	if err := json.Unmarshal([]byte(fields), &schema); err != nil {
		return err
	}
	for _, field := range schema {
		var logicalType string
		switch field.Type {
		case "select":
			if field.ValueType == "int" || field.ValueType == "text" {
				logicalType = "enum_" + field.ValueType
				if field.MaxSelect > 1 {
					logicalType += "_array"
				}
			}
		case "bool", "json", "relation":
			logicalType = field.Type
			if field.Type == "relation" && field.MaxSelect > 1 {
				logicalType += "_array"
			}
		case "file":
			logicalType = "file"
			if field.MaxSelect > 1 {
				logicalType = "file_array"
			}
		case "date", "autodate":
			logicalType = "date"
		case "geoPoint":
			logicalType = "geo"
		}
		for i := range columns {
			if columns[i].Name != field.Name {
				continue
			}
			columns[i].LogicalType = logicalType
			if field.Type == "file" && !field.Hidden {
				columns[i].FileID = field.ID
				columns[i].FileProtected = field.Protected
			}
			if field.Type == "relation" {
				columns[i].RelationTarget = field.CollectionID
				columns[i].RelationMany = field.MaxSelect > 1
			}
			columns[i].ClientWritable = !system && collectionType == "base" && table != "users" &&
				field.Name != "id" && field.Name != CreatedByField && !field.Hidden &&
				field.Type != "password" && field.Type != "autodate" && !field.RelationCount
			break
		}
	}
	return nil
}

func (b replicaBatch) baseline(ctx context.Context, tx *sql.Tx, version int64, relations map[string]*sourceRelation, allowMissingColumns bool) error {
	for _, relation := range relations {
		if len(relation.projections)+len(relation.lookups) == 0 {
			continue
		}
		source := streams.Projection{Table: relation.table, Columns: relation.columns}
		err := scanSourceRows(ctx, tx, source, func(values []any) error {
			key, err := sourceRowKey(source.Table, source.Columns, values)
			if err != nil {
				return err
			}
			for _, p := range relation.projections {
				if err := b.project(ctx, p, version, key, values); err != nil && (!allowMissingColumns || !missingSourceColumn(ctx, err)) {
					return err
				}
			}
			for _, p := range relation.lookups {
				if err := b.index(ctx, p, key, values); err != nil && (!allowMissingColumns || !missingSourceColumn(ctx, err)) {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

var errCDCGap = errors.New("Turso CDC sequence has a gap")

type sourceEvent struct {
	id, transaction, rowID int64
	table                  string
	kind                   int
	before, after          []byte
}

func (b *replicaBatch) replay(ctx context.Context, tx *sql.Tx, after, head, version int64,
	relations map[string]*sourceRelation, schemas map[string][]sourceSchema) (int64, error) {
	// Finish on a commit marker even when a single transaction exceeds the
	// normal batch size. All operations and this cursor are published together.
	var end int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(
		(SELECT MAX(change_id) FROM turso_cdc WHERE change_type=2 AND change_id>? AND change_id<=?),
		(SELECT MIN(change_id) FROM turso_cdc WHERE change_type=2 AND change_id>?),
		0)`, after, after+replayBatch, after).Scan(&end)
	if err != nil {
		return after, err
	}
	if end == 0 || end > head {
		return after, errCDCGap
	}
	rows, err := tx.QueryContext(ctx, `SELECT change_id,change_txn_id,change_type,
		COALESCE(table_name,''),COALESCE(id,0),before,after FROM turso_cdc WHERE change_id>? AND change_id<=? ORDER BY change_id`, after, end)
	if err != nil {
		return after, err
	}
	defer rows.Close()
	cursor, transaction := after, int64(0)
	var events []sourceEvent
	for rows.Next() {
		var event sourceEvent
		if err := rows.Scan(&event.id, &event.transaction, &event.kind, &event.table, &event.rowID, &event.before, &event.after); err != nil {
			return after, err
		}
		if event.id != cursor+1 || event.transaction <= 0 ||
			(transaction != 0 && transaction != event.transaction) {
			return after, errCDCGap
		}
		cursor, transaction = event.id, event.transaction
		event.table = strings.ToLower(event.table)
		if event.kind == 2 {
			transaction = 0
			continue
		}
		if event.table == assetTable && event.before != nil && event.after != nil {
			if err := b.trackAssetUpdate(event); err != nil {
				return after, err
			}
		}
		if relations[event.table] != nil {
			events = append(events, event)
		}
	}
	if err := rows.Err(); err != nil {
		return after, err
	}
	if err := rows.Close(); err != nil {
		return after, err
	}
	if cursor != end || transaction != 0 {
		return after, errCDCGap
	}
	for _, event := range events {
		// Each record replaces the persisted memberships of its source row.
		b.replicaChanges = newReplicaChanges()
		relation := relations[event.table]
		history := schemas[event.table]
		for len(history) != 0 && event.id > history[0].position {
			relation.prepare(history[0].after)
			history = history[1:]
		}
		schemas[event.table] = history
		if err := b.change(ctx, version, event, relation.projections, relation.lookups, relation.eventQueries); err != nil {
			if errors.Is(err, errRecord) {
				return after, errCDCGap
			}
			return after, err
		}
		if len(b.buckets) != 0 || len(b.lookups) != 0 || len(b.sources) != 0 {
			b.changes = append(b.changes, b.replicaChanges)
		}
	}
	b.replicaChanges = replicaChanges{}
	return end, nil
}

func (b *replicaBatch) change(ctx context.Context, version int64, event sourceEvent,
	projections []sourceProjection, lookups []lookupProjection, eventQueries []eventProjection) error {
	var source streams.Projection
	switch {
	case len(projections) != 0:
		source = projections[0].Projection
	case len(lookups) != 0:
		source = lookups[0].Projection
	default:
		source = eventQueries[0].Projection
	}
	columns := source.Columns
	var images [2]eventImage
	for i, image := range [][]byte{event.before, event.after} {
		if image == nil {
			continue
		}
		values, err := decodeRecord(image)
		if err != nil || len(values) != len(columns) {
			return errRecord
		}
		for j, column := range columns {
			if values[j] == nil && column.RowIDAlias {
				values[j] = event.rowID
			}
		}
		values = append(values, event.rowID)
		images[i] = eventImage{columns, values}
		key, err := sourceRowKey(source.Table, columns, values)
		if err != nil {
			return err
		}
		if i == 0 && len(projections)+len(lookups) > 0 {
			b.sources = append(b.sources, key)
		}
		if i == 0 {
			continue
		}
		for _, p := range projections {
			if err := b.project(ctx, p, version, key, values); err != nil && !missingSourceColumn(ctx, err) {
				return err
			}
		}
		for _, p := range lookups {
			if err := b.index(ctx, p, key, values); err != nil && !missingSourceColumn(ctx, err) {
				return err
			}
		}
	}
	if len(eventQueries) == 0 {
		return nil
	}
	op := "UPDATE"
	if event.before == nil {
		op = "INSERT"
	} else if event.after == nil {
		op = "DELETE"
	}
	return b.collectEvents(ctx, eventQueries, op, images[0], images[1])
}

// Key a replica row by its ordered primary key. If a key is incomplete,
// use the physical row ID in a separate namespace.
func sourceRowKey(table string, columns []streams.Column, values []any) (string, error) {
	positions := make([]int, 0, len(columns))
	for i, column := range columns {
		if column.PrimaryKey != 0 {
			positions = append(positions, i)
		}
	}
	slices.SortFunc(positions, func(a, b int) int {
		return cmp.Compare(columns[a].PrimaryKey, columns[b].PrimaryKey)
	})
	type keyColumn struct {
		Name  string
		Type  string
		Value any
	}
	identity := make([]keyColumn, 0, len(positions))
	for _, i := range positions {
		if values[i] == nil {
			identity = nil
			break
		}
		value := values[i]
		part := keyColumn{Name: columns[i].Name, Type: fmt.Sprintf("%T", value), Value: value}
		if number, ok := value.(float64); ok {
			part.Value = math.Float64bits(number)
		}
		identity = append(identity, part)
	}
	var rowID any
	if len(identity) == 0 {
		rowID = values[len(columns)]
		if rowID == nil {
			return "", fmt.Errorf("Turso source table %q has no accessible rowid or complete primary key", table)
		}
	}
	payload, err := json.Marshal(struct {
		Key   []keyColumn
		RowID any
	}{identity, rowID})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return strings.ToLower(table) + "/" + hex.EncodeToString(sum[:]), nil
}

func (b replicaBatch) project(ctx context.Context, projection sourceProjection, version int64, subkey string, args []any) error {
	rows, err := projection.Evaluate(ctx, args)
	if err != nil {
		return reportProjectionError(ctx, projection.Table, "data", err)
	}
	defer rows.Close()
	type entry struct {
		bucket string
		row    Row
	}
	var evaluated []entry
	for rows.Next() {
		key, id, data, err := projection.Scan(rows)
		if err != nil {
			return fmt.Errorf("project table %s: %w", projection.table, err)
		}
		if data == "" {
			continue
		}
		evaluated = append(evaluated, entry{
			bucket: streams.BucketName(version, projection.source, key),
			row:    Row{Table: projection.table, ID: id, Data: data, Subkey: subkey},
		})
	}
	if err := rows.Err(); err != nil {
		return reportProjectionError(ctx, projection.Table, "data", err)
	}
	for _, entry := range evaluated {
		name, row := entry.bucket, entry.row
		members := b.buckets[name]
		if members == nil {
			members = make(map[rowKey]Row)
			b.buckets[name] = members
		}
		members[rowKey{row.Table, row.ID, row.Subkey}] = row
		if len(projection.files) > 0 {
			if err := projectAssets(ctx, b.snapshot, projection, row, args, members); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b replicaBatch) index(ctx context.Context, projection lookupProjection, sourceKey string, args []any) error {
	rows, err := projection.Evaluate(ctx, args)
	if err != nil {
		return reportProjectionError(ctx, projection.Table, "parameter", err)
	}
	defer rows.Close()
	evaluated := make(map[lookupGroup][]string)
	for rows.Next() {
		key, value, err := projection.Scan(rows)
		if err != nil {
			return fmt.Errorf("parameter index %s: %w", projection.index, err)
		}
		if key != "" {
			group := lookupGroup{projection.index, key, sourceKey}
			evaluated[group] = append(evaluated[group], value)
		}
	}
	if err := rows.Err(); err != nil {
		return reportProjectionError(ctx, projection.Table, "parameter", err)
	}
	for group, values := range evaluated {
		b.lookups[group] = append(b.lookups[group], values...)
	}
	return nil
}

// A valid active query can lose a column when the source schema changes.
func missingSourceColumn(ctx context.Context, err error) bool {
	if !strings.Contains(err.Error(), "no such column:") {
		return false
	}
	slog.WarnContext(ctx, "同步投影引用了不存在的源字段", "error", err)
	return true
}

func reportProjectionError(ctx context.Context, table, kind string, err error) error {
	if cause, ok := streams.ExpressionError(err); ok {
		slog.ErrorContext(ctx, "同步查询执行失败", "table", table, "query_type", kind, "error", cause)
		return nil
	}
	return fmt.Errorf("evaluate %s query on %s: %w", kind, table, err)
}

func sortedMembers(members map[rowKey]Row) []Row {
	rows := make([]Row, 0, len(members))
	for _, row := range members {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Table != rows[j].Table {
			return rows[i].Table < rows[j].Table
		}
		if rows[i].ID != rows[j].ID {
			return rows[i].ID < rows[j].ID
		}
		return rows[i].Subkey < rows[j].Subkey
	})
	return rows
}

func sortedLookupGroups(lookups map[lookupGroup][]string) []lookupGroup {
	keys := make([]lookupGroup, 0, len(lookups))
	for key := range lookups {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b lookupGroup) int {
		return cmp.Or(cmp.Compare(a.index, b.index), cmp.Compare(a.key, b.key), cmp.Compare(a.id, b.id))
	})
	return keys
}

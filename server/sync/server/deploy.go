package syncserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"pebble/server/sync/streams"
)

type configStatus string

const (
	processing configStatus = "PROCESSING"
	active     configStatus = "ACTIVE"
	errored    configStatus = "ERRORED"
	stopped    configStatus = "STOP"
	terminated configStatus = "TERMINATED"
)

const createConfigsSQL = `CREATE TABLE IF NOT EXISTS _pebble_sync_sync_configs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	status TEXT NOT NULL CHECK(status IN ('PROCESSING','ACTIVE','ERRORED','STOP','TERMINATED')),
	digest TEXT NOT NULL,
	content TEXT NOT NULL,
	rule_mapping TEXT NOT NULL DEFAULT '',
	last_error TEXT,
	last_error_at TEXT
)`

var (
	errNoActiveConfig = errors.New("当前环境尚未发布同步规则")
	errConfigBusy     = errors.New("同步规则正在发布，请稍后重试")
)

type syncConfig struct {
	ID      int64
	Status  configStatus
	Digest  string
	Content string
	Mapping string `db:"rule_mapping"`
}

func (s *Store) recordConfigError(ctx context.Context, id int64, failure error) error {
	_, err := s.DB.ExecContext(ctx, "UPDATE _pebble_sync_sync_configs SET last_error=?,last_error_at=? WHERE id=? AND status=?",
		failure.Error(), time.Now().UTC().Format(time.RFC3339Nano), id, processing)
	return err
}

func (c syncConfig) slotName() string {
	return "pebble_" + strconv.FormatInt(c.ID, 10)
}

func readConfig(ctx context.Context, tx *sql.Tx, status configStatus) (c syncConfig, err error) {
	query := "SELECT id,status,digest,content,rule_mapping FROM _pebble_sync_sync_configs WHERE status=?"
	args := []any{status}
	if status == active {
		query += " OR status=?"
		args = append(args, errored)
	}
	err = tx.QueryRowContext(ctx, query, args...).Scan(&c.ID, &c.Status, &c.Digest, &c.Content, &c.Mapping)
	return
}

// Recovery stages a new generation while the last published data remains
// available. A newer deployment takes precedence over an errored generation.
func (s *Store) recoverActiveConfig(ctx context.Context, id int64, failure error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := readConfig(ctx, tx, active)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || current.ID != id {
		return err
	}
	_, err = readConfig(ctx, tx, processing)
	if errors.Is(err, sql.ErrNoRows) {
		plan, err := streams.Compile([]byte(current.Content))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO _pebble_sync_sync_configs(status,digest,content) VALUES (?,?,?)",
			processing, plan.Digest, current.Content); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if failure != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE _pebble_sync_sync_configs SET status=?,last_error=?,last_error_at=? WHERE id=?",
			errored, failure.Error(), time.Now().UTC().Format(time.RFC3339Nano), current.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func compileConfig(ctx context.Context, tx *sql.Tx, content []byte) (*streams.Plan, error) {
	plan, err := streams.Compile(content)
	if err != nil {
		return nil, err
	}
	modelShapes := map[string]map[string]streams.Column{}
	patterns := make(map[string]bool, len(plan.Tables)+len(plan.Indexes)+len(plan.Events))
	for key := range plan.Tables {
		patterns[key] = true
	}
	for key := range plan.Indexes {
		patterns[key] = true
	}
	for key := range plan.Events {
		patterns[key] = true
	}
	for _, pattern := range slices.Sorted(maps.Keys(patterns)) {
		tables, err := sourceTables(ctx, tx, pattern)
		if err != nil {
			return nil, err
		}
		for _, table := range tables {
			columns, err := tableColumns(ctx, tx, table)
			if err != nil {
				return nil, err
			}
			if len(columns) == 0 {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("同步源表 %s 尚未创建", table))
				continue
			}
			validate := func(projection streams.Projection) error {
				if err := projection.Validate(ctx); err != nil {
					return fmt.Errorf("%s 的同步查询与 Turso 表结构不匹配：%w", table, err)
				}
				return nil
			}
			for _, query := range plan.Tables[pattern] {
				name := query.OutputTableFor(table)
				shape := query.ProjectedColumns(columns)
				if old, ok := modelShapes[name]; ok {
					partial := len(old) != len(shape)
					for field, c := range shape {
						prior, exists := old[field]
						if !exists {
							partial = true
							continue
						}
						if prior.LogicalType != c.LogicalType || clientColumnType(prior) != clientColumnType(c) || prior.RelationTarget != c.RelationTarget {
							return nil, fmt.Errorf("同步字段 %s.%s 在不同规则中类型或关联目标不一致", name, field)
						}
					}
					if partial {
						plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s 的不同投影仅将共有字段导出为完整模型", name))
					}
				} else {
					modelShapes[name] = shape
				}
				if err := validate(query.Projection(table, columns)); err != nil {
					return nil, err
				}
			}
			for _, index := range plan.Indexes[pattern] {
				if err := validate(index.Projection(table, columns).Projection); err != nil {
					return nil, err
				}
			}
			for _, event := range plan.Events[pattern] {
				if err := validate(event.Projection(table, columns)); err != nil {
					return nil, err
				}
			}
		}
	}
	return plan, nil
}

// stageConfig persists an admitted config while leaving the active snapshot available.
func (s *Store) stageConfig(ctx context.Context, input []byte, reprocess bool) (syncConfig, error) {
	return s.stageConfigWithSchema(ctx, input, reprocess, nil)
}

func (s *Store) stageConfigWithSchema(ctx context.Context, input []byte, reprocess bool, schema *clientSchema) (syncConfig, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return syncConfig{}, err
	}
	defer tx.Rollback()
	if err := reserveConfigWriter(ctx, tx); err != nil {
		return syncConfig{}, err
	}
	config, err := stageConfigTx(ctx, tx, input, reprocess, schema)
	if err != nil {
		return syncConfig{}, err
	}
	if err := tx.Commit(); err != nil {
		return syncConfig{}, err
	}
	s.notifySource()
	return config, nil
}

// Take Turso's writer lock before loading the configuration snapshot. Upgrading
// a read transaction after another connection publishes can fail with BUSY.
func reserveConfigWriter(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "UPDATE _pebble_sync_state SET last_op=last_op WHERE id=1")
	return err
}

func stageConfigTx(ctx context.Context, tx *sql.Tx, input []byte, reprocess bool, schema *clientSchema) (syncConfig, error) {
	current, err := readConfig(ctx, tx, active)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return syncConfig{}, err
	}
	next, err := readConfig(ctx, tx, processing)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return syncConfig{}, err
	}
	if reprocess {
		if next.ID != 0 {
			return syncConfig{}, errConfigBusy
		}
		if current.ID == 0 {
			return syncConfig{}, errNoActiveConfig
		}
		input = []byte(current.Content)
	}
	plan, err := compileConfig(ctx, tx, input)
	if err != nil {
		return syncConfig{}, &configValidationError{err}
	}
	if err := validateClientSchema(ctx, tx, plan, schema); err != nil {
		return syncConfig{}, &configValidationError{err}
	}
	if next.Digest == plan.Digest {
		return next, nil
	}
	if next.ID != 0 {
		if _, err := tx.ExecContext(ctx, "UPDATE _pebble_sync_sync_configs SET status=? WHERE id=?", stopped, next.ID); err != nil {
			return syncConfig{}, err
		}
	}
	if !reprocess && current.Status == active && current.Digest == plan.Digest {
		return current, nil
	}
	next = syncConfig{Digest: plan.Digest, Content: string(input)}
	err = tx.QueryRowContext(ctx, "INSERT INTO _pebble_sync_sync_configs(status,digest,content) VALUES (?,?,?) RETURNING id",
		processing, next.Digest, next.Content).Scan(&next.ID)
	if err != nil {
		return syncConfig{}, err
	}
	return next, nil
}

type configValidationError struct{ error }

func (s *Store) cancelProcessingConfig(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, "UPDATE _pebble_sync_sync_configs SET status=? WHERE status=?", stopped, processing)
	return err
}

func (s *Store) terminateStoppedConfigs(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, "UPDATE _pebble_sync_sync_configs SET status=? WHERE status=?", terminated, stopped)
	return err
}

type configPlan struct {
	id              int64
	digest, mapping string
	plan            *streams.Plan
}

func (s *Store) planForConfig(config syncConfig, status configStatus) (*streams.Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cached := s.activePlan
	if status == processing {
		cached = s.processingPlan
	}
	if cached.id == config.ID && cached.digest == config.Digest && cached.mapping == config.Mapping && cached.plan != nil {
		return cached.plan, nil
	}

	plan, err := streams.Compile([]byte(config.Content))
	if err != nil {
		return nil, fmt.Errorf("compile persisted sync config %d: %w", config.ID, err)
	}
	if config.Mapping != "" {
		var mapping streams.RuleMapping
		if err := json.Unmarshal([]byte(config.Mapping), &mapping); err != nil {
			return nil, fmt.Errorf("read sync config %d mappings: %w", config.ID, err)
		}
		plan.ApplyRuleMapping(mapping)
	}
	cached = configPlan{id: config.ID, digest: config.Digest, mapping: config.Mapping, plan: plan}
	if status == processing {
		s.processingPlan = cached
	} else {
		s.activePlan = cached
	}
	return plan, nil
}

type incrementalDeployment struct {
	delta                          *streams.Plan
	mapping                        string
	retiredBuckets, retiredIndexes []string
}

func (r Replicator) incrementalDeployment(ctx context.Context, tx *sql.Tx, pending syncConfig, previous replicaState, head int64) (*incrementalDeployment, error) {
	if previous.rebuild || previous.catalog == "" || head < previous.head || pending.Digest != r.plan.Digest {
		return nil, nil
	}
	published, err := readConfig(ctx, tx, active)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Reprocessing the same definition and recovering a failed replica take
	// a fresh baseline in a new generation.
	if published.Status != active || published.Digest != previous.digest || published.Digest == pending.Digest {
		return nil, nil
	}
	activePlan, err := r.store.planForConfig(published, active)
	if err != nil {
		return nil, err
	}
	if activePlan.Digest != published.Digest {
		return nil, nil
	}
	mapping, delta := r.plan.IncrementalDefinitions(activePlan, "#"+strconv.FormatInt(pending.ID, 10))
	data, err := json.Marshal(mapping)
	if err != nil {
		return nil, err
	}
	oldBuckets, oldIndexes := activePlan.StorageDefinitions()
	return &incrementalDeployment{delta: delta, mapping: string(data),
		retiredBuckets: retiredDefinitions(oldBuckets, mapping.Buckets),
		retiredIndexes: retiredDefinitions(oldIndexes, mapping.Parameters)}, nil
}

func retiredDefinitions(previous []string, current map[string]string) []string {
	retained := make(map[string]bool, len(current))
	for _, name := range current {
		retained[name] = true
	}
	var retired []string
	for _, name := range previous {
		if !retained[name] {
			retired = append(retired, name)
		}
	}
	return retired
}

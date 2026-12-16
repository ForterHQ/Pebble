package syncserver

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pebble/pebble/core"

	"pebble/server/sync/streams"
)

type diagnosticError struct {
	Level   string `json:"level"`
	Message string `json:"message"`
	Time    string `json:"ts"`
}

type diagnosticsConnection struct {
	ID          string            `json:"id"`
	Tag         string            `json:"tag"`
	Slot        string            `json:"slot_name"`
	Initialized bool              `json:"snapshot_ready"`
	LastHead    string            `json:"source_cursor,omitempty"`
	Tables      []diagnosticTable `json:"tables"`
}

type diagnosticTable struct {
	Schema           string            `json:"schema"`
	Name             string            `json:"name"`
	Pattern          string            `json:"pattern,omitempty"`
	DataQueries      bool              `json:"data_queries"`
	ParameterQueries bool              `json:"parameter_queries"`
	ReplicationID    []string          `json:"source_key_columns"`
	Errors           []diagnosticError `json:"errors"`
}

func diagnoseTables(ctx context.Context, tx *sql.Tx, plan *streams.Plan, now string) ([]diagnosticTable, error) {
	patterns := make(map[string]bool)
	for table := range plan.Tables {
		patterns[table] = true
	}
	for table := range plan.Indexes {
		patterns[table] = true
	}
	for table := range plan.Events {
		patterns[table] = true
	}
	sorted := make([]string, 0, len(patterns))
	for pattern := range patterns {
		sorted = append(sorted, pattern)
	}
	sort.Strings(sorted)
	result := []diagnosticTable{}
	for _, pattern := range sorted {
		matched, err := sourceTables(ctx, tx, pattern)
		if err != nil {
			return nil, err
		}
		wildcard := strings.HasSuffix(pattern, "%")
		if len(matched) == 0 {
			matched = []string{strings.TrimSuffix(pattern, "%")}
		}
		for _, table := range matched {
			info := diagnosticTable{
				Schema: "main", Name: table, ReplicationID: []string{}, Errors: []diagnosticError{},
				DataQueries: len(plan.Tables[pattern]) > 0, ParameterQueries: len(plan.Indexes[pattern]) > 0,
			}
			if wildcard {
				info.Pattern = pattern
			}
			columns, err := tableColumns(ctx, tx, table)
			switch {
			case err != nil:
				info.Errors = append(info.Errors, diagnosticError{Level: "fatal", Message: err.Error(), Time: now})
			case len(columns) == 0:
				info.Errors = append(info.Errors, diagnosticError{Level: "warning", Message: "No Turso source table matches " + pattern, Time: now})
			default:
				keys := make([]string, 0)
				for _, column := range columns {
					if column.PrimaryKey > 0 {
						keys = append(keys, column.Name)
					}
				}
				if len(keys) == 0 {
					keys = append(keys, "rowid")
				}
				info.ReplicationID = keys
			}
			result = append(result, info)
		}
	}
	return result, nil
}

type replicationDiagnostics struct {
	Content     *string                 `json:"content,omitempty"`
	Connections []diagnosticsConnection `json:"connections"`
	Errors      []diagnosticError       `json:"errors"`
}

func (s *Store) diagnostics(ctx context.Context, tx *sql.Tx, status configStatus, includeContent bool) (*replicationDiagnostics, error) {
	config, err := readConfig(ctx, tx, status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plan, err := s.planForConfig(config, status)
	if err != nil {
		return nil, err
	}
	result := &replicationDiagnostics{Errors: []diagnosticError{}}
	if includeContent {
		result.Content = &config.Content
	}
	connection := diagnosticsConnection{ID: "default", Tag: "default", Slot: config.slotName()}
	if status == active {
		state, err := loadReplicaState(ctx, tx)
		if err != nil {
			return nil, err
		}
		connection.Initialized = !state.rebuild
		connection.LastHead = strconv.FormatInt(state.head, 10)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	connection.Tables, err = diagnoseTables(ctx, tx, plan, now)
	if err != nil {
		return nil, err
	}
	for _, table := range connection.Tables {
		result.Errors = append(result.Errors, table.Errors...)
	}
	result.Connections = []diagnosticsConnection{connection}
	for _, warning := range plan.Warnings {
		result.Errors = append(result.Errors, diagnosticError{Level: "warning", Message: warning, Time: now})
	}
	var message, when sql.NullString
	if err := tx.QueryRowContext(ctx, "SELECT last_error,last_error_at FROM _pebble_sync_sync_configs WHERE id=?", config.ID).Scan(&message, &when); err != nil {
		return nil, err
	}
	if message.Valid {
		result.Errors = append(result.Errors, diagnosticError{Level: "fatal", Message: message.String, Time: when.String})
	}
	return result, nil
}

func (s *Store) getDiagnostics(re *core.RequestEvent, input []byte, configuredErr error) error {
	var request struct {
		IncludeContent bool `json:"include_rule_yaml"`
	}
	if err := decodeBody(re, &request, true); err != nil {
		return re.BadRequestError("Invalid diagnostics request", err)
	}
	ctx := re.Request.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := s.diagnostics(ctx, tx, active, request.IncludeContent)
	if err != nil {
		return err
	}
	next, err := s.diagnostics(ctx, tx, processing, request.IncludeContent)
	if err != nil {
		return err
	}
	if configuredErr != nil {
		next = &replicationDiagnostics{
			Connections: []diagnosticsConnection{},
			Errors: []diagnosticError{{
				Level: "fatal", Message: configuredErr.Error(), Time: time.Now().UTC().Format(time.RFC3339Nano),
			}},
		}
		if request.IncludeContent {
			content := string(input)
			next.Content = &content
		}
	}
	source := "api"
	if input != nil {
		source = "config"
	}
	version := "(devel)"
	if info, ok := debug.ReadBuildInfo(); ok {
		version = info.Main.Version
	}
	response := map[string]any{
		"service":            map[string]string{"version": version},
		"connections":        []map[string]any{{"id": "default", "connected": true, "uri": "turso:main", "errors": []diagnosticError{}}},
		"sync_config_source": source,
	}
	var sourceHead, replicaHead, bucketHead int64
	if err := tx.QueryRowContext(ctx, "SELECT ("+sourceHeadSQL+"),source_head,last_op FROM _pebble_sync_replica,_pebble_sync_state").Scan(
		&sourceHead, &replicaHead, &bucketHead); err != nil {
		return err
	}
	dbStats := s.DB.Stats()
	response["pebble"] = map[string]any{
		"source_head": sourceHead, "replica_head": replicaHead, "bucket_head": bucketHead,
		"pending_cdc_positions": max(0, sourceHead-replicaHead),
		"active_streams":        s.activeStreams.Load(), "checkpoint_checks": s.checkpointChecks.Load(),
		"replication_checks":  s.replicationChecks.Load(),
		"database_wait_count": dbStats.WaitCount, "database_wait_ms": dbStats.WaitDuration.Milliseconds(),
	}
	if current != nil {
		response["published_rules"] = current
	}
	if next != nil {
		response["pending_rules"] = next
	}
	return re.JSON(http.StatusOK, response)
}

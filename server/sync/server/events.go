package syncserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"pebble/server/sync/streams"
)

// ReplicationEvent is delivered once per matching definition and source-row
// change. Each matching payload query contributes an independent result.
type ReplicationEvent struct {
	Name           string
	Table          string
	Operation      string
	Before         map[string]any
	After          map[string]any
	BeforePayloads []json.RawMessage
	AfterPayloads  []json.RawMessage
}

type eventProjection struct {
	name string
	streams.Projection
}

type eventImage struct {
	columns []streams.Column
	values  []any
}

func (i eventImage) row() map[string]any {
	if i.values == nil {
		return nil
	}
	row := make(map[string]any, len(i.columns))
	for idx, column := range i.columns {
		row[column.Name] = i.values[idx]
	}
	return row
}

func (b *replicaBatch) collectEvents(ctx context.Context, projections []eventProjection, op string, before, after eventImage) error {
	if len(projections) == 0 {
		return nil
	}
	var events []ReplicationEvent
	positions := make(map[string]int)
	for _, projection := range projections {
		position, exists := positions[projection.name]
		if !exists {
			position = len(events)
			positions[projection.name] = position
			events = append(events, ReplicationEvent{
				Name: projection.name, Table: projection.Table, Operation: op, Before: before.row(), After: after.row(),
			})
		}
		event := &events[position]
		if err := collectPayloads(ctx, projection, before.values, &event.BeforePayloads); err != nil {
			return err
		}
		if err := collectPayloads(ctx, projection, after.values, &event.AfterPayloads); err != nil {
			return err
		}
	}
	b.events = append(b.events, events...)
	return nil
}

func collectPayloads(ctx context.Context, projection eventProjection, values []any, output *[]json.RawMessage) error {
	if values == nil {
		return nil
	}
	rows, err := projection.Evaluate(ctx, values)
	if err != nil {
		return fmt.Errorf("处理同步事件 %q: %w", projection.name, err)
	}
	defer rows.Close()
	for rows.Next() {
		_, _, payload, err := projection.Scan(rows)
		if err != nil {
			return err
		}
		if payload != "" {
			*output = append(*output, json.RawMessage(payload))
		}
	}
	return rows.Err()
}

func (b *replicaBatch) snapshotEvents(ctx context.Context, tx *sql.Tx, group []eventProjection) error {
	projection := group[0].Projection
	return scanSourceRows(ctx, tx, projection, func(values []any) error {
		return b.collectEvents(ctx, group, "INSERT", eventImage{}, eventImage{projection.Columns, values})
	})
}

func scanSourceRows(ctx context.Context, tx *sql.Tx, projection streams.Projection, visit func([]any) error) error {
	if len(projection.Columns) == 0 {
		return nil
	}
	columns := make([]string, len(projection.Columns))
	names := make(map[string]bool, len(projection.Columns))
	for i, c := range projection.Columns {
		columns[i] = eventIdentifier(c.Name)
		names[strings.ToLower(c.Name)] = true
	}
	rowid := "NULL"
	for _, alias := range []string{"rowid", "_rowid_", "oid"} {
		if !names[alias] {
			rowid = alias
			break
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(columns, ",")+","+rowid+" FROM "+eventIdentifier(projection.Table))
	if err != nil {
		return err
	}
	defer rows.Close()
	values := make([]any, len(columns)+1)
	dest := make([]any, len(values))
	for i := range values {
		dest[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		if err := visit(values); err != nil {
			return err
		}
	}
	return rows.Err()
}

func eventIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

package syncserver

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"pebble/server/sync/streams"
)

type sourceSchema struct {
	position int64
	before   []streams.Column
	after    []streams.Column
}

type sourceRelation struct {
	table        string
	columns      []streams.Column
	queries      []streams.Query
	indexes      []*streams.Index
	events       []streams.EventQuery
	projections  []sourceProjection
	lookups      []lookupProjection
	eventQueries []eventProjection
}

func (r *sourceRelation) prepare(columns []streams.Column) {
	r.projections = r.projections[:0]
	r.lookups = r.lookups[:0]
	r.eventQueries = r.eventQueries[:0]
	for _, query := range r.queries {
		files := query.ProjectedColumns(columns)
		for name, c := range files {
			if c.FileID == "" {
				delete(files, name)
			}
		}
		r.projections = append(r.projections, sourceProjection{files, query.Source, query.OutputTableFor(r.table), query.Projection(r.table, columns)})
	}
	for _, index := range r.indexes {
		r.lookups = append(r.lookups, lookupProjection{index.ID, index.Projection(r.table, columns)})
	}
	for _, query := range r.events {
		r.eventQueries = append(r.eventQueries, eventProjection{query.Name, query.Projection(r.table, columns)})
	}
}

func (r Replicator) sourceRelations(ctx context.Context, tx *sql.Tx) (map[string]*sourceRelation, error) {
	patterns := make(map[string]bool)
	for table := range r.plan.Tables {
		patterns[table] = true
	}
	for table := range r.plan.Indexes {
		patterns[table] = true
	}
	if r.store.HandleReplicationEvent != nil {
		for table := range r.plan.Events {
			patterns[table] = true
		}
	}

	relations := make(map[string]*sourceRelation)
	for pattern := range patterns {
		matched, err := sourceTables(ctx, tx, pattern)
		if err != nil {
			return nil, err
		}
		for _, table := range matched {
			name := strings.ToLower(table)
			relation := relations[name]
			if relation == nil {
				columns, err := tableColumns(ctx, tx, table)
				if err != nil {
					return nil, err
				}
				if len(columns) == 0 {
					continue
				}
				relation = &sourceRelation{table: table, columns: columns}
				relations[name] = relation
			}
			relation.queries = append(relation.queries, r.plan.Tables[pattern]...)
			relation.indexes = append(relation.indexes, r.plan.Indexes[pattern]...)
			if r.store.HandleReplicationEvent != nil {
				relation.events = append(relation.events, r.plan.Events[pattern]...)
			}
		}
	}
	return relations, nil
}

type catalogTable struct {
	name, ddl string
	root      int64
}

func catalogImage(record []byte) (catalogTable, error) {
	if record == nil {
		return catalogTable{}, nil
	}
	row, err := decodeRecord(record)
	if err != nil || len(row) != 5 {
		return catalogTable{}, errRecord
	}
	if row[0] != "table" {
		return catalogTable{}, nil
	}
	name, nameOK := row[1].(string)
	root, rootOK := row[3].(int64)
	ddl, ddlOK := row[4].(string)
	if !nameOK || !rootOK || !ddlOK {
		return catalogTable{}, errRecord
	}
	return catalogTable{name, ddl, root}, nil
}

func (r Replicator) syncsSourceTable(table string) bool {
	if table == "" || !streams.IsSourceTable(table) {
		return false
	}
	for pattern := range r.plan.Tables {
		if matchesSyncTable(pattern, table) {
			return true
		}
	}
	for pattern := range r.plan.Indexes {
		if matchesSyncTable(pattern, table) {
			return true
		}
	}
	if r.store.HandleReplicationEvent != nil {
		for pattern := range r.plan.Events {
			if matchesSyncTable(pattern, table) {
				return true
			}
		}
	}
	return false
}

func (r Replicator) sourceSchemas(ctx context.Context, tx *sql.Tx, head int64, relations map[string]*sourceRelation) (map[string][]sourceSchema, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT change_id,before,after FROM turso_cdc
		WHERE change_id>? AND table_name='sqlite_schema' ORDER BY change_id`, head)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	history := make(map[string][]sourceSchema)
	for rows.Next() {
		var position int64
		var old, new []byte
		if err := rows.Scan(&position, &old, &new); err != nil {
			return nil, false, err
		}
		before, err := catalogImage(old)
		if err != nil {
			return nil, true, nil
		}
		after, err := catalogImage(new)
		if err != nil {
			return nil, true, nil
		}
		if !r.syncsSourceTable(before.name) && !r.syncsSourceTable(after.name) {
			continue
		}
		relation := relations[strings.ToLower(after.name)]
		if relation == nil || before.name != after.name || before.root != after.root {
			// A different relation must be replicated from a new snapshot.
			return nil, true, nil
		}
		oldCols, err := historicalColumns(ctx, before)
		if err != nil {
			return nil, true, nil
		}
		newCols, err := historicalColumns(ctx, after)
		if err != nil || !slices.Equal(replicaIdentityColumns(oldCols), replicaIdentityColumns(newCols)) {
			return nil, true, nil
		}
		key := strings.ToLower(after.name)
		history[key] = append(history[key], sourceSchema{position, oldCols, newCols})
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	for table, versions := range history {
		for i := range versions {
			columns := relations[table].columns
			if i+1 < len(versions) {
				columns = versions[i+1].before
			}
			if !sameColumnLayout(versions[i].after, columns) {
				return nil, true, nil
			}
			// Turso can omit catalog events for column renames. Pebble adds a
			// new field under a temporary name and renames it in the same transaction.
			versions[i].after = columns
		}
	}
	return history, false, nil
}

func sameColumnLayout(before, after []streams.Column) bool {
	return slices.EqualFunc(before, after, func(a, b streams.Column) bool {
		if a.PrimaryKey == 0 && b.PrimaryKey == 0 {
			a.Name = b.Name
		}
		return a == b
	})
}

func replicaIdentityColumns(columns []streams.Column) []streams.Column {
	var identity []streams.Column
	for _, column := range columns {
		if column.PrimaryKey != 0 {
			identity = append(identity, column)
		}
	}
	return identity
}

func historicalColumns(ctx context.Context, table catalogTable) ([]streams.Column, error) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, table.ddl); err != nil {
		return nil, err
	}
	columns, err := tableColumns(ctx, tx, table.name)
	if err == nil && len(columns) == 0 {
		err = fmt.Errorf("Turso CDC has no columns for %s", table.name)
	}
	return columns, err
}

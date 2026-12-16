package sync

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

func jsonPath(column string) string {
	quoted, _ := json.Marshal(column)
	return "$." + string(quoted)
}

func castField(col Column) string {
	return "CAST(json_extract(data," + sqlString(jsonPath(col.Name)) + ") AS " + col.Type + ")"
}

func (t Table) dropPresentation(ctx context.Context, tx *sql.Tx) error {
	if err := dropCaptureTriggers(ctx, tx, t.triggerPrefix()); err != nil {
		return err
	}
	for _, operation := range []string{"insert", "update", "delete"} {
		if _, err := tx.ExecContext(ctx, "DROP TRIGGER IF EXISTS "+
			sqlIdentifier("pebble_sync_managed_version_"+operation+"_"+t.storage())); err != nil {
			return err
		}
	}
	for _, index := range t.Indexes {
		if _, err := tx.ExecContext(ctx, "DROP INDEX IF EXISTS "+sqlIdentifier(t.indexName(index))); err != nil {
			return err
		}
	}
	if !t.Direct {
		if _, err := tx.ExecContext(ctx, "DROP VIEW "+sqlIdentifier(t.view())); err != nil {
			return err
		}
	}
	return nil
}

func (t Table) triggerPrefix() string { return "pebble_sync_managed_crud_" + t.Name }

func (t Table) createPresentation(ctx context.Context, tx *sql.Tx) error {
	for _, index := range t.Indexes {
		fields := make([]string, len(index.Columns))
		for i, col := range index.Columns {
			fields[i] = sqlIdentifier(col.Name)
			if !t.Direct {
				fields[i] = castField(col.Column)
			}
			if !col.Ascending {
				fields[i] += " DESC"
			}
		}
		if _, err := tx.ExecContext(ctx, "CREATE INDEX "+sqlIdentifier(t.indexName(index))+
			" ON "+sqlIdentifier(t.storage())+"("+strings.Join(fields, ",")+")"); err != nil {
			return err
		}
	}
	if t.Direct {
		return installPhysicalTriggers(ctx, tx, t.Name, t.Name, t.triggerPrefix(), columnNames(t.Columns), nil, t.TableOptions)
	}
	names := []string{"id"}
	fields := []string{"id"}
	for _, col := range t.Columns {
		names = append(names, sqlIdentifier(col.Name))
		fields = append(fields, castField(col))
	}
	if t.IncludeMetadata {
		names = append(names, "_metadata", "_deleted")
		fields = append(fields, "NULL", "NULL")
	}
	if _, err := tx.ExecContext(ctx, "CREATE VIEW "+sqlIdentifier(t.view())+"("+strings.Join(names, ",")+
		") AS SELECT "+strings.Join(fields, ",")+" FROM "+sqlIdentifier(t.storage())); err != nil {
		return err
	}
	return t.installViewTriggers(ctx, tx)
}

func createCaptureTrigger(ctx context.Context, tx *sql.Tx, name, timing, operation, table, when, body string) error {
	_, err := tx.ExecContext(ctx, "CREATE TRIGGER "+sqlIdentifier(name)+" "+timing+" "+operation+
		" ON "+sqlIdentifier(table)+when+" BEGIN "+body+" END")
	return err
}

func dropCaptureTriggers(ctx context.Context, tx *sql.Tx, prefix string) error {
	for _, suffix := range []string{"insert", "update", "delete", "delete_with_metadata"} {
		if _, err := tx.ExecContext(ctx, "DROP TRIGGER IF EXISTS "+sqlIdentifier(prefix+"_"+suffix)); err != nil {
			return err
		}
	}
	return nil
}

func (t Table) installViewTriggers(ctx context.Context, tx *sql.Tx) error {
	cols := columnNames(t.Columns)
	newData := rowJSON("NEW", cols)
	physical := sqlIdentifier(t.storage())
	trigger := func(action, suffix, when, body string) error {
		return createCaptureTrigger(ctx, tx, t.triggerPrefix()+"_"+suffix, "INSTEAD OF", action, t.view(), when, body)
	}
	metadata := "NULL"
	if t.IncludeMetadata {
		metadata = "NEW._metadata"
	}
	insert := "INSERT INTO " + physical + "(id,data) VALUES(NEW.id," + newData + ");"
	if !t.LocalOnly {
		check := "SELECT RAISE(ABORT,'A synced row needs a nonempty text ID')" +
			" WHERE typeof(NEW.id)<>'text' OR NEW.id='';"
		capture, err := t.TableOptions.capture("PUT", t.Name, cols, metadata)
		if err != nil {
			return err
		}
		if t.InsertOnly {
			return trigger("INSERT", "insert", "", check+capture)
		}
		insert = check + insert + capture + markProjection(t.Name, "NEW.id")
	}
	if err := trigger("INSERT", "insert", "", insert); err != nil {
		return err
	}
	update := "SELECT RAISE(ABORT,'The record ID must stay the same') WHERE NEW.id IS NOT OLD.id;" +
		" UPDATE " + physical + " SET data=" + newData + " WHERE id=NEW.id;"
	deleteRow := "DELETE FROM " + physical + " WHERE id=OLD.id;"
	when := ""
	deleteBody := deleteRow
	if !t.LocalOnly {
		capture, err := t.TableOptions.capture("PATCH", t.Name, cols, metadata)
		if err != nil {
			return err
		}
		update += capture + markProjection(t.Name, "NEW.id")
		capture, err = t.TableOptions.capture("DELETE", t.Name, cols, "NULL")
		if err != nil {
			return err
		}
		deleteBody += capture + markProjection(t.Name, "OLD.id")
		if t.IncludeMetadata {
			capture, err = t.TableOptions.capture("DELETE", t.Name, cols, metadata)
			if err != nil {
				return err
			}
			if err := trigger("UPDATE", "delete_with_metadata", " WHEN NEW._deleted IS TRUE",
				deleteRow+capture+markProjection(t.Name, "OLD.id")); err != nil {
				return err
			}
		}
	}
	if t.IncludeMetadata {
		when = " WHEN NEW._deleted IS NOT TRUE"
	}
	if err := trigger("UPDATE", "update", when, update); err != nil {
		return err
	}
	return trigger("DELETE", "delete", "", deleteBody)
}

// The application's write already updated the physical table. Keep the
// projection cursor at the same row so checkpoint application only sends changes.
func markProjection(name, id string) string {
	key := "object_type=" + sqlString(name) + " AND id=" + id
	return "DELETE FROM pebble_sync_raw_projection WHERE " + key + ";" +
		" INSERT INTO pebble_sync_raw_projection SELECT * FROM pebble_sync_rows WHERE " + key + ";"
}

func installPhysicalTriggers(ctx context.Context, tx *sql.Tx, physical, name, prefix string, columns, synced []string, opts TableOptions) error {
	base := " WHEN (SELECT capture_tx FROM pebble_sync_state)!=0"
	for _, operation := range []struct{ action, kind, ref string }{
		{"INSERT", "PUT", "NEW.id"}, {"UPDATE", "PATCH", "NEW.id"}, {"DELETE", "DELETE", "OLD.id"},
	} {
		body := ""
		switch {
		case opts.LocalOnly && operation.kind != "PATCH":
			continue
		case !opts.LocalOnly && opts.InsertOnly && operation.kind != "PUT":
			body = "SELECT RAISE(ABORT,'This table accepts new rows only');"
		case operation.kind == "PATCH":
			body = "SELECT RAISE(ABORT,'The record ID must stay the same') WHERE NEW.id IS NOT OLD.id;"
		}
		if body == "" || (!opts.LocalOnly && !opts.InsertOnly) {
			captureOptions := opts
			if operation.kind == "PATCH" && synced != nil {
				// Check the id independently. Other local-only changes do not
				// produce CRUD, even when empty updates are enabled.
				captureOptions.IgnoreEmptyUpdate = true
			}
			capture, err := captureOptions.capture(operation.kind, name, columns, "NULL")
			if err != nil {
				return err
			}
			body += capture
			if !opts.InsertOnly {
				body += markProjection(name, operation.ref)
			}
		}
		if err := createCaptureTrigger(ctx, tx, prefix+"_"+strings.ToLower(operation.action), "AFTER", operation.action, physical, base, body); err != nil {
			return err
		}
	}
	return nil
}

func (o TableOptions) oldColumnNames(columns []string) ([]string, error) {
	switch string(bytes.TrimSpace(o.IncludeOld)) {
	case "", "null", "false":
		return nil, nil
	case "true":
		return append([]string{}, columns...), nil
	}
	var filter []string
	if err := json.Unmarshal(o.IncludeOld, &filter); err != nil {
		return nil, fmt.Errorf("include_old must be a boolean or column array: %w", err)
	}
	result := make([]string, 0, len(filter))
	for _, col := range columns {
		if slices.Contains(filter, col) {
			result = append(result, col)
		}
	}
	return result, nil
}

func (o TableOptions) capture(kind, name string, columns []string, metadata string) (string, error) {
	id := "NEW.id"
	data := "'{}'"
	old := "NULL"
	manual := "0"
	filter := ""
	switch kind {
	case "PUT":
		data = "pebble_diff('{}'," + rowJSON("NEW", columns) + ")"
		if o.InsertOnly && !o.LocalOnly {
			manual = "1"
			metadata = "NULL"
		}
	case "PATCH":
		data = "pebble_diff(" + rowJSON("OLD", columns) + "," + rowJSON("NEW", columns) + ")"
		if o.IgnoreEmptyUpdate {
			filter = " AND payload<>'{}'"
		}
	case "DELETE":
		id = "OLD.id"
	}
	if kind != "PUT" {
		previous, err := o.oldColumnNames(columns)
		if err != nil {
			return "", err
		}
		if previous != nil {
			old = rowJSON("OLD", previous)
			if kind == "PATCH" && o.IncludeOldOnlyWhenChanged {
				old = "pebble_diff(" + rowJSON("NEW", previous) + "," + old + ")"
			}
		}
	}
	return "INSERT INTO pebble_sync_crud(tx_id,kind,object_type,object_id,data,old_values,metadata,manual) " +
		"SELECT capture_tx," + sqlString(kind) + "," + sqlString(name) + "," + id + ",payload," + old +
		",CASE WHEN typeof(" + metadata + ")='text' THEN " + metadata + " END," + manual +
		" FROM pebble_sync_state CROSS JOIN (SELECT " + data + " AS payload) WHERE capture_tx<>0" + filter + ";", nil
}

func rowJSON(prefix string, columns []string) string {
	if len(columns) == 0 {
		return "'{}'"
	}
	var objects []string
	for len(columns) > 0 {
		n := min(50, len(columns))
		values := make([]string, 0, n*2)
		for _, name := range columns[:n] {
			// Strip the JSON subtype so SQL text values stay text.
			values = append(values, sqlString(name), "pebble_strip_subtype("+prefix+"."+sqlIdentifier(name)+")")
		}
		objects = append(objects, "json_object("+strings.Join(values, ",")+")")
		columns = columns[n:]
	}
	if len(objects) == 1 {
		return objects[0]
	}
	return "pebble_json_merge(" + strings.Join(objects, ",") + ")"
}

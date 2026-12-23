package core

import (
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"github.com/pebble/pebble/tools/dbutils"
	"github.com/pebble/pebble/tools/security"
	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
)

// SyncRecordTableSchema compares the two provided collections
// and applies the necessary related record table changes.
//
// If oldCollection is null, then only newCollection is used to create the record table.
//
// This method is automatically invoked as part of a collection create/update/delete operation.
func (app *BaseApp) SyncRecordTableSchema(newCollection *Collection, oldCollection *Collection) error {
	if newCollection.IsView() {
		return nil // nothing to sync since views don't have records table
	}

	txErr := app.RunInTransaction(func(txApp App) error {
		// create
		// -----------------------------------------------------------
		if oldCollection == nil || !app.HasTable(oldCollection.Name) {
			tableName := newCollection.Name

			fields := newCollection.Fields

			cols := make(map[string]string, len(fields))

			// add fields definition
			for _, field := range fields {
				cols[field.GetName()] = field.ColumnType(app)
			}

			// create table
			if _, err := txApp.DB().CreateTable(tableName, cols).Execute(); err != nil {
				return err
			}

			return createCollectionIndexes(txApp, newCollection, nil)
		}

		// update
		// -----------------------------------------------------------
		oldTableName := oldCollection.Name
		newTableName := newCollection.Name
		oldFields := oldCollection.Fields
		newFields := newCollection.Fields

		needTableRename := !strings.EqualFold(oldTableName, newTableName)

		oldIndexes, keptIndexes := indexesToSync(oldCollection, newCollection, needTableRename)
		if err := dropCollectionIndexes(txApp, oldIndexes); err != nil {
			return err
		}

		// check for renamed table
		if needTableRename {
			_, err := txApp.DB().RenameTable("{{"+oldTableName+"}}", "{{"+newTableName+"}}").Execute()
			if err != nil {
				return err
			}
		}

		// check for deleted columns
		for _, oldField := range oldFields {
			if f := newFields.GetById(oldField.GetId()); f != nil {
				continue // exist
			}

			_, err := txApp.DB().DropColumn(newTableName, oldField.GetName()).Execute()
			if err != nil {
				return fmt.Errorf("failed to drop column %s - %w", oldField.GetName(), err)
			}
		}

		// check for new or renamed columns
		toRename := map[string]string{}
		for _, field := range newFields {
			oldField := oldFields.GetById(field.GetId())
			// Note:
			// We are using a temporary column name when adding or renaming columns
			// to ensure that there are no name collisions in case there is
			// names switch/reuse of existing columns (eg. name, title -> title, name).
			// This way we are always doing 1 more rename operation but it provides better less ambiguous experience.

			if oldField == nil {
				tempName := field.GetName() + security.PseudorandomString(5)
				toRename[tempName] = field.GetName()

				// add
				_, err := txApp.DB().AddColumn(newTableName, tempName, field.ColumnType(txApp)).Execute()
				if err != nil {
					return fmt.Errorf("failed to add column %s - %w", field.GetName(), err)
				}
			} else if oldField.GetName() != field.GetName() {
				tempName := field.GetName() + security.PseudorandomString(5)
				toRename[tempName] = field.GetName()

				// rename
				_, err := txApp.DB().RenameColumn(newTableName, oldField.GetName(), tempName).Execute()
				if err != nil {
					return fmt.Errorf("failed to rename column %s - %w", oldField.GetName(), err)
				}
			}
		}

		// set the actual columns name
		for tempName, actualName := range toRename {
			_, err := txApp.DB().RenameColumn(newTableName, tempName, actualName).Execute()
			if err != nil {
				return err
			}
		}

		if err := normalizeSingleVsMultipleFieldChanges(txApp, newCollection, oldCollection); err != nil {
			return err
		}

		if err := createCollectionIndexes(txApp, newCollection, keptIndexes); err != nil {
			return err
		}
		for _, after := range newFields {
			enum, ok := after.(*SelectField)
			if !ok {
				continue
			}
			before, _ := oldFields.GetById(after.GetId()).(*SelectField)
			if before == nil || before.ValueType != enum.ValueType || before.IsMultiple() != enum.IsMultiple() {
				if txApp.HasTable("_pebble_sync_replica") {
					_, err := txApp.DB().NewQuery("UPDATE _pebble_sync_replica SET rebuild=1 WHERE id=1").Execute()
					return err
				}
				break
			}
		}
		return nil
	})
	if txErr != nil {
		return txErr
	}

	// run optimize per the SQLite recommendations
	// (https://www.sqlite.org/pragma.html#pragma_optimize)
	_, optimizeErr := app.NonconcurrentDB().NewQuery("PRAGMA optimize").Execute()
	if optimizeErr != nil {
		app.Logger().Warn("Failed to run PRAGMA optimize after record table sync", slog.String("error", optimizeErr.Error()))
	}

	return nil
}

func normalizeSingleVsMultipleFieldChanges(app App, newCollection *Collection, oldCollection *Collection) error {
	if newCollection.IsView() || oldCollection == nil {
		return nil // view or not an update
	}

	return app.RunInTransaction(func(txApp App) error {
		for _, newField := range newCollection.Fields {
			// allow to continue even if there is no old field for the cases
			// when a new field is added and there are already inserted data
			var isOldMultiple bool
			oldField := oldCollection.Fields.GetById(newField.GetId())
			if _, enum := newField.(*SelectField); enum && oldField == nil {
				continue // the new column already has the correct definition
			}
			if oldField != nil {
				if mv, ok := oldField.(MultiValuer); ok {
					isOldMultiple = mv.IsMultiple()
				}
			}

			var isNewMultiple bool
			if mv, ok := newField.(MultiValuer); ok {
				isNewMultiple = mv.IsMultiple()
			}

			if isOldMultiple == isNewMultiple && !selectTypeChanged(oldField, newField) {
				continue // no change
			}

			// -------------------------------------------------------
			// update the field column definition
			// -------------------------------------------------------

			// temporary drop all views to prevent reference errors during the columns renaming
			// (this is used as an "alternative" to the writable_schema PRAGMA)
			views := []struct {
				Name string `db:"name"`
				SQL  string `db:"sql"`
			}{}
			err := txApp.DB().Select("name", "sql").
				From("sqlite_master").
				AndWhere(dbx.NewExp("sql is not null")).
				AndWhere(dbx.HashExp{"type": "view"}).
				All(&views)
			if err != nil {
				return err
			}
			for _, view := range views {
				err = txApp.DeleteView(view.Name)
				if err != nil {
					return err
				}
			}

			originalName := newField.GetName()
			oldTempName := "_" + newField.GetName() + security.PseudorandomString(5)

			// rename temporary the original column to something else to allow inserting a new one in its place
			_, err = txApp.DB().RenameColumn(newCollection.Name, originalName, oldTempName).Execute()
			if err != nil {
				return err
			}

			// reinsert the field column with the new type
			_, err = txApp.DB().AddColumn(newCollection.Name, originalName, newField.ColumnType(txApp)).Execute()
			if err != nil {
				return err
			}

			var copyQuery *dbx.Query

			if enum, ok := newField.(*SelectField); ok {
				// Enum schema edits reset data. The product's built-in account
				// fields retain their existing, unchanged text codes on upgrade.
				if before, ok := oldField.(*SelectField); ok && before.ValueType == "" &&
					protectedAccountEnum(newCollection.Name, enum.Name) {
					copyQuery = txApp.DB().NewQuery(fmt.Sprintf(
						"UPDATE {{%s}} SET [[%s]]=NULLIF([[%s]], '')", newCollection.Name, originalName, oldTempName))
				}
			} else if !isOldMultiple && isNewMultiple {
				// single -> multiple (convert to array)
				copyQuery = txApp.DB().NewQuery(fmt.Sprintf(
					`UPDATE {{%s}} set [[%s]] = (
							CASE
								WHEN COALESCE([[%s]], '') = ''
								THEN '[]'
								ELSE (
									CASE
										WHEN (CASE WHEN json_valid([[%s]]) THEN json_type([[%s]]) END) == 'array'
										THEN [[%s]]
										ELSE json_array([[%s]])
									END
								)
							END
						)`,
					newCollection.Name,
					originalName,
					oldTempName,
					oldTempName,
					oldTempName,
					oldTempName,
					oldTempName,
				))
			} else {
				// multiple -> single (keep only the last element)
				//
				// note: for file fields the actual file objects are not
				// deleted allowing additional custom handling via migration
				copyQuery = txApp.DB().NewQuery(fmt.Sprintf(
					`UPDATE {{%s}} set [[%s]] = (
						CASE
							WHEN COALESCE([[%s]], '[]') = '[]'
							THEN ''
							ELSE (
								CASE
									WHEN (CASE WHEN json_valid([[%s]]) THEN json_type([[%s]]) END) == 'array'
									THEN COALESCE(json_extract([[%s]], '$[#-1]'), '')
									ELSE [[%s]]
								END
							)
						END
					)`,
					newCollection.Name,
					originalName,
					oldTempName,
					oldTempName,
					oldTempName,
					oldTempName,
					oldTempName,
				))
			}

			// copy the normalized values
			if copyQuery != nil {
				if _, err = copyQuery.Execute(); err != nil {
					return err
				}
			}

			// drop the original column
			_, err = txApp.DB().DropColumn(newCollection.Name, oldTempName).Execute()
			if err != nil {
				return err
			}

			// restore views
			for _, view := range views {
				_, err = txApp.DB().NewQuery(view.SQL).Execute()
				if err != nil {
					return err
				}
			}
		}

		return nil
	})
}

// Keep unchanged indexes in place when their indexed columns stay intact.
func indexesToSync(old, next *Collection, renamed bool) (drop []string, keep map[string]bool) {
	if renamed {
		return old.Indexes, nil
	}
	var changedColumns []*regexp.Regexp
	for _, before := range old.Fields {
		after := next.Fields.GetById(before.GetId())
		oldMultiple, oldHasMultiple := before.(MultiValuer)
		newMultiple, newHasMultiple := after.(MultiValuer)
		if after == nil || before.GetName() != after.GetName() || selectTypeChanged(before, after) ||
			(oldHasMultiple && oldMultiple.IsMultiple()) != (newHasMultiple && newMultiple.IsMultiple()) {
			changedColumns = append(changedColumns, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(before.GetName())+`\b`))
		}
	}
	keep = make(map[string]bool, len(next.Indexes))
	for _, raw := range next.Indexes {
		index := dbutils.ParseIndex(raw)
		if old.GetIndex(index.IndexName) != raw {
			continue
		}
		rebuild := false
		for _, column := range changedColumns {
			if column.MatchString(index.Where) {
				rebuild = true
				break
			}
			for _, part := range index.Columns {
				if column.MatchString(part.Name) {
					rebuild = true
					break
				}
			}
			if rebuild {
				break
			}
		}
		keep[raw] = !rebuild
	}
	for _, raw := range old.Indexes {
		if !keep[raw] {
			drop = append(drop, raw)
		}
	}
	return drop, keep
}

func dropCollectionIndexes(app App, indexes []string) error {
	if len(indexes) == 0 {
		return nil
	}

	return app.RunInTransaction(func(txApp App) error {
		for _, raw := range indexes {
			parsed := dbutils.ParseIndex(raw)

			// note: don't check IsValid because the index table name may not be populated
			// (https://github.com/pebble/pebble/issues/7689)
			if parsed.IndexName == "" {
				return fmt.Errorf("failed to drop index - missing index name: %s", raw)
			}

			_, err := txApp.DB().NewQuery(fmt.Sprintf("DROP INDEX IF EXISTS [[%s]]", parsed.IndexName)).Execute()
			if err != nil {
				return err
			}
			var remaining int
			err = txApp.DB().Select("COUNT(*)").From("sqlite_schema").
				Where(dbx.HashExp{"type": "index"}).
				AndWhere(dbx.NewExp("LOWER(name) = LOWER({:name})", dbx.Params{"name": parsed.IndexName})).
				Row(&remaining)
			if err != nil {
				return err
			}
			if remaining != 0 {
				return fmt.Errorf("database could not drop index %q", parsed.IndexName)
			}
		}

		return nil
	})
}

func createCollectionIndexes(app App, collection *Collection, keep map[string]bool) error {
	if len(collection.Indexes) == 0 {
		return nil
	}

	return app.RunInTransaction(func(txApp App) error {
		// upsert new indexes
		//
		// note: we are returning validation errors because the indexes cannot be
		//       easily validated in a form, aka. before persisting the related
		//       collection record table changes
		errs := validation.Errors{}
		for i, idx := range collection.Indexes {
			if keep[idx] {
				continue
			}
			parsed := dbutils.ParseIndex(idx)

			// ensure that the index is always for the current collection
			parsed.TableName = collection.Name

			if !parsed.IsValid() {
				errs[strconv.Itoa(i)] = validation.NewError(
					"validation_invalid_index_expression",
					"Invalid CREATE INDEX expression.",
				)
				continue
			}

			if _, err := txApp.DB().NewQuery(parsed.Build()).Execute(); err != nil {
				errs[strconv.Itoa(i)] = validation.NewError(
					"validation_invalid_index_expression",
					fmt.Sprintf("Failed to create index %s - %v.", parsed.IndexName, err.Error()),
				)
				continue
			}
		}

		if len(errs) > 0 {
			return validation.Errors{"indexes": errs}
		}

		return nil
	})
}

package platform

import (
	"fmt"
	"strings"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/dbutils"
)

const CreatedByField = "_created_by"

func hasManagedCreatedBy(collection *core.Collection) bool {
	return collection.IsBase() && !collection.System && collection.Name != "users"
}

func createdByIndexName(table string) string {
	return "idx_" + table + CreatedByField
}

func isCreatedByIndex(raw string) bool {
	index := dbutils.ParseIndex(raw)
	return index.IsValid() && !index.Unique && index.Where == "" &&
		len(index.Columns) == 1 && strings.EqualFold(index.Columns[0].Name, CreatedByField) &&
		index.Columns[0].Collate == "" && (index.Columns[0].Sort == "" || strings.EqualFold(index.Columns[0].Sort, "ASC"))
}

func managedCreatedByField() *core.TextField {
	return &core.TextField{Name: CreatedByField, System: true, Hidden: true}
}

func ensureCreatedByField(collection *core.Collection) bool {
	changed := false
	field := managedCreatedByField()
	if existing := collection.Fields.GetByName(CreatedByField); existing == nil || !sameFieldDefinition(existing, field) {
		collection.Fields.Add(field)
		changed = true
	}
	indexName := createdByIndexName(collection.Name)
	if !isCreatedByIndex(collection.GetIndex(indexName)) {
		collection.AddIndex(indexName, false, "`"+CreatedByField+"`", "")
		changed = true
	}
	return changed
}

func ensureCreatedByIndexInDB(app core.App, collection *core.Collection) error {
	indexes, err := app.TableIndexes(collection.Name)
	if err != nil {
		return err
	}
	name := createdByIndexName(collection.Name)
	for actual, raw := range indexes {
		if strings.EqualFold(name, actual) && isCreatedByIndex(raw) {
			return nil
		}
	}
	return app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery("DROP INDEX IF EXISTS " + tx.DB().QuoteSimpleColumnName(name)).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery(collection.GetIndex(name)).Execute()
		return err
	})
}

func ensureExistingCreatedByFields(app core.App) error {
	collections, err := app.FindAllCollections()
	if err != nil {
		return err
	}
	for _, collection := range collections {
		if !hasManagedCreatedBy(collection) {
			continue
		}
		if ensureCreatedByField(collection) {
			if err := app.Save(collection); err != nil {
				return fmt.Errorf("初始化集合 %s 归属字段失败：%w", collection.Name, err)
			}
		}
		if err := ensureCreatedByIndexInDB(app, collection); err != nil {
			return fmt.Errorf("初始化集合 %s 创建人索引失败：%w", collection.Name, err)
		}
	}
	return nil
}

func validateCreatedByFieldUpdate(app core.App, incoming *core.Collection) error {
	if incoming == nil || incoming.Id == "" {
		return nil
	}
	existing, err := app.FindCollectionByNameOrId(incoming.Id)
	if err != nil {
		return nil // new collection; the platform adds the managed field at deployment
	}
	oldField := existing.Fields.GetByName(CreatedByField)
	if oldField == nil {
		return nil
	}
	newField := incoming.Fields.GetById(oldField.GetId())
	if newField == nil || newField.GetName() != CreatedByField || !sameFieldDefinition(oldField, newField) {
		return fmt.Errorf("系统字段 %s.%s 由 Pebble 管理，不能修改、隐藏或删除", existing.Name, CreatedByField)
	}
	oldIndexName := createdByIndexName(existing.Name)
	indexNames := []string{oldIndexName}
	moved := !strings.EqualFold(incoming.Name, existing.Name)
	if moved {
		indexNames = append(indexNames, createdByIndexName(incoming.Name))
	}
	for _, name := range indexNames {
		if index := incoming.GetIndex(name); index != "" && !isCreatedByIndex(index) {
			return fmt.Errorf("集合 %s 的创建人索引由 Pebble 管理，必须为 %s 的普通索引", incoming.Name, CreatedByField)
		}
	}
	if moved {
		incoming.RemoveIndex(oldIndexName)
	}
	return nil
}

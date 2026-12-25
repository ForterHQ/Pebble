package core

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/pebble/pebble/tools/dbutils"
)

type relationCounter struct {
	sourceID string
	fieldID  string
	source   string
	field    string
	ownerID  string
	owner    string
	countID  string
	counter  string
}

func relationSQLName(name string) string {
	return "\"" + strings.ReplaceAll(name, "\"", "\"\"") + "\""
}

func (c relationCounter) key() string {
	return c.sourceID + "." + c.fieldID
}

func (c relationCounter) outputKey() string {
	return c.ownerID + "." + c.countID
}

func (c relationCounter) objectName(suffix string) string {
	return relationSQLName("_pebble_relation_count_" + c.key() + "_" + suffix)
}

// relationCounters validates references against the collection metadata in the schema write transaction.
func relationCounters(app App, replacement *Collection, deleting bool) (map[string]relationCounter, error) {
	collections, err := app.FindAllCollections()
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*Collection, len(collections)+1)
	for _, collection := range collections {
		byID[collection.Id] = collection
	}
	if replacement != nil {
		if deleting {
			delete(byID, replacement.Id)
		} else {
			byID[replacement.Id] = replacement
		}
	}
	counters := make(map[string]relationCounter)
	outputs := make(map[string]bool)
	for _, source := range byID {
		for _, field := range source.Fields {
			relation, ok := field.(*RelationField)
			if !ok || relation.BacklinkCount == "" {
				continue
			}
			owner := byID[relation.CollectionId]
			if relation.IsMultiple() || source.IsView() || owner == nil || owner.IsView() {
				return nil, fmt.Errorf("关联 %s.%s 的计数需要指向集合的单关联", source.Name, relation.Name)
			}
			count, ok := owner.Fields.GetById(relation.BacklinkCount).(*NumberField)
			if !ok || !count.RelationCount {
				if replacement != nil && !deleting && owner.Id == replacement.Id {
					continue
				}
				return nil, fmt.Errorf("关联 %s.%s 需要目标集合的关联计数字段", source.Name, relation.Name)
			}
			if relation.BacklinkThrough != "" {
				target, ok := source.Fields.GetById(relation.BacklinkThrough).(*RelationField)
				if !ok || target == relation || target.IsMultiple() || !target.Required ||
					!hasUniqueRelationPair(source, relation.Name, target.Name) {
					return nil, fmt.Errorf("关联 %s.%s 的计数需要必填的目标单关联和两个关联字段的联合唯一索引", source.Name, relation.Name)
				}
			}
			spec := relationCounter{
				sourceID: source.Id, fieldID: relation.Id, source: source.Name, field: relation.Name,
				ownerID: owner.Id, owner: owner.Name, countID: count.Id, counter: count.Name,
			}
			output := spec.outputKey()
			if outputs[output] {
				return nil, fmt.Errorf("计数字段 %s.%s 已用于其他关联", owner.Name, count.Name)
			}
			outputs[output] = true
			counters[spec.key()] = spec
		}
	}
	return counters, nil
}

func hasUniqueRelationPair(source *Collection, first, second string) bool {
	for _, raw := range source.Indexes {
		index := dbutils.ParseIndex(raw)
		if !index.Unique || len(index.Columns) != 2 || index.Where != "" {
			continue
		}
		left, right := index.Columns[0].Name, index.Columns[1].Name
		if (left == first && right == second) || (left == second && right == first) {
			return true
		}
	}
	return false
}

func dropChangedRelationCounters(app App, previous, next map[string]relationCounter) error {
	for key, old := range previous {
		if next[key] == old {
			continue
		}
		for _, event := range []string{"insert", "update", "delete"} {
			if _, err := app.DB().NewQuery("DROP TRIGGER IF EXISTS " + old.objectName(event)).Execute(); err != nil {
				return err
			}
		}
		if _, err := app.DB().NewQuery("DROP INDEX IF EXISTS " + old.objectName("index")).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func installChangedRelationCounters(app App, previous, next map[string]relationCounter) error {
	for key, spec := range next {
		if previous[key] == spec {
			continue
		}
		source, field := relationSQLName(spec.source), relationSQLName(spec.field)
		owner, counter := relationSQLName(spec.owner), relationSQLName(spec.counter)
		index := fmt.Sprintf("CREATE INDEX %s ON %s (%s)", spec.objectName("index"), source, field)
		if _, err := app.DB().NewQuery(index).Execute(); err != nil {
			return err
		}

		insert := fmt.Sprintf("UPDATE %s SET %s=%s+1 WHERE id=NEW.%s;", owner, counter, counter, field)
		remove := fmt.Sprintf("UPDATE %s SET %s=%s-1 WHERE id=OLD.%s;", owner, counter, counter, field)
		triggers := []string{
			fmt.Sprintf("CREATE TRIGGER %s AFTER INSERT ON %s BEGIN %s END", spec.objectName("insert"), source, insert),
			fmt.Sprintf("CREATE TRIGGER %s AFTER DELETE ON %s BEGIN %s END", spec.objectName("delete"), source, remove),
			fmt.Sprintf("CREATE TRIGGER %s AFTER UPDATE OF %s ON %s WHEN NEW.%s IS NOT OLD.%s BEGIN %s %s END",
				spec.objectName("update"), field, source, field, field, remove, insert),
		}
		for _, trigger := range triggers {
			if _, err := app.DB().NewQuery(trigger).Execute(); err != nil {
				return err
			}
		}
		backfill := fmt.Sprintf("UPDATE %s AS owner SET %s=(SELECT count(*) FROM %s AS edge WHERE edge.%s=owner.id)",
			owner, counter, source, field)
		if _, err := app.DB().NewQuery(backfill).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func resetDetachedRelationCounters(app App, previous, next map[string]relationCounter) error {
	active := make(map[string]bool, len(next))
	for _, spec := range next {
		active[spec.outputKey()] = true
	}
	for _, spec := range previous {
		if active[spec.outputKey()] {
			continue
		}
		owner, err := app.FindCollectionByNameOrId(spec.ownerID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		count, ok := owner.Fields.GetById(spec.countID).(*NumberField)
		if !ok || !count.RelationCount {
			continue
		}
		column := relationSQLName(count.Name)
		reset := fmt.Sprintf("UPDATE %s SET %s=0 WHERE %s<>0", relationSQLName(owner.Name), column, column)
		if _, err := app.DB().NewQuery(reset).Execute(); err != nil {
			return err
		}
	}
	return nil
}

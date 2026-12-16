package platform

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/dbutils"
	"github.com/pebble/pebble/tools/router"
	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
)

type SchemaChange struct {
	Object     string `json:"object"`
	Change     string `json:"change"`
	Detail     string `json:"detail"`
	Deployable bool   `json:"deployable"`
	Reason     string `json:"reason,omitempty"`
}
type EnvironmentSchemaDiff struct {
	Changes []SchemaChange `json:"changes"`
	Token   string         `json:"token"`
}

// InstallEnvironmentSchemaDeployment adds the Development -> Production database
// schema deployment endpoints. Only custom collections and non-system users fields
// participate; records and platform-owned schema are never copied.
func InstallEnvironmentSchemaDeployment(development, production core.App) error {
	if development == nil || production == nil || development == production {
		return errors.New("Development 与 Production 必须是独立的数据环境")
	}
	// Once a collection/field is deployed, Development treats it as a protected
	// baseline too. New fields remain editable; published structure is immutable.
	development.OnCollectionUpdateRequest().BindFunc(func(e *core.CollectionRequestEvent) error {
		deployed, err := production.FindCollectionByNameOrId(e.Collection.Name)
		if err != nil {
			return e.Next()
		}
		developmentCollections, err := schemaCollections(e.App)
		if err != nil {
			return err
		}
		productionCollections, err := schemaCollections(production)
		if err != nil {
			return err
		}
		productionIDs := productionCollectionIDs(developmentCollections, productionCollections)
		if err := validateDeployedCollectionUpdate(deployed, e.Collection, productionIDs); err != nil {
			return e.ForbiddenError(err.Error(), err)
		}
		return e.Next()
	})
	development.OnCollectionDeleteRequest().BindFunc(func(e *core.CollectionRequestEvent) error {
		if _, err := production.FindCollectionByNameOrId(e.Collection.Name); err == nil {
			return e.ForbiddenError("已部署到 Production 的集合不能删除", nil)
		}
		return e.Next()
	})
	development.OnCollectionsImport().BindFunc(func(e *core.CollectionsImportEvent) error {
		if err := validateDeployedCollectionImport(production, e); err != nil {
			return router.NewBadRequestError("集合导入被生产结构校验阻止", validation.Errors{
				"collections": validation.NewError("validation_deployed_schema", err.Error()),
			})
		}
		return e.Next()
	})
	development.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET("/api/sync/v1/admin/environment/schema-diff", func(re *core.RequestEvent) error {
			diff, err := environmentSchemaDiff(re.App, production)
			if err != nil {
				return re.InternalServerError("读取数据库结构差异失败", err)
			}
			return re.JSON(200, diff)
		}).Bind(apis.RequireSuperuserAuth())
		e.Router.POST("/api/sync/v1/admin/environment/schema-deploy", func(re *core.RequestEvent) error {
			var req struct {
				Token string `json:"token"`
			}
			if err := decode(re, &req); err != nil {
				return re.BadRequestError("部署请求无效", err)
			}
			diff, err := deployEnvironmentSchema(re.App, production, req.Token)
			if err != nil {
				return re.BadRequestError("部署失败："+err.Error(), err)
			}
			return re.JSON(200, map[string]any{"deployed": true, "token": diff.Token, "changes": diff.Changes})
		}).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
	return nil
}

func validateDeployedCollectionImport(production core.App, e *core.CollectionsImportEvent) error {
	deployed, err := schemaCollections(production)
	if err != nil {
		return err
	}
	deployedByName := make(map[string]*core.Collection, len(deployed))
	for _, collection := range deployed {
		deployedByName[strings.ToLower(collection.Name)] = collection
	}
	existingByID := make(map[string]*core.Collection, len(e.Existing))
	for _, collection := range e.Existing {
		existingByID[collection.Id] = collection
	}
	productionIDs := productionCollectionIDs(e.Existing, deployed)
	for source, target := range productionCollectionIDs(e.Collections, deployed) {
		productionIDs[source] = target
	}
	importedIDs := make(map[string]bool, len(e.Collections))
	collections := make([]*core.Collection, 0, len(e.Collections))
	for _, incoming := range e.Collections {
		importedIDs[incoming.Id] = true
		existing := existingByID[incoming.Id]
		if incoming.Name == "users" {
			if err := validateDeployedUserFields(deployedByName["users"], incoming, productionIDs); err != nil {
				return err
			}
		} else if incoming.System || (existing != nil && existing.System) {
			if existing == nil || len(existing.Fields) != len(incoming.Fields) || len(existing.Indexes) != len(incoming.Indexes) ||
				validateDeployedCollectionUpdate(existing, incoming, nil) != nil {
				return fmt.Errorf("系统集合 %s 由服务端程序管理，不能通过导入修改", incoming.Name)
			}
			continue
		} else {
			baseline := deployedByName[strings.ToLower(incoming.Name)]
			if existing != nil {
				if published := deployedByName[strings.ToLower(existing.Name)]; published != nil {
					baseline = published
				}
			}
			if baseline != nil {
				if err := validateDeployedCollectionUpdate(baseline, incoming, productionIDs); err != nil {
					return fmt.Errorf("集合 %s：%w", baseline.Name, err)
				}
				if existing != nil {
					for _, field := range baseline.Fields {
						old := existing.Fields.GetByName(field.GetName())
						if old != nil && incoming.Fields.GetByName(field.GetName()).GetId() != old.GetId() {
							return fmt.Errorf("已部署字段 %s.%s 的 ID 不能替换", baseline.Name, field.GetName())
						}
					}
				}
			}
		}
		collections = append(collections, incoming)
	}
	if e.DeleteMissing {
		for _, existing := range e.Existing {
			if !existing.System && !importedIDs[existing.Id] && deployedByName[strings.ToLower(existing.Name)] != nil {
				return fmt.Errorf("删除缺失集合会影响已部署结构：%s", existing.Name)
			}
		}
	}
	e.Collections = collections
	return nil
}

func validateDeployedUserFields(deployed, incoming *core.Collection, productionIDs map[string]string) error {
	if deployed == nil || incoming == nil || incoming.Name != "users" {
		return errors.New("用户集合结构无效")
	}
	for _, field := range deployed.Fields {
		current := incoming.Fields.GetByName(field.GetName())
		if current == nil || !sameFieldDefinition(field, mapRelationTarget(current, productionIDs)) {
			if field.GetSystem() {
				return fmt.Errorf("系统字段 users.%s 由服务端程序升级负责，不能通过导入修改", field.GetName())
			}
			return fmt.Errorf("已部署用户字段 users.%s 不能删除或修改", field.GetName())
		}
	}
	return nil
}

func validateDeployedCollectionUpdate(deployed, incoming *core.Collection, productionIDs map[string]string) error {
	if deployed == nil || incoming == nil {
		return errors.New("集合结构无效")
	}
	if incoming.Name != deployed.Name || !sameCollectionSettings(deployed, incoming) {
		return errors.New("已部署到 Production 的集合设置不能修改")
	}
	for _, field := range deployed.Fields {
		current := incoming.Fields.GetByName(field.GetName())
		if current == nil {
			return fmt.Errorf("已部署字段 %s.%s 不能删除或改名", deployed.Name, field.GetName())
		}
		if !sameFieldDefinition(field, mapRelationTarget(current, productionIDs)) {
			return fmt.Errorf("已部署字段 %s.%s 不能修改", deployed.Name, field.GetName())
		}
	}
	for _, index := range deployed.Indexes {
		original := dbutils.ParseIndex(index)
		current := incoming.GetIndex(original.IndexName)
		if current == "" {
			return fmt.Errorf("已部署索引不能删除：%s", original.IndexName)
		}
		if collectionIndexDefinition(index, deployed.Name) != collectionIndexDefinition(current, incoming.Name) {
			return fmt.Errorf("已部署索引不能修改：%s", original.IndexName)
		}
	}
	return nil
}

func collectionIndexDefinition(raw, table string) string {
	index := dbutils.ParseIndex(raw)
	index.TableName = table
	index.Optional = false // IF NOT EXISTS only affects how the index is created.
	if definition := index.Build(); definition != "" {
		return definition
	}
	return strings.TrimSpace(raw)
}

func mergeImportedCollectionIndexes(existing, incoming *core.Collection) {
	if existing == nil {
		return
	}
	for _, index := range existing.Indexes {
		name := dbutils.ParseIndex(index).IndexName
		if incoming.GetIndex(name) == "" {
			incoming.Indexes = append(incoming.Indexes, index)
		}
	}
}

func environmentSchemaDiff(dev, prod core.App) (EnvironmentSchemaDiff, error) {
	devCollections, err := schemaCollections(dev)
	if err != nil {
		return EnvironmentSchemaDiff{}, err
	}
	prodCollections, err := schemaCollections(prod)
	if err != nil {
		return EnvironmentSchemaDiff{}, err
	}
	return compareEnvironmentSchemas(devCollections, prodCollections)
}

func compareEnvironmentSchemas(devCollections, prodCollections []*core.Collection) (EnvironmentSchemaDiff, error) {
	tokenData, err := json.Marshal([]any{collectionFingerprint(devCollections), collectionFingerprint(prodCollections)})
	if err != nil {
		return EnvironmentSchemaDiff{}, err
	}
	h := sha256.Sum256(tokenData)
	changes := []SchemaChange{}
	prodByName := map[string]*core.Collection{}
	devByName := map[string]*core.Collection{}
	for _, c := range prodCollections {
		prodByName[c.Name] = c
	}
	for _, c := range devCollections {
		devByName[c.Name] = c
	}
	productionIDs := productionCollectionIDs(devCollections, prodCollections)
	for _, source := range devCollections {
		for i, field := range source.Fields {
			source.Fields[i] = mapRelationTarget(field, productionIDs)
		}
	}
	for _, c := range devCollections {
		p := prodByName[c.Name]
		if c.Name == "users" {
			changes = append(changes, compareUserFields(c, p)...)
			continue
		}
		if p == nil {
			changes = append(changes, SchemaChange{Object: c.Name, Change: "新增集合", Detail: "将在 Production 创建空集合；不会复制记录", Deployable: true})
			continue
		}
		changes = append(changes, compareCollection(c, p)...)
	}
	for _, c := range prodCollections {
		if c.Name != "users" && devByName[c.Name] == nil {
			changes = append(changes, SchemaChange{Object: c.Name, Change: "Development 中不存在", Detail: "Production 集合保留；不能通过部署删除", Deployable: false, Reason: "删除集合会影响线上数据"})
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Object == changes[j].Object {
			return changes[i].Change < changes[j].Change
		}
		return changes[i].Object < changes[j].Object
	})
	return EnvironmentSchemaDiff{Changes: changes, Token: hex.EncodeToString(h[:])}, nil
}

// A relation stores a collection ID, which can differ across environments.
func productionCollectionIDs(dev, prod []*core.Collection) map[string]string {
	byName := make(map[string]string, len(prod))
	for _, collection := range prod {
		byName[collection.Name] = collection.Id
	}
	ids := make(map[string]string, len(dev))
	for _, collection := range dev {
		if target := byName[collection.Name]; target != "" && target != collection.Id {
			ids[collection.Id] = target
		}
	}
	return ids
}

func mapRelationTarget(field core.Field, ids map[string]string) core.Field {
	if relation, ok := field.(*core.RelationField); ok {
		if target := ids[relation.CollectionId]; target != "" {
			copy := *relation
			copy.CollectionId = target
			return &copy
		}
	}
	return field
}

func schemaCollections(app core.App) ([]*core.Collection, error) {
	all, err := app.FindAllCollections()
	if err != nil {
		return nil, err
	}
	result := []*core.Collection{}
	for _, c := range all {
		if c.Name == "users" {
			result = append(result, c)
			continue
		}
		if c.IsBase() && !c.System {
			result = append(result, c)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func compareUserFields(dev, prod *core.Collection) []SchemaChange {
	if prod == nil {
		return []SchemaChange{{Object: "users", Change: "用户集合缺失", Detail: "Production 必须先完成用户集合初始化", Deployable: false}}
	}
	prodFields := map[string]core.Field{}
	for _, f := range prod.Fields {
		if !f.GetSystem() {
			prodFields[f.GetName()] = f
		}
	}
	changes := []SchemaChange{}
	for _, f := range dev.Fields {
		if f.GetSystem() {
			continue
		}
		old := prodFields[f.GetName()]
		if old == nil {
			changes = append(changes, SchemaChange{Object: "users." + f.GetName(), Change: "新增用户自定义字段", Detail: "只部署字段结构，不复制用户数据", Deployable: true})
			continue
		}
		if !sameFieldDefinition(f, old) {
			changes = append(changes, SchemaChange{Object: "users." + f.GetName(), Change: "字段配置变化", Detail: "线上已存在的字段配置不能直接修改", Deployable: false, Reason: "需要单独的数据迁移"})
		}
		delete(prodFields, f.GetName())
	}
	for name := range prodFields {
		changes = append(changes, SchemaChange{Object: "users." + name, Change: "Development 中不存在", Detail: "Production 用户字段保留", Deployable: false, Reason: "删除线上字段需要迁移流程"})
	}
	return changes
}

func compareCollection(dev, prod *core.Collection) []SchemaChange {
	changes := []SchemaChange{}
	if !sameCollectionSettings(dev, prod) {
		changes = append(changes, SchemaChange{
			Object: dev.Name, Change: "集合配置变化",
			Detail:     "集合权限规则或其他集合级设置发生变化",
			Deployable: false, Reason: "目前只自动部署新增集合、字段和索引；集合配置需单独评估",
		})
	}
	prodIndexes := map[string]bool{}
	devIndexes := map[string]bool{}
	for _, index := range prod.Indexes {
		prodIndexes[collectionIndexDefinition(index, prod.Name)] = true
	}
	for _, index := range dev.Indexes {
		key := collectionIndexDefinition(index, dev.Name)
		devIndexes[key] = true
		if !prodIndexes[key] {
			changes = append(changes, SchemaChange{Object: dev.Name, Change: "新增索引", Detail: index, Deployable: true})
		}
	}
	for _, index := range prod.Indexes {
		if !devIndexes[collectionIndexDefinition(index, prod.Name)] {
			changes = append(changes, SchemaChange{Object: dev.Name, Change: "删除索引", Detail: index, Deployable: false, Reason: "线上索引删除需单独评估"})
		}
	}
	prodFields := map[string]core.Field{}
	for _, f := range prod.Fields {
		prodFields[f.GetName()] = f
	}
	for _, f := range dev.Fields {
		old := prodFields[f.GetName()]
		if old == nil {
			changes = append(changes, SchemaChange{Object: dev.Name + "." + f.GetName(), Change: "新增字段", Detail: "将在 Production 新增字段，不修改现有记录", Deployable: true})
			continue
		}
		if !sameFieldDefinition(f, old) {
			changes = append(changes, SchemaChange{Object: dev.Name + "." + f.GetName(), Change: "字段配置变化", Detail: fmt.Sprintf("字段类型：%s → %s", old.Type(), f.Type()), Deployable: false, Reason: "线上字段只能通过独立迁移修改或删除"})
		}
		delete(prodFields, f.GetName())
	}
	for name := range prodFields {
		changes = append(changes, SchemaChange{Object: dev.Name + "." + name, Change: "Development 中不存在", Detail: "Production 字段保留", Deployable: false, Reason: "删除线上字段需要迁移流程"})
	}
	return changes
}

func sameCollectionSettings(a, b *core.Collection) bool {
	left, err1 := json.Marshal(a)
	right, err2 := json.Marshal(b)
	if err1 != nil || err2 != nil {
		return false
	}
	var lm, rm map[string]any
	if json.Unmarshal(left, &lm) != nil || json.Unmarshal(right, &rm) != nil {
		return false
	}
	for _, key := range []string{"id", "created", "updated", "fields", "indexes"} {
		delete(lm, key)
		delete(rm, key)
	}
	lb, _ := json.Marshal(lm)
	rb, _ := json.Marshal(rm)
	return bytes.Equal(lb, rb)
}

func sameFieldDefinition(a, b core.Field) bool {
	if a.Type() != b.Type() {
		return false
	}
	left, err1 := json.Marshal(a)
	right, err2 := json.Marshal(b)
	if err1 != nil || err2 != nil {
		return false
	}
	var lm, rm map[string]any
	if json.Unmarshal(left, &lm) != nil || json.Unmarshal(right, &rm) != nil {
		return false
	}
	delete(lm, "id")
	delete(rm, "id")
	delete(lm, "name")
	delete(rm, "name")
	lb, _ := json.Marshal(lm)
	rb, _ := json.Marshal(rm)
	return bytes.Equal(lb, rb)
}

func collectionFingerprint(collections []*core.Collection) []string {
	result := make([]string, 0, len(collections))
	for _, c := range collections {
		b, _ := json.Marshal(c)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		delete(m, "created")
		delete(m, "updated")
		if c.Name == "users" {
			fields := []any{}
			for _, f := range c.Fields {
				if !f.GetSystem() {
					fields = append(fields, f)
				}
			}
			m["fields"] = fields
		}
		canonical, _ := json.Marshal(m)
		result = append(result, c.Name+":"+string(canonical))
	}
	sort.Strings(result)
	return result
}

func deployEnvironmentSchema(dev, prod core.App, token string) (EnvironmentSchemaDiff, error) {
	sources, err := schemaCollections(dev)
	if err != nil {
		return EnvironmentSchemaDiff{}, err
	}
	var diff EnvironmentSchemaDiff
	err = prod.RunInTransaction(func(tx core.App) error {
		targets, err := schemaCollections(tx)
		if err != nil {
			return err
		}
		diff, err = compareEnvironmentSchemas(sources, targets)
		if err != nil {
			return err
		}
		if token == "" || diff.Token != token {
			return errors.New("结构预览已过期，请重新检查后部署")
		}
		if len(diff.Changes) == 0 {
			return errors.New("当前没有待部署的数据库结构变更")
		}
		for _, change := range diff.Changes {
			if !change.Deployable {
				return fmt.Errorf("存在不能直接部署的结构变化：%s", change.Object)
			}
		}
		byName := make(map[string]*core.Collection, len(targets))
		for _, target := range targets {
			byName[target.Name] = target
		}
		pending := make([]*core.Collection, 0, len(sources))
		for _, source := range sources {
			target := byName[source.Name]
			if target == nil {
				if existing, err := tx.FindCollectionByNameOrId(source.Id); err == nil {
					return fmt.Errorf("集合 %s 的 ID 与 Production 集合 %s 冲突", source.Name, existing.Name)
				} else if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				pending = append(pending, source)
				continue
			}
			changed := false
			for _, field := range source.Fields {
				if target.Fields.GetByName(field.GetName()) != nil || (source.Name == "users" && field.GetSystem()) {
					continue
				}
				clone, err := cloneField(field)
				if err != nil {
					return err
				}
				target.Fields.Add(clone)
				changed = true
			}
			if source.Name != "users" {
				for _, index := range source.Indexes {
					if target.GetIndex(dbutils.ParseIndex(index).IndexName) == "" {
						target.Indexes = append(target.Indexes, index)
						changed = true
					}
				}
			}
			if changed {
				pending = append(pending, target)
			}
		}
		raw, err := json.Marshal(pending)
		if err != nil {
			return err
		}
		// Import saves all collections before validating references and rules.
		if err := tx.ImportCollectionsByMarshaledJSON(raw, false); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery("CREATE TABLE IF NOT EXISTS _sync_environment_deployments (id INTEGER PRIMARY KEY AUTOINCREMENT, token TEXT NOT NULL, changes TEXT NOT NULL, created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)").Execute(); err != nil {
			return err
		}
		changes, err := json.Marshal(diff.Changes)
		if err != nil {
			return err
		}
		_, err = tx.DB().NewQuery("INSERT INTO _sync_environment_deployments(token,changes) VALUES ({:token},{:changes})").Bind(dbx.Params{"token": diff.Token, "changes": string(changes)}).Execute()
		return err
	})
	return diff, err
}
func cloneField(field core.Field) (core.Field, error) {
	b, err := json.Marshal(core.FieldsList{field})
	if err != nil {
		return nil, err
	}
	var fields core.FieldsList
	if err = json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	if len(fields) != 1 {
		return nil, errors.New("字段结构无法解析")
	}
	return fields[0], nil
}

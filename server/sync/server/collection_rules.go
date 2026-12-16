package syncserver

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
	"gopkg.in/yaml.v3"

	"pebble/server/sync/streams"
)

const emptyStreams = "version: 1\nstreams: {}\n"

type collectionStream struct {
	Enabled       bool   `json:"enabled"`
	Query         string `json:"query"`
	AutoSubscribe bool   `json:"auto_subscribe"`
	Priority      int    `json:"priority"`
}

type collectionSyncRules struct {
	collectionStream
	Active   bool   `json:"active"`
	Pending  bool   `json:"pending"`
	ReadOnly string `json:"read_only,omitempty"`
	Error    string `json:"error,omitempty"`
}

func optionalConfig(ctx context.Context, tx *sql.Tx, status configStatus) (syncConfig, error) {
	cfg, err := readConfig(ctx, tx, status)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return cfg, err
}

func collectionRuleConfigs(ctx context.Context, tx *sql.Tx) (current, next syncConfig, err error) {
	current, err = optionalConfig(ctx, tx, active)
	if err != nil {
		return
	}
	next, err = optionalConfig(ctx, tx, processing)
	return
}

func collectionRuleError(e *core.CollectionRequestEvent, message string) error {
	return e.BadRequestError("无法创建集合。", validation.Errors{
		"syncRules": validation.NewError("validation_sync_rules", message),
	})
}

func (s *Store) bindCollectionCreate(app core.App, fileManaged bool) {
	app.OnCollectionCreateRequest().BindFunc(func(e *core.CollectionRequestEvent) error {
		var payload struct {
			SyncRules *collectionStream `json:"syncRules" form:"syncRules"`
		}
		if err := e.BindBody(&payload); err != nil {
			return collectionRuleError(e, "同步规则格式无效。")
		}
		if payload.SyncRules == nil || !payload.SyncRules.Enabled {
			return e.Next()
		}
		if fileManaged {
			return collectionRuleError(e, "当前环境通过 Sync Streams 文件管理规则。")
		}
		if !syncCollection(e.Collection) {
			return collectionRuleError(e, "该集合不支持同步配置。")
		}

		requestApp := e.App
		return requestApp.RunInTransaction(func(txApp core.App) error {
			// Run the collection save on the same Turso transaction used for
			// inspecting its new table and staging the sync configuration.
			tx, ok := txApp.NonconcurrentDB().(*dbx.Tx)
			if !ok {
				return errors.New("collection creation requires a database transaction")
			}
			builder, ok := tx.Builder.(interface{ Executor() dbx.Executor })
			if !ok {
				return errors.New("collection transaction does not expose its SQL executor")
			}
			sqlTx, ok := builder.Executor().(*sql.Tx)
			if !ok {
				return errors.New("collection transaction does not have a SQL transaction")
			}

			e.App = txApp
			defer func() { e.App = requestApp }()
			if err := e.Next(); err != nil {
				return err
			}

			ctx := e.Request.Context()
			current, next, err := collectionRuleConfigs(ctx, sqlTx)
			if err != nil {
				return err
			}
			base := current
			if next.ID != 0 {
				base = next
			}
			_, readOnly, err := rulesForCollection(base.Content, e.Collection.Name)
			if err != nil {
				return err
			}
			if readOnly != "" {
				return collectionRuleError(e, readOnly)
			}
			content, err := updateCollectionStream(ctx, sqlTx, base.Content, e.Collection.Name, *payload.SyncRules)
			if err != nil {
				return collectionRuleError(e, err.Error())
			}
			_, err = stageConfigTx(ctx, sqlTx, content, false, nil)
			var invalid *configValidationError
			if errors.As(err, &invalid) {
				return collectionRuleError(e, invalid.Error())
			}
			return err
		})
	})
}

func streamDocument(content string) (*yaml.Node, *yaml.Node, error) {
	if content == "" {
		content = emptyStreams
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return nil, nil, err
	}
	root := doc.Content[0]
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "streams" {
			return &doc, root.Content[i+1], nil
		}
	}
	mapping := &yaml.Node{Kind: yaml.MappingNode}
	root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "streams"}, mapping)
	return &doc, mapping, nil
}

func streamIndex(mapping *yaml.Node, table string) int {
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == table {
			return i
		}
	}
	return -1
}

func matchesSyncTable(pattern, table string) bool {
	return strings.EqualFold(pattern, table) ||
		(strings.HasSuffix(pattern, "%") && strings.HasPrefix(strings.ToLower(table), strings.ToLower(strings.TrimSuffix(pattern, "%"))))
}

func projectsTable(query streams.Query, table string) bool {
	return matchesSyncTable(query.Table, table) && strings.EqualFold(query.OutputTableFor(table), table)
}

func rulesForCollection(content, table string) (collectionStream, string, error) {
	rule := collectionStream{AutoSubscribe: true, Priority: 3}
	if content == "" {
		return rule, "", nil
	}
	plan, err := streams.Compile([]byte(content))
	if err != nil {
		return rule, "", err
	}
	var conflict string
	for _, stream := range plan.Streams {
		for _, query := range stream.Queries {
			if stream.Name != table && matchesSyncTable(query.Table, table) {
				rule.Enabled = true
				conflict = fmt.Sprintf("集合由同步流 %s 管理，请在环境的 Sync Streams YAML 中编辑。", stream.Name)
			}
			if stream.Name == table && !projectsTable(query, table) {
				conflict = fmt.Sprintf("同步流名称 %s 已有其他用途，请在环境的 Sync Streams YAML 中编辑。", stream.Name)
			}
		}
	}
	_, mapping, err := streamDocument(content)
	if err != nil {
		return rule, "", err
	}
	index := streamIndex(mapping, table)
	if index < 0 {
		return rule, conflict, nil
	}
	rule.Enabled = true
	rule.AutoSubscribe = false
	node := mapping.Content[index+1]
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		switch key {
		case "query":
			err = value.Decode(&rule.Query)
		case "auto_subscribe":
			err = value.Decode(&rule.AutoSubscribe)
		case "priority":
			err = value.Decode(&rule.Priority)
		default:
			conflict = "当前集合使用高级同步规则，请在环境的 Sync Streams YAML 中编辑。"
		}
		if err != nil {
			return rule, "", err
		}
	}
	return rule, conflict, nil
}

func (s *Store) collectionSyncRule(re *core.RequestEvent, fileManaged bool) error {
	col, err := re.App.FindCollectionByNameOrId(re.Request.PathValue("collection"))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !syncCollection(col)) {
		return re.NotFoundError("该集合不支持同步配置", nil)
	}
	if err != nil {
		return err
	}
	ctx := re.Request.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if re.Request.Method == http.MethodPut {
		if err := reserveConfigWriter(ctx, tx); err != nil {
			return err
		}
	}
	current, next, err := collectionRuleConfigs(ctx, tx)
	if err != nil {
		return err
	}
	base := current
	if next.ID != 0 {
		base = next
	}
	rule, readOnly, err := rulesForCollection(base.Content, col.Name)
	if err != nil {
		return err
	}
	activeRule, _, err := rulesForCollection(current.Content, col.Name)
	if err != nil {
		return err
	}
	if fileManaged {
		readOnly = "当前环境通过 Sync Streams 文件管理规则。"
	}
	response := collectionSyncRules{
		collectionStream: rule, Active: activeRule.Enabled, Pending: next.ID != 0 && rule != activeRule, ReadOnly: readOnly,
	}
	if re.Request.Method == http.MethodGet {
		if response.Pending {
			var message sql.NullString
			if err := tx.QueryRowContext(ctx, "SELECT last_error FROM _pebble_sync_sync_configs WHERE id=?", next.ID).Scan(&message); err != nil {
				return err
			}
			response.Error = message.String
		}
		return re.JSON(http.StatusOK, response)
	}
	if readOnly != "" {
		return re.BadRequestError(readOnly, nil)
	}
	var updated collectionStream
	if err := decode(re, &updated); err != nil {
		return re.BadRequestError("同步规则格式无效", err)
	}
	updated.Query = strings.TrimSpace(updated.Query)
	if !updated.Enabled && !rule.Enabled {
		return re.JSON(http.StatusOK, response)
	}
	content, err := updateCollectionStream(ctx, tx, base.Content, col.Name, updated)
	if err != nil {
		return re.BadRequestError(err.Error(), nil)
	}
	staged, err := stageConfigTx(ctx, tx, content, false, nil)
	if err != nil {
		return configDeployResult(re, staged, err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.notifySource()
	response.collectionStream = updated
	response.Pending = staged.Status != active && staged.ID != current.ID
	return re.JSON(http.StatusOK, response)
}

func updateCollectionStream(ctx context.Context, tx *sql.Tx, content, table string, rule collectionStream) ([]byte, error) {
	doc, mapping, err := streamDocument(content)
	if err != nil {
		return nil, err
	}
	index := streamIndex(mapping, table)
	if rule.Enabled {
		rule.Query = strings.TrimSpace(rule.Query)
		if rule.Query == "" {
			return nil, errors.New("请输入 Sync Streams SELECT 查询")
		}
		var node yaml.Node
		err := node.Encode(struct {
			Query         string `yaml:"query"`
			AutoSubscribe bool   `yaml:"auto_subscribe"`
			Priority      int    `yaml:"priority"`
		}{rule.Query, rule.AutoSubscribe, rule.Priority})
		if err != nil {
			return nil, err
		}
		if index >= 0 {
			mapping.Content[index+1] = &node
		} else {
			mapping.Style = 0
			mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: table}, &node)
		}
	} else if index >= 0 {
		mapping.Content = append(mapping.Content[:index], mapping.Content[index+2:]...)
	}
	var encoded bytes.Buffer
	encoder := yaml.NewEncoder(&encoded)
	encoder.SetIndent(2)
	if err := encoder.Encode(doc); err != nil {
		return nil, err
	}
	if !rule.Enabled {
		return encoded.Bytes(), nil
	}
	plan, err := streams.Compile(encoded.Bytes())
	if err != nil {
		return nil, err
	}
	columns, err := tableColumns(ctx, tx, table)
	if err != nil {
		return nil, err
	}
	for _, stream := range plan.Streams {
		if stream.Name != table {
			continue
		}
		for _, query := range stream.Queries {
			if !strings.EqualFold(query.Table, table) || !projectsTable(query, table) {
				return nil, errors.New("查询必须从当前集合读取并下发到同名表")
			}
			if err := query.Projection(table, columns).Validate(ctx); err != nil {
				return nil, fmt.Errorf("同步查询无效：%w", err)
			}
		}
	}
	return encoded.Bytes(), nil
}

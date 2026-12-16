// Package cloudmethods implements published JavaScript methods for Pebble.
package cloudmethods

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/pebble/pebble/core"
)

const (
	maxSource  = 64 << 10
	maxInput   = 64 << 10
	maxResult  = 128 << 10
	maxWrites  = 100
	maxReads   = 500
	maxPage    = 100
	maxCalls   = 40
	ownerField = "_created_by"
)

var (
	methodName = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)*$`)
	fieldName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	requestKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	errorCode  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

const (
	TriggerClient     = "client"
	TriggerRegistered = "auth.user.registered"
)

type Config struct {
	Trigger     string               `json:"trigger"`
	Description string               `json:"description"`
	Source      string               `json:"source"`
	Input       map[string]InputRule `json:"input"`
	Tables      map[string]Grant     `json:"tables"`
	fields      map[string]tableFields
}

type Grant struct {
	Read   bool `json:"read"`
	Insert bool `json:"insert"`
	Update bool `json:"update"`
	Delete bool `json:"delete"`
}

type tableFields struct {
	Read  []string `json:"read,omitempty"`
	Write []string `json:"write,omitempty"`
}

type storedConfig struct {
	Config
	Fields map[string]tableFields `json:"fields"`
}

func decodeConfig(raw string) (Config, error) {
	config, err := decodeValue[storedConfig]([]byte(raw))
	config.Config.fields = config.Fields
	if err == nil {
		err = config.Config.validate()
	}
	return config.Config, err
}

type clientError struct {
	Status   int             `json:"-"`
	Code     string          `json:"code"`
	Message  string          `json:"message"`
	Fields   []fieldIssue    `json:"fields,omitempty"`
	Location *sourceLocation `json:"location,omitempty"`
}

func (e *clientError) Error() string { return e.Message }

func reject(status int, code, message string) error {
	return &clientError{Status: status, Code: code, Message: message}
}

func invalid(message string) error { return reject(400, "INVALID_INPUT", message) }
func forbidden() error             { return reject(403, "FORBIDDEN", "集合或字段未获授权") }
func unavailable() error {
	return reject(409, "TARGET_UNAVAILABLE", "部分目标记录已不可用，请刷新")
}
func tooLarge() error {
	return reject(422, "BATCH_TOO_LARGE", "超出本次云方法的数据库操作上限")
}

func validName(name string) bool { return len(name) <= 100 && methodName.MatchString(name) }

func (c Config) writes() bool {
	for _, grant := range c.Tables {
		if grant.Insert || grant.Update || grant.Delete {
			return true
		}
	}
	return false
}

func (c Config) validate() error {
	if strings.TrimSpace(c.Source) == "" || len(c.Source) > maxSource || utf8.RuneCountInString(c.Description) > 400 {
		return invalid("请填写 JavaScript 源码，源码上限 64 KiB，说明上限 400 字")
	}
	if len(c.Input) > 32 || len(c.Tables) > 16 {
		return invalid("最多配置 32 个参数和 16 个集合")
	}
	if c.Trigger != TriggerClient && c.Trigger != TriggerRegistered {
		return invalid("请选择有效的触发方式")
	}
	if c.Trigger == TriggerRegistered && len(c.Input) != 0 {
		return invalid("用户注册事件由系统提供参数")
	}
	return validateRules(c.Input, 0)
}

func collectionGrant(app core.App, name string, grant Grant) (*core.Collection, error) {
	collection, err := lookupCollection(app, name)
	if err != nil {
		return nil, err
	}
	if grant.Read && collection.ListRule == nil && collection.ViewRule == nil {
		return nil, invalid("集合 " + name + " 的查询规则已锁定")
	}
	for _, access := range []struct {
		enabled bool
		rule    *string
		label   string
	}{
		{grant.Insert, collection.CreateRule, "新增"},
		{grant.Update, collection.UpdateRule, "修改"},
		{grant.Delete, collection.DeleteRule, "删除"},
	} {
		if access.enabled && access.rule == nil {
			return nil, invalid("集合 " + name + " 的" + access.label + "规则已锁定")
		}
	}
	return collection, nil
}

func (c Config) snapshotFields(app core.App) (map[string]tableFields, error) {
	snapshot := make(map[string]tableFields, len(c.Tables))
	for name, grant := range c.Tables {
		collection, err := collectionGrant(app, name, grant)
		if err != nil {
			return nil, err
		}
		var fields tableFields
		for _, field := range collection.Fields {
			if grant.Read && availableField(field, false) {
				fields.Read = append(fields.Read, field.GetName())
			}
			if (grant.Insert || grant.Update) && availableField(field, true) {
				fields.Write = append(fields.Write, field.GetName())
			}
		}
		snapshot[name] = fields
	}
	return snapshot, nil
}

func (c Config) validateSchema(app core.App) error {
	for name, grant := range c.Tables {
		collection, err := collectionGrant(app, name, grant)
		if err != nil {
			return err
		}
		fields := c.fields[name]
		for _, field := range fields.Read {
			if !availableField(collection.Fields.GetByName(field), false) {
				return invalid("集合 " + name + " 的查询字段不可用：" + field)
			}
		}
		for _, field := range fields.Write {
			if !availableField(collection.Fields.GetByName(field), true) {
				return invalid("集合 " + name + " 的写入字段不可用：" + field)
			}
		}
	}
	return nil
}

func allowedCollection(c *core.Collection) bool {
	return c != nil && c.IsBase() && !c.System && c.Name != "users" &&
		!strings.HasPrefix(c.Name, "_") && !strings.HasPrefix(c.Name, "sync_")
}

func lookupCollection(app core.App, name string) (*core.Collection, error) {
	if !fieldName.MatchString(name) {
		return nil, invalid("无效的集合名称")
	}
	col, err := app.FindCollectionByNameOrId(name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, invalid("集合不存在：" + name)
	}
	if err != nil {
		return nil, fmt.Errorf("查找集合 %s: %w", name, err)
	}
	if !allowedCollection(col) || col.Name != name {
		return nil, invalid("集合不可用于云方法：" + name)
	}
	return col, nil
}

func availableField(field core.Field, write bool) bool {
	if field == nil || field.GetHidden() || field.Type() == core.FieldTypePassword || field.Type() == core.FieldTypeFile {
		return false
	}
	return !write || (!field.GetSystem() && field.GetName() != "id" && field.Type() != core.FieldTypeAutodate)
}

func decodeValue[T any](data []byte) (T, error) {
	var out T
	if !json.Valid(data) {
		return out, errors.New("无效 JSON")
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&out)
	return out, err
}

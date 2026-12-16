package cloudmethods

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

type InputRule struct {
	Type      string               `json:"type"`
	Label     string               `json:"label,omitempty"`
	Required  bool                 `json:"required,omitempty"`
	MaxLength int                  `json:"maxLength,omitempty"`
	MinItems  int                  `json:"minItems,omitempty"`
	MaxItems  int                  `json:"maxItems,omitempty"`
	Items     *InputRule           `json:"items,omitempty"`
	Fields    map[string]InputRule `json:"fields,omitempty"`
	Unique    bool                 `json:"unique,omitempty"`
}

type fieldIssue struct {
	Path     string `json:"path"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

var inputTypes = map[string]string{
	"string": "文本", "number": "数字", "boolean": "布尔值", "object": "对象", "array": "数组",
	"null": "空值",
}

func validateRules(rules map[string]InputRule, depth int) error {
	if len(rules) > 32 {
		return invalid("每组最多配置 32 个参数")
	}
	for _, name := range slices.Sorted(maps.Keys(rules)) {
		if !fieldName.MatchString(name) || len(name) > 80 || (depth == 0 && name == "requestId") {
			return invalid("参数名称无效")
		}
		if err := rules[name].validate(name, depth); err != nil {
			return err
		}
	}
	return nil
}

func (rule InputRule) validate(name string, depth int) error {
	if depth > 4 || inputTypes[rule.Type] == "" || rule.Type == "null" ||
		utf8.RuneCountInString(rule.Label) > 80 ||
		rule.MaxLength < 0 || rule.MaxLength > maxInput || (rule.MaxLength > 0 && rule.Type != "string") ||
		rule.MinItems < 0 || rule.MaxItems < 0 || rule.MaxItems > maxReads ||
		(rule.MaxItems > 0 && rule.MinItems > rule.MaxItems) || rule.MinItems > maxReads ||
		(rule.Type != "array" && (rule.MinItems != 0 || rule.MaxItems != 0 || rule.Items != nil || rule.Unique)) ||
		(rule.Type != "object" && len(rule.Fields) > 0) {
		return invalid("无效的入参配置：" + name)
	}
	if rule.Type == "array" {
		if rule.Items == nil {
			return invalid("请选择数组元素类型：" + name)
		}
		return rule.Items.validate(name+"[]", depth+1)
	}
	return validateRules(rule.Fields, depth+1)
}

func inputType(value any) string {
	switch value.(type) {
	case string:
		return "string"
	case json.Number:
		return "number"
	case bool:
		return "boolean"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	default:
		return "null"
	}
}

func parseInput(raw json.RawMessage) (map[string]any, error) {
	if len(raw) > maxInput {
		return nil, invalid("输入上限 64 KiB")
	}
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	input, err := decodeValue[map[string]any](raw)
	if err != nil || input == nil {
		return nil, invalid("云方法输入必须是对象")
	}
	return input, nil
}

func (c Config) validateInput(input map[string]any, requireKey bool) error {
	issues := []fieldIssue{}
	key, _ := input["requestId"].(string)
	if requireKey && !requestKey.MatchString(key) {
		issues = append(issues, fieldIssue{Path: "requestId", Code: "INVALID_REQUEST_ID", Message: "写入方法需要有效的请求 ID"})
	}
	validateInputObject(input, c.Input, "", &issues)
	if len(issues) > 0 {
		return &clientError{Status: 400, Code: "INVALID_INPUT", Message: "请检查标出的参数", Fields: issues}
	}
	return nil
}

func validateInputObject(input map[string]any, rules map[string]InputRule, prefix string, issues *[]fieldIssue) {
	for _, name := range slices.Sorted(maps.Keys(rules)) {
		rule := rules[name]
		value, exists := input[name]
		if !exists && !rule.Required {
			continue
		}
		rule.check(value, exists, prefix+name, issues)
	}
	for _, name := range slices.Sorted(maps.Keys(input)) {
		if len(*issues) >= 64 {
			break
		}
		if _, ok := rules[name]; !ok && (prefix != "" || name != "requestId") {
			*issues = append(*issues, fieldIssue{Path: prefix + limitString(name, 80), Code: "UNKNOWN_PARAMETER", Message: "此参数未在方法中配置"})
		}
	}
}

func (rule InputRule) check(value any, exists bool, path string, issues *[]fieldIssue) {
	if len(*issues) >= 64 {
		return
	}
	appendIssue := func(code, message string, limit int) {
		*issues = append(*issues, fieldIssue{Path: path, Code: code, Message: message, Limit: limit})
	}
	text, isText := value.(string)
	if !exists || (rule.Required && isText && strings.TrimSpace(text) == "") {
		label := rule.Label
		if label == "" {
			label = path
		}
		appendIssue("REQUIRED", "请填写"+label, 0)
		return
	}
	actual := inputType(value)
	if actual != rule.Type {
		*issues = append(*issues, fieldIssue{Path: path, Code: "WRONG_TYPE", Expected: rule.Type, Actual: actual,
			Message: "需要" + inputTypes[rule.Type] + "，实际收到" + inputTypes[actual]})
		return
	}
	switch value := value.(type) {
	case string:
		length := utf8.RuneCountInString(value)
		if rule.MaxLength > 0 && length > rule.MaxLength {
			appendIssue("MAX_LENGTH", fmt.Sprintf("最多 %d 个字符，当前 %d 个", rule.MaxLength, length), rule.MaxLength)
		}
	case map[string]any:
		validateInputObject(value, rule.Fields, path+".", issues)
	case []any:
		if len(value) < rule.MinItems {
			appendIssue("MIN_ITEMS", fmt.Sprintf("至少 %d 项，当前 %d 项", rule.MinItems, len(value)), rule.MinItems)
		}
		if rule.MaxItems > 0 && len(value) > rule.MaxItems {
			appendIssue("MAX_ITEMS", fmt.Sprintf("最多 %d 项，当前 %d 项", rule.MaxItems, len(value)), rule.MaxItems)
		}
		seen := map[string]int{}
		for i, item := range value {
			if len(*issues) >= 64 {
				break
			}
			itemPath := fmt.Sprintf("%s[%d]", path, i)
			rule.Items.check(item, true, itemPath, issues)
			if rule.Unique {
				key, _ := json.Marshal(item)
				if first, exists := seen[string(key)]; exists {
					*issues = append(*issues, fieldIssue{Path: itemPath, Code: "DUPLICATE_ITEM", Message: fmt.Sprintf("与第 %d 项重复", first+1)})
				} else {
					seen[string(key)] = i
				}
			}
		}
	}
}

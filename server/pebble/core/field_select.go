package core

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/pebble/pebble/tools/list"
	"github.com/pebble/pebble/tools/types"
	validation "github.com/pocketbase/ozzo-validation/v4"
)

func init() {
	Fields[FieldTypeSelect] = func() Field {
		return &SelectField{}
	}
}

const FieldTypeSelect = "select"

var (
	_ Field        = (*SelectField)(nil)
	_ MultiValuer  = (*SelectField)(nil)
	_ DriverValuer = (*SelectField)(nil)
	_ SetterFinder = (*SelectField)(nil)
)

const (
	SelectTypeInt  = "int"
	SelectTypeText = "text"
	maxSelectCode  = 1<<53 - 1
)

// SelectOption defines an enum code and its optional display note.
type SelectOption struct {
	Code any    `json:"code"`
	Note string `json:"note"`
}

// SelectField stores one enum code or a JSON array of enum codes.
type SelectField struct {
	// Name (required) is the unique name of the field.
	Name string `form:"name" json:"name"`

	// Id is the unique stable field identifier.
	//
	// It is automatically generated from the name when adding to a collection FieldsList.
	Id string `form:"id" json:"id"`

	// System prevents the renaming and removal of the field.
	System bool `form:"system" json:"system"`

	// Hidden hides the field from the API response.
	Hidden bool `form:"hidden" json:"hidden"`

	// ---

	// Presentable hints the Dashboard UI to use the underlying
	// field record value in the relation preview label.
	Presentable bool `form:"presentable" json:"presentable"`

	// Help is an extra text explaining what the field is about.
	// It is usually shown in Dashboard UI under the field input.
	Help string `form:"help" json:"help"`

	// ValueType selects integer or text codes.
	ValueType string `form:"valueType" json:"valueType"`
	// Options lists the codes in display order.
	Options []SelectOption `form:"options" json:"options"`
	// NextCode is the allocation counter for integer options.
	NextCode int64 `form:"nextCode" json:"nextCode,omitempty"`

	// MaxSelect specifies the max allowed selected values.
	//
	// For multiple select the value must be > 1, otherwise fallbacks to single (default).
	MaxSelect int `form:"maxSelect" json:"maxSelect"`

	// Required will require the field value to be non-empty.
	Required bool `form:"required" json:"required"`
}

// Type implements [Field.Type] interface method.
func (f *SelectField) Type() string {
	return FieldTypeSelect
}

// GetId implements [Field.GetId] interface method.
func (f *SelectField) GetId() string {
	return f.Id
}

// SetId implements [Field.SetId] interface method.
func (f *SelectField) SetId(id string) {
	f.Id = id
}

// GetName implements [Field.GetName] interface method.
func (f *SelectField) GetName() string {
	return f.Name
}

// SetName implements [Field.SetName] interface method.
func (f *SelectField) SetName(name string) {
	f.Name = name
}

// GetSystem implements [Field.GetSystem] interface method.
func (f *SelectField) GetSystem() bool {
	return f.System
}

// SetSystem implements [Field.SetSystem] interface method.
func (f *SelectField) SetSystem(system bool) {
	f.System = system
}

// GetHidden implements [Field.GetHidden] interface method.
func (f *SelectField) GetHidden() bool {
	return f.Hidden
}

// SetHidden implements [Field.SetHidden] interface method.
func (f *SelectField) SetHidden(hidden bool) {
	f.Hidden = hidden
}

// IsMultiple implements [MultiValuer] interface and checks whether the
// current field options support multiple values.
func (f *SelectField) IsMultiple() bool {
	return f.MaxSelect > 1
}

// ColumnType implements Field.
func (f *SelectField) ColumnType(app App) string {
	if f.IsMultiple() {
		return "TEXT DEFAULT '[]' NOT NULL"
	}
	if f.ValueType == SelectTypeInt {
		return "INTEGER DEFAULT NULL"
	}
	return "TEXT DEFAULT NULL"
}

// NormalizeCode validates the shape of a scalar code independent of configured options.
func (f *SelectField) NormalizeCode(raw any) (any, error) {
	if f.ValueType == SelectTypeText {
		if code, ok := raw.(string); ok && code != "" && strings.TrimSpace(code) == code && !strings.ContainsRune(code, 0) {
			return code, nil
		}
		return nil, fmt.Errorf("应使用非空文本编码，收到 %s", enumInput(raw))
	}

	var code int64
	switch value := raw.(type) {
	case int:
		code = int64(value)
	case int32:
		code = int64(value)
	case int64:
		code = value
	case float64:
		if math.Trunc(value) != value || value < 0 || value > maxSelectCode || math.IsNaN(value) {
			return nil, fmt.Errorf("应使用非负安全整数编码，收到 %s", enumInput(raw))
		}
		code = int64(value)
	case json.Number:
		var err error
		code, err = value.Int64()
		if err != nil {
			return nil, fmt.Errorf("应使用非负安全整数编码，收到 %s", enumInput(raw))
		}
	default:
		return nil, fmt.Errorf("应使用非负安全整数编码，收到 %s", enumInput(raw))
	}
	if code < 0 || code > maxSelectCode {
		return nil, fmt.Errorf("应使用非负安全整数编码，收到 %s", enumInput(raw))
	}
	return code, nil
}

func enumInput(raw any) string {
	if value, ok := raw.(string); ok {
		return strconv.Quote(value)
	}
	return fmt.Sprint(raw)
}

// PrepareValue normalizes values from typed write paths and initializes empty values.
func (f *SelectField) PrepareValue(record *Record, raw any) (any, error) {
	if f.IsMultiple() {
		if raw == nil {
			return []any{}, nil
		}
		return f.prepareCodes(raw, false)
	}
	if raw == nil {
		return nil, nil
	}
	return f.NormalizeCode(raw)
}

// prepareStoredValue reads values scanned through dbx.NullStringMap.
func (f *SelectField) prepareStoredValue(raw string) (any, error) {
	if f.IsMultiple() {
		var items []any
		if err := json.Unmarshal([]byte(raw), &items); err != nil {
			return nil, err
		}
		return f.prepareCodes(items, false)
	}
	if f.ValueType == SelectTypeInt {
		return f.NormalizeCode(json.Number(raw))
	}
	return f.NormalizeCode(raw)
}

func (f *SelectField) prepareCodes(raw any, scalar bool) ([]any, error) {
	items := reflect.ValueOf(raw)
	if !items.IsValid() || (items.Kind() != reflect.Slice && items.Kind() != reflect.Array) {
		if scalar {
			code, err := f.NormalizeCode(raw)
			return []any{code}, err
		}
		return nil, fmt.Errorf("应使用枚举编码数组")
	}
	codes := make([]any, items.Len())
	seen := make(map[any]struct{}, items.Len())
	for i := range codes {
		code, err := f.NormalizeCode(items.Index(i).Interface())
		if err != nil {
			return nil, fmt.Errorf("[%d] %w", i, err)
		}
		if _, ok := seen[code]; ok {
			return nil, fmt.Errorf("[%d] 编码 %s 重复", i, enumInput(code))
		}
		seen[code] = struct{}{}
		codes[i] = code
	}
	return codes, nil
}

type invalidSelectValue struct{ message string }

// DriverValue implements DriverValuer.
func (f *SelectField) DriverValue(record *Record) (driver.Value, error) {
	raw := record.GetRaw(f.Name)
	if invalid, ok := raw.(invalidSelectValue); ok {
		return nil, validation.Errors{f.Name: validation.NewError("validation_invalid_enum", invalid.message)}
	}
	value, err := f.PrepareValue(record, raw)
	if err != nil {
		return nil, validation.Errors{f.Name: validation.NewError("validation_invalid_enum", err.Error())}
	}
	if !f.IsMultiple() {
		return value, nil
	}
	return types.JSONArray[any](value.([]any)), nil
}

// ValidateValue implements Field.
func (f *SelectField) ValidateValue(ctx context.Context, app App, record *Record) error {
	raw := record.GetRaw(f.Name)
	if invalid, ok := raw.(invalidSelectValue); ok {
		return validation.NewError("validation_invalid_enum", invalid.message)
	}
	value, err := f.PrepareValue(record, raw)
	if err != nil {
		return validation.NewError("validation_invalid_enum", err.Error())
	}
	var codes []any
	if f.IsMultiple() {
		codes = value.([]any)
	} else if value != nil {
		codes = []any{value}
	}
	if len(codes) == 0 && f.Required {
		return validation.ErrRequired
	}
	if len(codes) > max(f.MaxSelect, 1) {
		return validation.NewError("validation_too_many_values", fmt.Sprintf("最多选择 %d 项，当前提交了 %d 项", f.MaxSelect, len(codes)))
	}
	allowed := make(map[any]bool, len(f.Options))
	for _, option := range f.Options {
		if code, err := f.NormalizeCode(option.Code); err == nil {
			allowed[code] = true
		}
	}
	for i, code := range codes {
		if !allowed[code] {
			message := fmt.Sprintf("编码 %s 不在该字段的选项中", enumInput(code))
			if f.IsMultiple() {
				message = fmt.Sprintf("[%d] %s", i, message)
			}
			return validation.NewError("validation_invalid_enum_code", message)
		}
	}
	return nil
}

// ValidateSettings implements Field. New integer options may omit their code.
func (f *SelectField) ValidateSettings(ctx context.Context, app App, collection *Collection) error {
	if err := validation.ValidateStruct(f,
		validation.Field(&f.Id, validation.By(DefaultFieldIdValidationRule)),
		validation.Field(&f.Name, validation.By(DefaultFieldNameValidationRule)),
		validation.Field(&f.Help, validation.By(DefaultFieldHelpValidationRule)),
		validation.Field(&f.ValueType, validation.Required, validation.In(SelectTypeInt, SelectTypeText)),
		validation.Field(&f.MaxSelect, validation.Min(0)),
	); err != nil {
		return err
	}
	return f.validateOptions()
}

func (f *SelectField) validateOptions() error {
	if f.Required && len(f.Options) == 0 {
		return validation.Errors{"options": validation.ErrRequired}
	}
	seen := make(map[any]bool, len(f.Options))
	for i, option := range f.Options {
		if f.ValueType == SelectTypeInt && option.Code == nil {
			continue
		}
		code, err := f.NormalizeCode(option.Code)
		if err == nil && seen[code] {
			err = fmt.Errorf("编码 %s 重复", enumInput(code))
		}
		if err != nil {
			return selectOptionValueError(i, err.Error())
		}
		seen[code] = true
	}
	return nil
}

// FindSetter implements SetterFinder.
func (f *SelectField) FindSetter(key string) SetterFunc {
	switch key {
	case f.Name:
		return f.setValue
	case "+" + f.Name:
		return f.prependValue
	case f.Name + "+":
		return f.appendValue
	case f.Name + "-":
		return f.subtractValue
	default:
		return nil
	}
}

func (f *SelectField) setValue(record *Record, raw any) {
	if invalid, ok := raw.(invalidSelectValue); ok {
		record.SetRaw(f.Name, invalid)
		return
	}
	if raw == nil && f.IsMultiple() {
		record.SetRaw(f.Name, invalidSelectValue{"应使用枚举编码数组，使用 [] 清空"})
		return
	}
	value, err := f.PrepareValue(record, raw)
	if err != nil {
		record.SetRaw(f.Name, invalidSelectValue{err.Error()})
		return
	}
	record.SetRaw(f.Name, value)
}

func (f *SelectField) prependValue(record *Record, raw any) {
	f.modifyValue(record, raw, "prepend")
}

func (f *SelectField) appendValue(record *Record, raw any) {
	f.modifyValue(record, raw, "append")
}

func (f *SelectField) subtractValue(record *Record, raw any) {
	f.modifyValue(record, raw, "remove")
}

func (f *SelectField) modifyValue(record *Record, raw any, op string) {
	if !f.IsMultiple() {
		record.SetRaw(f.Name, invalidSelectValue{"只有多选枚举支持追加或移除"})
		return
	}
	codes, err := f.prepareCodes(raw, true)
	if err != nil {
		record.SetRaw(f.Name, invalidSelectValue{err.Error()})
		return
	}
	current, err := f.PrepareValue(record, record.GetRaw(f.Name))
	if err != nil {
		return
	}
	items := current.([]any)
	switch op {
	case "remove":
		items = list.SubtractSlice(items, codes)
	case "prepend":
		items = append(codes, list.SubtractSlice(items, codes)...)
	case "append":
		items = append(items, list.SubtractSlice(codes, items)...)
	}
	f.setValue(record, items)
}

package core

import (
	"fmt"
	"reflect"
	"strconv"

	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
)

func selectTypeChanged(before, after Field) bool {
	old, oldOK := before.(*SelectField)
	next, nextOK := after.(*SelectField)
	return oldOK && nextOK && old.ValueType != next.ValueType
}

func protectedAccountEnum(table, field string) bool {
	return table == "users" && (field == "account_type" || field == "status")
}

func prepareCollectionSelectFields(app App, next, old *Collection) error {
	for index, field := range next.Fields {
		enum, ok := field.(*SelectField)
		if !ok {
			continue
		}
		var before *SelectField
		if old != nil {
			before, _ = old.Fields.GetById(enum.Id).(*SelectField)
		}
		if err := prepareCollectionSelectField(app, enum, before, old); err != nil {
			if _, ok := err.(validation.Errors); !ok {
				return err
			}
			return validation.Errors{"fields": validation.Errors{strconv.Itoa(index): err}}
		}
	}
	return nil
}

func prepareCollectionSelectField(app App, next, before *SelectField, old *Collection) error {
	sameType := before != nil && before.ValueType == next.ValueType
	if next.Options == nil {
		next.Options = []SelectOption{}
	}
	if before != nil && before.ValueType != "" && protectedAccountEnum(old.Name, before.Name) {
		if !sameType || next.IsMultiple() || !next.Required || !reflect.DeepEqual(before.Options, next.Options) {
			return selectOptionError("系统账号字段使用固定选项")
		}
	}
	if err := next.validateOptions(); err != nil {
		return err
	}
	if sameType && before.IsMultiple() == next.IsMultiple() {
		if err := checkRemovedSelectOptions(app, next, before, old); err != nil {
			return err
		}
	}
	if next.ValueType != SelectTypeInt {
		next.NextCode = 0
		return nil
	}

	// The client echoes the counter from the schema it edited. Comparing it
	// inside this transaction prevents a stale edit from reusing an allocation.
	var firstUnused int64
	known := map[any]bool{}
	if sameType {
		firstUnused = before.NextCode
		if next.NextCode != firstUnused {
			return selectOptionError("选项已更新，请刷新后重试")
		}
		for _, option := range before.Options {
			code, _ := before.NormalizeCode(option.Code)
			known[code] = true
		}
	}
	counter := firstUnused
	for i := range next.Options {
		option := &next.Options[i]
		if option.Code != nil {
			code, _ := next.NormalizeCode(option.Code)
			number := code.(int64)
			if number < firstUnused && !known[code] {
				message := fmt.Sprintf("新增选项的值至少为 %d", firstUnused)
				return selectOptionValueError(i, message)
			}
			counter = max(counter, number+1)
			option.Code = code
		}
	}
	for i := range next.Options {
		if next.Options[i].Code == nil {
			if counter > maxSelectCode {
				return selectOptionError("整数编码已达到上限")
			}
			next.Options[i].Code = counter
			counter++
		}
	}
	next.NextCode = counter
	return nil
}

func checkRemovedSelectOptions(app App, next, before *SelectField, collection *Collection) error {
	retained := make(map[any]bool, len(next.Options))
	for _, option := range next.Options {
		if code, err := next.NormalizeCode(option.Code); err == nil {
			retained[code] = true
		}
	}
	column := app.DB().QuoteSimpleColumnName(before.Name)
	test := column + " = {:code}"
	if before.IsMultiple() {
		test = "EXISTS (SELECT 1 FROM json_each(" + column + ") WHERE value = {:code})"
	}
	for _, option := range before.Options {
		code, err := before.NormalizeCode(option.Code)
		if err != nil || retained[code] {
			continue
		}
		var count int
		err = app.DB().Select("count(*)").From(collection.Name).Where(dbx.NewExp(test, dbx.Params{"code": code})).Row(&count)
		if err != nil {
			return err
		}
		if count > 0 {
			return selectOptionError(fmt.Sprintf("编码 %s 仍被 %d 条记录使用", enumInput(code), count))
		}
	}
	return nil
}

func selectOptionError(message string) error {
	return validation.Errors{"options": validation.NewError("validation_enum_options", message)}
}

func selectOptionValueError(index int, message string) error {
	return validation.Errors{"options": validation.Errors{strconv.Itoa(index): validation.Errors{
		"code": validation.NewError("validation_invalid_enum_code", message),
	}}}
}

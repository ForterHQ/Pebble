package sync

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
)

func diffObjects(before, after string) (string, error) {
	old, err := decodeObject(before)
	if err != nil {
		return "", err
	}
	next, err := decodeObject(after)
	if err != nil {
		return "", err
	}
	patch := make(map[string]any)
	for key, value := range next {
		if value != nil && !reflect.DeepEqual(value, old[key]) {
			patch[key] = value
		}
	}
	for key, value := range old {
		if value != nil && next[key] == nil {
			patch[key] = nil
		}
	}
	raw, err := json.Marshal(patch)
	return string(raw), err
}

// DiffJSON computes the shallow patch used by SQLite write capture.
func DiffJSON(before, after string) (string, error) { return diffObjects(before, after) }

func decodeObject(raw string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if !json.Valid([]byte(raw)) || dec.Decode(&obj) != nil || obj == nil {
		return nil, errors.New("expected JSON object")
	}
	normalizeJSONNumbers(obj)
	return obj, nil
}

func normalizeJSONNumbers(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			value[key] = normalizeJSONNumbers(child)
		}
	case []any:
		for i, child := range value {
			value[i] = normalizeJSONNumbers(child)
		}
	case json.Number:
		if _, err := value.Int64(); err == nil {
			return value
		}
		if _, err := strconv.ParseUint(string(value), 10, 64); err == nil {
			return value
		}
		if real, err := value.Float64(); err == nil {
			number := strconv.FormatFloat(real, 'g', -1, 64)
			if !strings.ContainsAny(number, ".eE") {
				number += ".0"
			}
			return json.Number(number)
		}
	}
	return value
}

func mergeObjects(values ...string) (string, error) {
	var result bytes.Buffer
	result.WriteByte('{')
	for _, value := range values {
		if len(value) < 2 || value[0] != '{' || value[len(value)-1] != '}' {
			return "", errors.New("expected JSON object")
		}
		if len(value) == 2 {
			continue
		}
		if result.Len() > 1 {
			result.WriteByte(',')
		}
		result.WriteString(value[1 : len(value)-1])
	}
	result.WriteByte('}')
	return result.String(), nil
}

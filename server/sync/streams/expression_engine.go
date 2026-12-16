package streams

import (
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mattn/go-sqlite3"
)

const expressionErrorPrefix = "Sync expression: "

var ruleDB = openRuleDB()

func openRuleDB() *sql.DB {
	const driver = "pebble-stream-rules"
	sql.Register(driver, &sqlite3.SQLiteDriver{ConnectHook: func(conn *sqlite3.SQLiteConn) error {
		for name, function := range map[string]any{
			"base64":       encodeBase64,
			"json_keys":    objectKeys,
			"uuid_blob":    uuidBytes,
			"st_asgeojson": geometryGeoJSON,
			"st_astext":    geometryText,
			"st_x":         func(v any) (any, error) { return geometryOrdinate(v, 0) },
			"st_y":         func(v any) (any, error) { return geometryOrdinate(v, 1) },
		} {
			if err := conn.RegisterFunc(name, function, true); err != nil {
				return err
			}
		}
		return nil
	}})
	db, err := sql.Open(driver, ":memory:")
	if err != nil {
		panic(err)
	}
	db.SetMaxIdleConns(4)
	return db
}

func expressionText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	default:
		return ""
	}
}

func encodeBase64(value any) any {
	switch v := value.(type) {
	case []byte:
		if v == nil {
			return nil
		}
		return base64.StdEncoding.EncodeToString(v)
	default:
		return base64.StdEncoding.EncodeToString([]byte(expressionText(v)))
	}
}

func objectKeys(text string) (string, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &object); err != nil || object == nil {
		return "", errors.New(expressionErrorPrefix + "json_keys expects a JSON object")
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	encoded, err := marshal(keys)
	return string(encoded), err
}

func uuidBytes(text string) ([]byte, error) {
	parts := strings.Split(text, "-")
	lengths := []int{8, 4, 4, 4, 12}
	if len(parts) == len(lengths) {
		valid := true
		for i, part := range parts {
			valid = valid && len(part) == lengths[i]
		}
		if valid {
			id, err := hex.DecodeString(strings.Join(parts, ""))
			if err == nil {
				return id, nil
			}
		}
	}
	return nil, fmt.Errorf("%suuid_blob expects a UUID", expressionErrorPrefix)
}

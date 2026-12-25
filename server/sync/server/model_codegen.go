package syncserver

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Only metadata used by client-side fields is exported.
type modelField struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	Required        bool     `json:"required"`
	Hidden          bool     `json:"hidden,omitempty"`
	OnlyInt         bool     `json:"onlyInt,omitempty"`
	Min             any      `json:"min,omitempty"`
	Max             any      `json:"max,omitempty"`
	MaxSize         int64    `json:"maxSize,omitempty"`
	MimeTypes       []string `json:"mimeTypes,omitempty"`
	MinSelect       int      `json:"minSelect,omitempty"`
	MaxSelect       int      `json:"maxSelect,omitempty"`
	CascadeDelete   bool     `json:"cascadeDelete,omitempty"`
	Protected       bool     `json:"protected,omitempty"`
	Default         any      `json:"default,omitempty"`
	BacklinkName    string   `json:"backlinkName,omitempty"`
	BacklinkThrough string   `json:"backlinkThrough,omitempty"`
	BacklinkCount   string   `json:"backlinkCount,omitempty"`
	RelationCount   bool     `json:"relationCount,omitempty"`
	Options         []struct {
		Code   any    `json:"code"`
		Note   string `json:"note"`
		Symbol string `json:"symbol,omitempty"`
	} `json:"options,omitempty"`
}

var modelIdentifier = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9_]*$")

// clientProperty converts database-style snake_case names to lower camel case.
// Existing names without underscores are preserved so already valid client names
// do not change unexpectedly during generation.
func clientProperty(name string) string {
	if !strings.ContainsRune(name, '_') {
		return name
	}
	words := strings.FieldsFunc(name, func(r rune) bool { return r == '_' })
	if len(words) == 0 {
		return name
	}
	result := strings.ToLower(words[0])
	for _, word := range words[1:] {
		word = strings.ToLower(word)
		if word == "" {
			continue
		}
		result += strings.ToUpper(word[:1]) + word[1:]
	}
	return result
}

// 属性名还要用于草稿和构造参数，不能遮蔽宏提供的成员。
func swiftProperty(name string) string {
	const reserved = " associatedtype class deinit enum extension fileprivate func import init inout internal let open operator private precedencegroup protocol public rethrows static struct subscript typealias var break case catch continue default defer do else fallthrough for guard if in repeat return throw switch where while as Any false is nil self Self super throws true try actor async await some any new fields state syncState isValid isDeleted tableName modelSchema edit snapshot description hashValue isNew changedFields hasChanges validationErrors reset validate link append remove replace relationState Draft Snapshot Fields "
	name = clientProperty(name)
	if strings.Contains(reserved, " "+name+" ") {
		return name + "Value"
	}
	return name
}

func rustProperty(name string) string {
	const reserved = " as break const continue crate else enum extern false fn for if impl in let loop match mod move mut pub ref return self Self static struct super trait true type unsafe use where while async await dyn abstract become box do final macro override priv typeof unsized virtual yield try union gen raw "
	name = clientProperty(name)
	if strings.Contains(reserved, " "+name+" ") {
		return name + "Value"
	}
	return name
}

func upperSnake(name string) string {
	var result strings.Builder
	for i, r := range name {
		if i > 0 && unicode.IsUpper(r) {
			result.WriteByte('_')
		}
		result.WriteRune(unicode.ToUpper(r))
	}
	return result.String()
}

func modelName(name string) string {
	words := strings.FieldsFunc(name, func(r rune) bool { return r == '_' })
	var result string
	for _, word := range words {
		result += strings.ToUpper(word[:1]) + word[1:]
	}
	return result
}

func literal(text string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range text {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\t':
			b.WriteString("\\t")
		default:
			if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
				fmt.Fprintf(&b, "\\u{%x}", r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// GenerateModels is shared by the CLI and the authenticated admin preview.
func GenerateModels(raw []byte, language string) (string, error) {
	var schema clientSchema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return "", err
	}
	source, _, err := generateModels(schema, language)
	return source, err
}

func swiftModelProperties(table clientTable, relations map[string]string) (map[string]string, map[string]bool, error) {
	properties := make(map[string]string)
	used := make(map[string]bool)
	for _, column := range table.Columns {
		if column.LogicalType == "relation_array" {
			continue
		}
		if relations[table.Name+"."+column.Name] == "" && column.LogicalType != "file" && column.LogicalType != "file_array" {
			continue
		}
		key := swiftProperty(column.Name) + "ID"
		if column.LogicalType == "file_array" {
			key = strings.TrimSuffix(swiftProperty(column.Name), "s") + "IDs"
		}
		if used[key] {
			return nil, nil, fmt.Errorf("关联主键名称冲突 %s.%s", table.Name, key)
		}
		used[key] = true
	}
	for _, column := range table.Columns {
		if !modelIdentifier.MatchString(column.Name) || column.Name == "id" || column.LogicalType == "relation_array" {
			continue
		}
		name := swiftProperty(column.Name)
		for used[name] {
			name += "Value"
		}
		properties[column.Name], used[name] = name, true
	}
	return properties, used, nil
}

func swiftBacklinks(schema clientSchema, names, relations map[string]string, properties map[string]map[string]string, used map[string]map[string]bool) (map[string][]string, error) {
	tables := make(map[string]clientTable, len(schema.Tables))
	for _, table := range schema.Tables {
		tables[table.Name] = table
	}
	backlinks := make(map[string][]string)
	for _, link := range schema.Relations {
		if link.Array {
			continue
		}
		source, owner := tables[link.Source], tables[link.Target]
		sourceProperty := properties[link.Source][link.Field]
		if sourceProperty == "" {
			continue
		}
		var spec *modelField
		for _, column := range source.Columns {
			if column.Name == link.Field {
				spec = column.Field
				break
			}
		}
		if spec == nil || spec.BacklinkName == "" {
			continue
		}
		if !modelIdentifier.MatchString(spec.BacklinkName) {
			return nil, fmt.Errorf("反向关联属性名称无效 %s.%s", owner.Name, spec.BacklinkName)
		}
		model := names[source.Name]
		annotation := "Backlink"
		parameters := []string{"\\" + model + "." + sourceProperty}
		if spec.BacklinkThrough != "" {
			through := ""
			for _, column := range source.Columns {
				if column.Field != nil && column.Field.ID == spec.BacklinkThrough {
					through = column.Name
					break
				}
			}
			target := relations[source.Name+"."+through]
			if through == "" || target == "" || properties[source.Name][through] == "" {
				continue // The through target needs its own authorized projection.
			}
			annotation = "Through"
			parameters = append(parameters, "target: \\"+model+"."+properties[source.Name][through])
			model = target
		}
		for _, column := range owner.Columns {
			if column.Field != nil && column.Field.ID == spec.BacklinkCount && column.Field.RelationCount &&
				properties[owner.Name][column.Name] != "" && (column.Writable == nil || !*column.Writable) {
				parameters = append(parameters, "count: \\"+names[owner.Name]+"."+properties[owner.Name][column.Name])
			}
		}
		property := swiftProperty(spec.BacklinkName)
		if used[owner.Name][property] {
			return nil, fmt.Errorf("反向关联名称冲突 %s.%s", owner.Name, property)
		}
		used[owner.Name][property] = true
		backlinks[owner.Name] = append(backlinks[owner.Name], fmt.Sprintf("    @%s(%s) var %s: ToMany<%s>\n",
			annotation, strings.Join(parameters, ", "), property, model))
	}
	return backlinks, nil
}

func generateModels(schema clientSchema, language string) (string, string, error) {
	var out strings.Builder
	var filename string
	switch language {
	case "swift":
		filename = "AppModels.swift"
		out.WriteString("// Pebble 自动生成。业务逻辑请写在独立 extension 中。\nimport Foundation\nimport PebbleSDK\n\n")
	case "rust":
		filename = "models.rs"
		out.WriteString("// Pebble 自动生成。业务逻辑请写在独立 impl 中。\nuse pebble::{Model, Field};\nuse serde::{Serialize, Deserialize};\n\n")
	default:
		return "", "", fmt.Errorf("请选择 swift 或 rust")
	}
	names := map[string]string{}
	used := map[string]bool{}
	for _, t := range schema.Tables {
		if !modelIdentifier.MatchString(t.Name) {
			return "", "", fmt.Errorf("模型表名无效 %q", t.Name)
		}
		name := modelName(t.Name)
		switch {
		case strings.HasSuffix(name, "ies") && len(name) > 4:
			name = strings.TrimSuffix(name, "ies") + "y"
		case strings.HasSuffix(name, "sses"), strings.HasSuffix(name, "xes"), strings.HasSuffix(strings.ToLower(name), "statuses"):
			name = strings.TrimSuffix(name, "es")
		case strings.HasSuffix(name, "s") && !strings.HasSuffix(name, "ss") && !strings.HasSuffix(name, "us") && !strings.HasSuffix(name, "is") && len(name) > 1:
			name = strings.TrimSuffix(name, "s")
		}
		if strings.Contains(" AppModels String Double Int Int64 Date URL Data Bool Field Model Self Value GeoPoint PebbleFile ModelSchema QueryField RelationField ToOne ToMany ModelDraft ModelRecord Database PebbleEntity PebbleModel Draft Snapshot Fields Sendable Codable Equatable Decoder Encoder Option Vec Serialize Deserialize ", " "+name+" ") {
			name += "Record"
		}
		if used[name] {
			return "", "", fmt.Errorf("模型名冲突 %s", name)
		}
		used[name] = true
		names[t.Name] = name
	}
	targets := map[string]string{}
	for _, r := range schema.Relations {
		if !r.Array {
			targets[r.Source+"."+r.Field] = names[r.Target]
		}
	}
	properties := map[string]map[string]string{}
	usedProperties := map[string]map[string]bool{}
	backlinks := map[string][]string{}
	if language == "swift" {
		for _, table := range schema.Tables {
			fields, used, err := swiftModelProperties(table, targets)
			if err != nil {
				return "", "", err
			}
			properties[table.Name], usedProperties[table.Name] = fields, used
		}
		var err error
		backlinks, err = swiftBacklinks(schema, names, targets, properties, usedProperties)
		if err != nil {
			return "", "", err
		}
	}
	models := []string{}
	for _, t := range schema.Tables {
		name := names[t.Name]
		if language == "rust" {
			writeRustModel(&out, t, name)
			continue
		}
		var props strings.Builder
		for _, c := range t.Columns {
			prop := properties[t.Name][c.Name]
			if prop == "" {
				continue
			}
			typ, kind, initial := "String", "text", ""
			switch c.Type {
			case "integer":
				typ, kind, initial = "Int64", "integer", " = 0"
			case "real":
				typ, kind, initial = "Double", "number", " = 0"
			case "json":
				typ, kind = "Value?", "json"
			case "text":
				initial = " = \"\""
			}
			marker := ""
			spec := c.Field
			args := []string{literal(c.Name)}
			if spec != nil {
				if spec.OnlyInt {
					typ, kind = "Int64", "number"
				}
				if spec.Type == "autodate" {
					marker = "@ReadOnly "
				}
			}
			switch c.LogicalType {
			case "bool":
				typ, kind, initial = "Bool", "bool", " = false"
			case "date":
				typ, kind, initial = "Date?", "date", ""
			case "geo":
				typ, kind, initial = "GeoPoint?", "geo", ""
			case "json":
				typ, kind, initial = "Value?", "json", ""
			case "relation":
				target := targets[t.Name+"."+c.Name]
				if target != "" {
					marker = "@Relation "
					typ = "ToOne<" + target + ">"
				} else {
					typ = "String?"
				}
				kind, initial = "relation", ""
			case "file", "file_array":
				marker = "@File "
				typ, kind, initial = "PebbleFile?", "file", ""
				if c.LogicalType == "file_array" {
					typ, kind = "[PebbleFile]", "fileArray"
				}
			case "enum_int", "enum_text", "enum_int_array", "enum_text_array":
				enum := name + modelName(c.Name)
				if used[enum] {
					return "", "", fmt.Errorf("枚举名称冲突 %s", enum)
				}
				used[enum] = true
				raw := "String"
				kind = "enumText"
				if strings.HasPrefix(c.LogicalType, "enum_int") {
					raw = "Int64"
					kind = "enumInt"
				}
				if spec != nil && len(spec.Options) > 0 {
					writeSwiftEnum(&out, enum, raw, spec)
				} else {
					enum = raw
				}
				typ, initial = enum+"?", ""
				if strings.HasSuffix(c.LogicalType, "_array") {
					typ = "[" + enum + "]"
					kind += "Array"
				}
			}
			if c.Writable == nil || !*c.Writable {
				if marker != "@ReadOnly " {
					marker = "@ReadOnly " + marker
				}
				if !strings.HasSuffix(typ, "?") && !strings.HasPrefix(typ, "[") && !strings.HasPrefix(typ, "ToOne<") {
					typ += "?"
					initial = ""
				}
			}
			args = append(args, "kind: ."+kind)
			if c.Required != nil && *c.Required {
				args = append(args, "required: true")
				initial = ""
			}
			if spec != nil {
				if min, ok := spec.Min.(float64); ok && (min != 0 || spec.Type == "number") {
					args = append(args, fmt.Sprintf("min: %v", min))
				}
				if max, ok := spec.Max.(float64); ok && (max != 0 || spec.Type == "number") {
					args = append(args, fmt.Sprintf("max: %v", max))
				}
				if spec.MinSelect > 0 {
					args = append(args, fmt.Sprintf("min: %d", spec.MinSelect))
				}
				if spec.MaxSelect > 1 {
					args = append(args, fmt.Sprintf("max: %d", spec.MaxSelect))
				}
				args = append(args, "fieldID: "+literal(spec.ID))
				if spec.OnlyInt {
					args = append(args, "integerOnly: true")
				}
				if len(spec.Options) > 0 {
					choices := []string{}
					for _, opt := range spec.Options {
						choices = append(choices, optionCode(opt.Code))
					}
					args = append(args, "choices: ["+strings.Join(choices, ", ")+"]")
				}
				if spec.CascadeDelete {
					args = append(args, "deleteRule: .cascade")
				}
			}
			fmt.Fprintf(&props, "    /// %s.%s\n    %s@Field(%s)\n    var %s: %s%s\n\n", t.Name, c.Name, marker, strings.Join(args, ", "), prop, typ, initial)
		}
		for _, declaration := range backlinks[t.Name] {
			props.WriteString(declaration)
		}
		fmt.Fprintf(&out, "@PebbleModel(%s)\nfinal class %s {\n%s}\n\n", literal(t.Name), name, props.String())
		models = append(models, name+".self")
	}
	if language == "swift" {
		fmt.Fprintf(&out, "@MainActor enum AppModels {\n    static let synced: [any PebbleEntity.Type] = [%s]\n}\n", strings.Join(models, ", "))
	}
	return out.String(), filename, nil
}

func optionCode(code any) string {
	if text, ok := code.(string); ok {
		return literal(text)
	}
	if n, ok := code.(float64); ok {
		return strconv.FormatFloat(n, 'f', 0, 64)
	}
	return "0"
}

func writeSwiftEnum(out *strings.Builder, name, raw string, spec *modelField) {
	fmt.Fprintf(out, "enum %s: Codable, Sendable, Equatable {\n", name)
	var decode, encode, label strings.Builder
	used := map[string]bool{}
	for i, opt := range spec.Options {
		code := optionCode(opt.Code)
		symbol := opt.Symbol
		if symbol == "" {
			symbol, _ = opt.Code.(string)
		}
		if !modelIdentifier.MatchString(symbol) || strings.Contains(" unknown rawValue label self Self init encode ", " "+symbol+" ") {
			symbol = fmt.Sprintf("value%d", i)
		}
		for used[symbol] {
			symbol += "Value"
		}
		used[symbol] = true
		symbol = "`" + symbol + "`"
		fmt.Fprintf(out, "    case %s\n", symbol)
		fmt.Fprintf(&decode, "        case %s: self = .%s\n", code, symbol)
		fmt.Fprintf(&encode, "        case .%s: return %s\n", symbol, code)
		fmt.Fprintf(&label, "        case .%s: return %s\n", symbol, literal(opt.Note))
	}
	fmt.Fprintf(out, `    case unknown(%s)

    var rawValue: %s {
        switch self {
%s        case .unknown(let code): return code
        }
    }
    var label: String {
        switch self {
%s        case .unknown(let code): return String(describing: code)
        }
    }
    init(from decoder: Decoder) throws {
        let code = try decoder.singleValueContainer().decode(%s.self)
        switch code {
%s        default: self = .unknown(code)
        }
    }
    func encode(to encoder: Encoder) throws {
        var box = encoder.singleValueContainer()
        try box.encode(rawValue)
    }
}

`, raw, raw, encode.String(), label.String(), raw, decode.String())
}

func writeRustModel(out *strings.Builder, t clientTable, name string) {
	var fields strings.Builder
	var docs, flags, readonly []string
	used := map[string]bool{"id": true}
	fmt.Fprintf(out, "#[allow(non_snake_case)]\n#[derive(Clone, Debug, Default, Serialize, Deserialize)]\npub struct %s {\n    pub id: String,\n", name)
	for _, c := range t.Columns {
		if !modelIdentifier.MatchString(c.Name) || c.Name == "id" || c.LogicalType == "relation_array" {
			continue
		}
		typ := map[string]string{"integer": "i64", "real": "f64", "text": "String", "json": "serde_json::Value"}[c.Type]
		switch c.LogicalType {
		case "bool":
			typ = "bool"
			flags = append(flags, literal(c.Name))
		case "enum_int_array":
			typ = "Vec<i64>"
			docs = append(docs, literal(c.Name))
		case "enum_text_array", "file_array":
			typ = "Vec<String>"
			docs = append(docs, literal(c.Name))
		case "json", "geo":
			docs = append(docs, literal(c.Name))
		}
		if typ == "" {
			typ = "serde_json::Value"
		}
		if c.Writable == nil || !*c.Writable {
			readonly = append(readonly, literal(c.Name))
		}
		prop := rustProperty(c.Name)
		for used[prop] {
			prop += "Value"
		}
		used[prop] = true
		constant := "FIELD_" + upperSnake(prop)
		fmt.Fprintf(out, "    #[serde(default, rename = %s)]\n    pub %s: Option<%s>,\n", literal(c.Name), prop, typ)
		fmt.Fprintf(&fields, "    pub const %s: Field<Self, %s> = Field::new(%s);\n", constant, typ, literal(c.Name))
	}
	fmt.Fprintf(out, `}
impl Model for %s {
    const TABLE: &'static str = %s;
    const JSON_FIELDS: &'static [&'static str] = &[%s];
    const BOOL_FIELDS: &'static [&'static str] = &[%s];
    const READ_ONLY: &'static [&'static str] = &[%s];
    fn id(&self) -> &str { &self.id }
}
impl %s {
%s}

`, name, literal(t.Name), strings.Join(docs, ", "), strings.Join(flags, ", "), strings.Join(readonly, ", "), name, fields.String())
}

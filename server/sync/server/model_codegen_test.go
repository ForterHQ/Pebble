package syncserver

import (
	"strings"
	"testing"
)

func TestClientPropertyConvertsSnakeCaseToCamelCase(t *testing.T) {
	cases := map[string]string{
		"user_name":     "userName",
		"created_at":    "createdAt",
		"user__profile": "userProfile",
		"linkedCount":   "linkedCount",
	}
	for input, want := range cases {
		if got := clientProperty(input); got != want {
			t.Fatalf("clientProperty(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestGeneratedModelsUseCamelCaseAndKeepDatabaseNames(t *testing.T) {
	raw := []byte(`{
        "tables": [{
            "name": "notes",
            "columns": [
                {"name": "id", "type": "text", "logical_type": "text", "writable": true},
                {"name": "user_name", "type": "text", "logical_type": "text", "writable": true},
                {"name": "created_at", "type": "text", "logical_type": "text", "writable": true},
                {"name": "userName", "type": "text", "logical_type": "text", "writable": true}
            ]
        }]
    }`)

	swift, err := GenerateModels(raw, "swift")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"var userName: String = \"\"",
		"var createdAt: String = \"\"",
		"var userNameValue: String = \"\"",
		`@Field("user_name", kind: .text)`,
		`@Field("created_at", kind: .text)`,
	} {
		if !strings.Contains(swift, want) {
			t.Fatalf("Swift model does not contain %q:\n%s", want, swift)
		}
	}

	rust, err := GenerateModels(raw, "rust")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"pub userName: Option<String>",
		"pub createdAt: Option<String>",
		"pub userNameValue: Option<String>",
		`#[serde(default, rename = "user_name")]`,
		`#[serde(default, rename = "created_at")]`,
		"pub const FIELD_USER_NAME: Field<Self, String> = Field::new(\"user_name\")",
	} {
		if !strings.Contains(rust, want) {
			t.Fatalf("Rust model does not contain %q:\n%s", want, rust)
		}
	}
}

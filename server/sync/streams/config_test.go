package streams

import (
	"context"
	"strings"
	"testing"
)

func TestMergesEqualStaticInstantiations(t *testing.T) {
	plan, err := Compile([]byte(`version: 1
streams:
  personal:
    queries:
      - SELECT id FROM reminders WHERE recipient = auth.parameter('email')
      - SELECT id, name FROM subscriptions WHERE recipient = auth.parameter('email')
      - SELECT id, name FROM subscriptions WHERE topic = auth.parameter('topic')
`))
	if err != nil {
		t.Fatal(err)
	}
	reminders := plan.Tables["reminders"][0]
	subscriptions := plan.Tables["subscriptions"]
	if subscriptions[0].Source != reminders.Source || subscriptions[1].Source == reminders.Source {
		t.Fatalf("bucket sources %q, %q, %q", reminders.Source, subscriptions[0].Source, subscriptions[1].Source)
	}
}

func TestCompilesDerivedSources(t *testing.T) {
	plan, err := Compile([]byte(`version: 1
with:
  visible_lists: SELECT id, title FROM checklists WHERE id IN (SELECT checklist FROM checklist_access WHERE reader = auth.user_id())
streams:
  assigned:
    query: SELECT * FROM visible_lists
  labels:
    query: SELECT entries.record_key AS id, entries.caption FROM (SELECT id, title FROM checklists) AS entries (record_key, caption)
  items:
    query: SELECT checklist_items.* FROM checklist_items JOIN visible_lists ON checklist_items.parent = visible_lists.id
`))
	if err != nil {
		t.Fatal(err)
	}
	personal := plan.Streams[0].Queries[0]
	if personal.Table != "checklists" || personal.OutputTable() != "checklists" ||
		len(personal.outputs) != 2 || len(plan.Indexes["checklist_access"]) != 1 ||
		len(plan.Indexes["checklists"]) != 1 {
		t.Fatalf("unexpected derived plan: streams %+v indexes %+v", plan.Streams, plan.Indexes)
	}
	_, err = compileQuery("SELECT id FROM (SELECT * FROM notes) AS n", compileOptions{})
	if err == nil || !strings.Contains(err.Error(), "wildcards") {
		t.Fatalf("expected an error for a wildcard in a derived table, got %v", err)
	}
}

func TestMissingOrInvalidRoleListDoesNotAuthorize(t *testing.T) {
	tokens, err := tokenize("'blocked' NOT IN auth.parameter('roles')")
	if err != nil {
		t.Fatal(err)
	}
	filter, ok := requestExpression(tokens)
	if !ok {
		t.Fatal("could not compile the role filter")
	}
	for _, tc := range []struct {
		name  string
		roles any
		allow bool
	}{
		{"missing", nil, false},
		{"scalar", `"viewer"`, false},
		{"object", map[string]any{"role": "viewer"}, false},
		{"blocked", []any{"blocked"}, false},
		{"empty", []any{}, true},
		{"viewer", []any{"viewer"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowed, err := (Parameters{Auth: map[string]any{"roles": tc.roles}}).allows(context.Background(), filter)
			if err != nil || allowed != tc.allow {
				t.Fatalf("allowed=%t, expected %t (error: %v)", allowed, tc.allow, err)
			}
		})
	}
}

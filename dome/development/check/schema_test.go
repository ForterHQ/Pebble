package development_test

import (
	"os"
	"testing"

	"pebble/server/sync/streams"
)

func TestWithDaySyncRulesCompile(t *testing.T) {
	data, err := os.ReadFile("../sync-streams.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := streams.Compile(data); err != nil {
		t.Fatal(err)
	}
}

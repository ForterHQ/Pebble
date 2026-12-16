//go:build !no_default_driver

package core

import (
	"fmt"
	"github.com/pocketbase/dbx"
	"strings"
	_ "turso.tech/database/tursogo"
)

// DefaultDBConnect uses the Rust Turso database engine for Pebble storage.
func DefaultDBConnect(path string) (*dbx.DB, error) {
	if strings.Contains(path, "?") {
		return nil, fmt.Errorf("database path contains unsupported '?' character")
	}
	return dbx.Open("turso", path+"?_busy_timeout=10000")
}

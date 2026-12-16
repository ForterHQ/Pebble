package signature

import (
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

// PersistentStore stores replay markers in the application database. ResolveKey
// must retrieve and decrypt a session-specific key; it must never use an app-wide
// secret as a client signing key. Schema setup must run before serving traffic.
type PersistentStore struct {
	App        core.App
	ResolveKey func(string) ([]byte, error)
}

func (s PersistentStore) Init() error {
	_, err := s.App.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _auth_nonces (keyid TEXT NOT NULL, nonce TEXT NOT NULL, expires_at INTEGER NOT NULL, PRIMARY KEY (keyid, nonce))`).Execute()
	if err != nil {
		return err
	}
	_, err = s.App.DB().NewQuery(`CREATE INDEX IF NOT EXISTS idx_auth_nonces_expires ON _auth_nonces (expires_at)`).Execute()
	return err
}
func (s PersistentStore) Key(id string) ([]byte, error) {
	if s.ResolveKey == nil {
		return nil, ErrInvalid
	}
	return s.ResolveKey(id)
}
func (s PersistentStore) ConsumeNonce(id, nonce string, expires time.Time) (bool, error) {
	result, err := s.App.DB().NewQuery(`INSERT INTO _auth_nonces (keyid, nonce, expires_at) VALUES ({:id}, {:nonce}, {:expires}) ON CONFLICT (keyid, nonce) DO NOTHING`).Bind(dbx.Params{"id": id, "nonce": nonce, "expires": expires.Unix()}).Execute()
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

// PurgeExpired can be run periodically. Strict comparison preserves entries at
// the boundary second, when a valid signature can still arrive.
func (s PersistentStore) PurgeExpired(now time.Time) error {
	_, err := s.App.DB().NewQuery(`DELETE FROM _auth_nonces WHERE expires_at < {:now}`).Bind(dbx.Params{"now": now.Unix()}).Execute()
	return err
}

package signature

import (
	"net/http"
	"time"

	"pebble/server/auth/signature/request"
)

// Sign signs the exact wire representation of an HTTP request.
func Sign(r *http.Request, keyID string, key []byte, now time.Time) error {
	return request.Sign(r, keyID, key, now)
}

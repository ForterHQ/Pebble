// Package signature verifies the fixed sync-auth-v1 HTTP message signature profile.
// A verified signature proves possession of a key; callers must still authorize
// the bearer or refresh token and check the session's status.
package signature

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"pebble/server/auth/signature/request"
)

var ErrInvalid = request.ErrInvalid
var ErrBodyTooLarge = errors.New("signed request exceeds the body size limit")

// KeyStore must return session keys without treating a lookup as authentication.
// ConsumeNonce must atomically insert a nonce, returning false if it already exists.
// Implementations must retain it until expires and persist it across restarts.
type KeyStore interface {
	Key(keyID string) ([]byte, error)
	ConsumeNonce(keyID, nonce string, expires time.Time) (bool, error)
}

type Verifier struct {
	Store   KeyStore
	Window  time.Duration
	MaxBody int64
	Now     func() time.Time
}

var paramsPattern = regexp.MustCompile(`^\(("@method" "@authority" "@path" "@query" "content-digest"(?: "authorization")?(?: "content-type")?)\);created=([0-9]{1,12});nonce="([A-Za-z0-9_-]{22,128})";keyid="([A-Za-z0-9_-]{1,128})";alg="hmac-sha256";tag="sync-auth-v1"$`)

func header(h http.Header, name string) (string, bool) {
	values := h.Values(name)
	if len(values) != 1 || strings.ContainsAny(values[0], "\r\n") {
		return "", false
	}
	return strings.TrimSpace(values[0]), true
}

// Verify reads and restores the body. Call before token authentication and only
// on routes whose proxy preserves the externally signed authority and URI.
func (v Verifier) Verify(r *http.Request) error {
	if v.Store == nil || r.URL == nil || r.Host == "" || r.URL.Opaque != "" || r.URL.Fragment != "" {
		return ErrInvalid
	}
	if r.Header.Get("Content-Encoding") != "" {
		return ErrInvalid
	}
	now := time.Now()
	if v.Now != nil {
		now = v.Now()
	}
	window := v.Window
	if window <= 0 {
		window = 5 * time.Minute
	}
	max := v.MaxBody
	if max <= 0 {
		max = 1024 * 1024
	}
	var reader io.Reader = http.NoBody
	if r.Body != nil {
		reader = r.Body
	}
	body, err := io.ReadAll(io.LimitReader(reader, max+1))
	if err != nil {
		return ErrInvalid
	}
	if int64(len(body)) > max {
		return ErrBodyTooLarge
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	digest, ok := header(r.Header, "Content-Digest")
	if !ok {
		return ErrInvalid
	}
	sum := sha256.Sum256(body)
	expectedDigest := "sha-256=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"
	if subtle.ConstantTimeCompare([]byte(digest), []byte(expectedDigest)) != 1 {
		return ErrInvalid
	}
	input, ok := header(r.Header, "Signature-Input")
	if !ok || !strings.HasPrefix(input, "sig1=") {
		return ErrInvalid
	}
	params := strings.TrimPrefix(input, "sig1=")
	parts := paramsPattern.FindStringSubmatch(params)
	if parts == nil {
		return ErrInvalid
	}
	created, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return ErrInvalid
	}
	timestamp := time.Unix(created, 0)
	if timestamp.Before(now.Add(-window)) || timestamp.After(now.Add(window)) {
		return ErrInvalid
	}
	nonceBytes, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil || len(nonceBytes) < 16 || base64.RawURLEncoding.EncodeToString(nonceBytes) != parts[3] {
		return ErrInvalid
	}
	components := `"@method" "@authority" "@path" "@query" "content-digest"`
	authorization, hasAuth := header(r.Header, "Authorization")
	if len(r.Header.Values("Authorization")) > 0 && (!hasAuth || authorization == "") {
		return ErrInvalid
	}
	if hasAuth {
		components += ` "authorization"`
	}
	contentType, hasType := header(r.Header, "Content-Type")
	if len(r.Header.Values("Content-Type")) > 0 && (!hasType || contentType == "") {
		return ErrInvalid
	}
	if len(body) > 0 && !hasType {
		return ErrInvalid
	}
	if hasType {
		components += ` "content-type"`
	}
	if parts[1] != components {
		return ErrInvalid
	}
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	query := "?" + r.URL.RawQuery
	base := fmt.Sprintf("\"@method\": %s\n\"@authority\": %s\n\"@path\": %s\n\"@query\": %s\n\"content-digest\": %s", strings.ToUpper(r.Method), strings.ToLower(r.Host), path, query, digest)
	if hasAuth {
		base += "\n\"authorization\": " + authorization
	}
	if hasType {
		base += "\n\"content-type\": " + contentType
	}
	base += "\n\"@signature-params\": " + params
	sig, ok := header(r.Header, "Signature")
	if !ok || !strings.HasPrefix(sig, "sig1=:") || !strings.HasSuffix(sig, ":") {
		return ErrInvalid
	}
	supplied, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(sig, "sig1=:"), ":"))
	if err != nil || len(supplied) != sha256.Size {
		return ErrInvalid
	}
	key, err := v.Store.Key(parts[4])
	if err != nil {
		return err
	}
	if len(key) != 32 {
		return ErrInvalid
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(base))
	if !hmac.Equal(mac.Sum(nil), supplied) {
		return ErrInvalid
	}
	// A signature created in the future remains valid until created+window.
	consumed, err := v.Store.ConsumeNonce(parts[4], parts[3], timestamp.Add(window))
	if err != nil {
		return err
	}
	if !consumed {
		return ErrInvalid
	}
	return nil
}

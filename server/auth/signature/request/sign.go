// Package request signs the sync-auth-v1 HTTP request format.
package request

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var ErrInvalid = errors.New("invalid request signature")

// Sign signs the exact wire representation; it is also used by protocol tests.
// Never re-encode the body, normalize the query, or follow redirects afterwards.
func Sign(r *http.Request, keyID string, key []byte, now time.Time) error {
	if len(key) != 32 || r.URL == nil {
		return ErrInvalid
	}
	var body []byte
	var err error
	if r.Body != nil {
		body, err = io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	nonceBytes := make([]byte, 24)
	if _, err = rand.Read(nonceBytes); err != nil {
		return err
	}
	nonce := base64.RawURLEncoding.EncodeToString(nonceBytes)
	digest := sha256.Sum256(body)
	contentDigest := "sha-256=:" + base64.StdEncoding.EncodeToString(digest[:]) + ":"
	r.Header.Set("Content-Digest", contentDigest)
	components := `"@method" "@authority" "@path" "@query" "content-digest"`
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	authority := r.Host
	if authority == "" {
		authority = r.URL.Host
		r.Host = authority
	}
	base := fmt.Sprintf("\"@method\": %s\n\"@authority\": %s\n\"@path\": %s\n\"@query\": ?%s\n\"content-digest\": %s", strings.ToUpper(r.Method), strings.ToLower(authority), path, r.URL.RawQuery, contentDigest)
	if auth := r.Header.Get("Authorization"); auth != "" {
		components += ` "authorization"`
		base += "\n\"authorization\": " + auth
	}
	if contentType := r.Header.Get("Content-Type"); contentType != "" {
		components += ` "content-type"`
		base += "\n\"content-type\": " + contentType
	} else if len(body) > 0 {
		return ErrInvalid
	}
	params := fmt.Sprintf(`(%s);created=%d;nonce="%s";keyid="%s";alg="hmac-sha256";tag="sync-auth-v1"`, components, now.Unix(), nonce, keyID)
	base += "\n\"@signature-params\": " + params
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(base))
	r.Header.Set("Signature-Input", "sig1="+params)
	r.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(mac.Sum(nil))+":")
	return nil
}

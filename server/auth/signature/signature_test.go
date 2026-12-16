package signature

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryStore struct {
	mu   sync.Mutex
	seen map[string]bool
	key  []byte
}

func (s *memoryStore) Key(id string) ([]byte, error) {
	if id != "session1" {
		return nil, ErrInvalid
	}
	return s.key, nil
}
func (s *memoryStore) ConsumeNonce(id, nonce string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := id + ":" + nonce
	if s.seen[k] {
		return false, nil
	}
	s.seen[k] = true
	return true, nil
}

func signedRequest(t *testing.T, key []byte, now time.Time) *VerifierRequest {
	t.Helper()
	r := httptest.NewRequest("POST", "https://example.com:8443/api/x%2Fy?a=1&a=2", strings.NewReader(`{"a":1}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer abc")
	sum := sha256.Sum256([]byte(`{"a":1}`))
	digest := "sha-256=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"
	r.Header.Set("Content-Digest", digest)
	params := fmt.Sprintf(`("@method" "@authority" "@path" "@query" "content-digest" "authorization" "content-type");created=%d;nonce="AAECAwQFBgcICQoLDA0ODw";keyid="session1";alg="hmac-sha256";tag="sync-auth-v1"`, now.Unix())
	r.Header.Set("Signature-Input", "sig1="+params)
	base := fmt.Sprintf("\"@method\": POST\n\"@authority\": example.com:8443\n\"@path\": /api/x%%2Fy\n\"@query\": ?a=1&a=2\n\"content-digest\": %s\n\"authorization\": Bearer abc\n\"content-type\": application/json\n\"@signature-params\": %s", digest, params)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(base))
	r.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(mac.Sum(nil))+":")
	return &VerifierRequest{r}
}

// The wrapper keeps the test fixture return type concise.
type VerifierRequest struct{ *http.Request }

func TestVerifyAndReplay(t *testing.T) {
	now := time.Unix(1700000000, 0)
	key := []byte("01234567890123456789012345678901")
	store := &memoryStore{seen: map[string]bool{}, key: key}
	verifier := Verifier{Store: store, Now: func() time.Time { return now }}
	r := signedRequest(t, key, now).Request
	if err := verifier.Verify(r); err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r.Body)
	if string(body) != `{"a":1}` {
		t.Fatalf("body was not restored: %q", body)
	}
	if err := verifier.Verify(r); err == nil {
		t.Fatal("replay accepted")
	}
}
func TestRejectTampering(t *testing.T) {
	now := time.Unix(1700000000, 0)
	key := []byte("01234567890123456789012345678901")
	cases := map[string]func(*http.Request){
		"body":             func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("changed")) },
		"query":            func(r *http.Request) { r.URL.RawQuery = "a=2&a=1" },
		"authorization":    func(r *http.Request) { r.Header.Set("Authorization", "Bearer other") },
		"duplicate header": func(r *http.Request) { r.Header.Add("Signature", r.Header.Get("Signature")) },
		"compression":      func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			store := &memoryStore{seen: map[string]bool{}, key: key}
			v := Verifier{Store: store, Now: func() time.Time { return now }}
			r := signedRequest(t, key, now).Request
			mutate(r)
			if v.Verify(r) == nil {
				t.Fatal("accepted tampered request")
			}
			if len(store.seen) != 0 {
				t.Fatal("invalid request consumed nonce")
			}
		})
	}
	t.Run("expired", func(t *testing.T) {
		store := &memoryStore{seen: map[string]bool{}, key: key}
		v := Verifier{Store: store, Now: func() time.Time { return now.Add(6 * time.Minute) }}
		if v.Verify(signedRequest(t, key, now).Request) == nil {
			t.Fatal("accepted expired signature")
		}
	})
}

func TestSharedSwiftGoSignatureVector(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/request-signature-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		URL, Method, Body, Key, Authorization, Nonce, Signature string
		KeyID                                                   string `json:"key_id"`
		ContentType                                             string `json:"content_type"`
		ContentDigest                                           string `json:"content_digest"`
		Created                                                 int64
		Input                                                   string `json:"signature_input"`
	}
	if err = json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	key, err := base64.RawURLEncoding.DecodeString(v.Key)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(v.Method, v.URL, strings.NewReader(v.Body))
	r.Header.Set("Authorization", v.Authorization)
	r.Header.Set("Content-Type", v.ContentType)
	r.Header.Set("Content-Digest", v.ContentDigest)
	r.Header.Set("Signature-Input", v.Input)
	r.Header.Set("Signature", v.Signature)
	verifier := Verifier{Store: &memoryStore{key: key, seen: map[string]bool{}}, Now: func() time.Time { return time.Unix(v.Created, 0) }}
	if err = verifier.Verify(r); err != nil {
		t.Fatal(err)
	}
}

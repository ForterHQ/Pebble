package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"pebble/server/auth/oauth"
)

func TestAppleBrowserCallbackUsesSingleChallengeAndRequiresVerifier(t *testing.T) {
	path := AppleBrowserCallbackPath("development")
	t.Setenv("PEBBLE_APPLE_ANDROID_CLIENT_ID_DEVELOPMENT", "example.pebble.android")
	t.Setenv("PEBBLE_APPLE_ANDROID_CLIENT_SECRET_DEVELOPMENT", "fixture-secret")
	t.Setenv("PEBBLE_APPLE_ANDROID_REDIRECT_URI_DEVELOPMENT", "https://sync.example"+path)
	t.Setenv("PEBBLE_APPLE_ANDROID_APP_REDIRECT_DEVELOPMENT", "com.pebble.demo://oauth/apple")
	s, handler := testService(t)
	setEnabled := func(enabled bool) {
		t.Helper()
		if _, err := s.App.DB().NewQuery("UPDATE _auth_providers SET enabled = {:enabled} WHERE key='apple'").
			Bind(map[string]any{"enabled": enabled}).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	if w := adminCall(t, s, handler, "providers/apple", map[string]any{
		"enabled": true, "config": map[string]any{},
	}); w.Code != 200 {
		t.Fatalf("enable browser-only Apple: %d %s", w.Code, w.Body)
	}
	if w := call(t, handler, "/api/auth/v1/oauth/authorize", map[string]string{"provider": "apple"}, nil); w.Code != 400 {
		t.Fatalf("native flow accepted browser-only settings: %d", w.Code)
	}

	verifier := random(32)
	digest := sha256.Sum256([]byte(verifier))
	type browserChallenge struct {
		ID    string `json:"challenge_id"`
		State string `json:"state"`
	}
	prepare := func() browserChallenge {
		t.Helper()
		prepared := call(t, handler, "/api/auth/v1/oauth/authorize", map[string]string{
			"provider": "apple", "platform": "android", "code_challenge": base64.RawURLEncoding.EncodeToString(digest[:]),
		}, nil)
		var challenge browserChallenge
		if err := json.Unmarshal(prepared.Body.Bytes(), &challenge); err != nil || prepared.Code != 200 || challenge.ID == "" {
			t.Fatalf("prepare status %d: %s", prepared.Code, prepared.Body)
		}
		return challenge
	}
	challenge := prepare()

	const grant = "fixture-apple-authorization-code"
	callback := func(route, state string) *httptest.ResponseRecorder {
		form := url.Values{"state": {state}, "code": {grant}}
		request := httptest.NewRequest(http.MethodPost, "https://sync.example"+route, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if response := callback(AppleBrowserCallbackPath("production"), challenge.State); response.Code != 404 {
		t.Fatalf("wrong environment status %d", response.Code)
	}
	if response := callback(path, random(32)); response.Code != 400 {
		t.Fatalf("wrong state status %d", response.Code)
	}
	response := callback(path, challenge.State)
	if response.Code != 200 || !strings.Contains(response.Body.String(), "com.pebble.demo://oauth/apple?state="+challenge.State) ||
		strings.Contains(response.Body.String(), grant) || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("callback status %d: %s", response.Code, response.Body)
	}
	if response := callback(path, challenge.State); response.Code != 400 {
		t.Fatalf("repeated callback status %d", response.Code)
	}

	complete := func(proof, code string) {
		t.Helper()
		response := call(t, handler, "/api/auth/v1/oauth/exchange", map[string]string{
			"challenge_id": challenge.ID, "state": challenge.State, "code_verifier": proof, "device_platform": "android",
		}, nil)
		if response.Code != 400 || !strings.Contains(response.Body.String(), code) {
			t.Fatalf("complete status %d: %s", response.Code, response.Body)
		}
	}
	complete(random(32), "OAUTH_FAILED")
	// Disable the provider so an accepted proof stops before Apple token exchange.
	setEnabled(false)
	complete(verifier, "METHOD_UNAVAILABLE")
	setEnabled(true)
	challenge = prepare()
	if response := callback(path, challenge.State); response.Code != 200 {
		t.Fatalf("callback returned %d", response.Code)
	}
	s.oauthVerifier = appleVerifierFunc(func(_ context.Context, config oauth.Config, got oauth.Grant) (oauth.Identity, error) {
		if config.ClientID != "example.pebble.android" || got.Code != grant {
			t.Fatal("browser credentials were not forwarded to Apple")
		}
		return oauth.Identity{Subject: "verified-apple-user"}, nil
	})
	session := issued(t, call(t, handler, "/api/auth/v1/oauth/exchange", map[string]string{
		"challenge_id": challenge.ID, "state": challenge.State, "code_verifier": verifier, "device_platform": "android",
	}, nil))
	if session.Record.AccountType != "registered" {
		t.Fatal("Apple session did not belong to a registered user")
	}
	complete(verifier, "OAUTH_FAILED")
}

type appleVerifierFunc func(context.Context, oauth.Config, oauth.Grant) (oauth.Identity, error)

func (f appleVerifierFunc) Verify(ctx context.Context, config oauth.Config, grant oauth.Grant) (oauth.Identity, error) {
	return f(ctx, config, grant)
}

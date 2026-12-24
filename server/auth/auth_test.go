package auth

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pebble/pebble"
	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/mailer"
	"github.com/pocketbase/dbx"
	"pebble/server/auth/signature"
	"pebble/server/modules"
	"pebble/server/storage/tursodb"
)

func testService(t *testing.T) (*Service, http.Handler) {
	t.Helper()
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	s, err := Install(app, "development")
	if err != nil {
		t.Fatal(err)
	}
	if err = app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	mailCapture := &capturedMail{}
	app.OnMailerSend().BindFunc(func(e *core.MailerEvent) error {
		mailCapture.mu.Lock()
		mailCapture.messages = append(mailCapture.messages, e.Message.Subject+"\n"+e.Message.Text)
		mailCapture.senders = append(mailCapture.senders, e.Message.From.String())
		switch e.Mailer.(type) {
		case *mailer.SMTPClient:
			mailCapture.transports = append(mailCapture.transports, "smtp")
		case *mailer.Sendmail:
			mailCapture.transports = append(mailCapture.transports, "sendmail")
		case *mailer.FallbackClient:
			transport := "sendmail"
			if len(e.Mailer.(*mailer.FallbackClient).Clients) > 1 {
				if _, ok := e.Mailer.(*mailer.FallbackClient).Clients[0].(*mailer.SMTPClient); ok {
					transport = "smtp"
				}
			}
			mailCapture.transports = append(mailCapture.transports, transport)
		default:
			mailCapture.transports = append(mailCapture.transports, "unknown")
		}
		mailCapture.mu.Unlock()
		return nil
	})
	testMails.Store(app.DataDir(), mailCapture)
	t.Cleanup(func() { testMails.Delete(app.DataDir()) })
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	e := &core.ServeEvent{App: app, Router: router}
	if err = app.OnServe().Trigger(e); err != nil {
		t.Fatal(err)
	}
	handler, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return s, handler
}

type capturedMail struct {
	mu         sync.Mutex
	messages   []string
	transports []string
	senders    []string
}

func capturedSenders(app core.App) []string {
	value, ok := testMails.Load(app.DataDir())
	if !ok {
		return nil
	}
	capture := value.(*capturedMail)
	capture.mu.Lock()
	defer capture.mu.Unlock()
	return append([]string(nil), capture.senders...)
}

func capturedTransports(app core.App) []string {
	value, ok := testMails.Load(app.DataDir())
	if !ok {
		return nil
	}
	capture := value.(*capturedMail)
	capture.mu.Lock()
	defer capture.mu.Unlock()
	return append([]string(nil), capture.transports...)
}

var testMails sync.Map

func capturedMessages(app core.App) []string {
	value, ok := testMails.Load(app.DataDir())
	if !ok {
		return nil
	}
	capture := value.(*capturedMail)
	capture.mu.Lock()
	defer capture.mu.Unlock()
	return append([]string(nil), capture.messages...)
}

func call(t *testing.T, h http.Handler, path string, body any, c *Credentials) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		// Authentication issuance tests model the current SDK request contract.
		if path == "/api/auth/v1/otp/verify" || path == "/api/auth/v1/signup" || path == "/api/auth/v1/signin/password" || path == "/api/auth/v1/signin/anonymous" || path == "/api/auth/v1/oauth/exchange" {
			var fields map[string]any
			encoded, _ := json.Marshal(body)
			_ = json.Unmarshal(encoded, &fields)
			if fields["device_id"] == nil {
				fields["device_id"] = "00000000-0000-4000-8000-" + fmt.Sprintf("%012x", uint64(time.Now().UnixNano())&0xffffffffffff)
			}
			if fields["device_platform"] == nil {
				fields["device_platform"] = "test"
			}
			if fields["device_model"] == nil {
				fields["device_model"] = "Unit Test"
			}
			if fields["device_os_version"] == nil {
				fields["device_os_version"] = "1"
			}
			if fields["app_version"] == nil {
				fields["app_version"] = "1"
			}
			if fields["app_build"] == nil {
				fields["app_build"] = "1"
			}
			body = fields
		}
		raw, _ = json.Marshal(body)
	}
	method := "POST"
	if path == "/api/auth/v1/user" {
		method = "PATCH"
	}
	if path == "/api/auth/v1/sessions/{id}" {
		method = "DELETE"
		path = "/api/auth/v1/sessions/" + body.(map[string]string)["session_id"]
		raw = nil
	}
	if body == nil {
		method = "GET"
	}
	r := httptest.NewRequest(method, "https://sync.example"+path, bytes.NewReader(raw))
	r.TLS = &tls.ConnectionState{}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if c != nil {
		r.Header.Set("Authorization", "Bearer "+c.Access)
		key, _ := base64.RawURLEncoding.DecodeString(c.SigningKey)
		if err := signature.Sign(r, c.KeyID, key, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func issued(t *testing.T, w *httptest.ResponseRecorder) Credentials {
	t.Helper()
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var c Credentials
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	if c.Access == "" || c.SigningKey == "" {
		t.Fatal("no credentials")
	}
	return c
}
func getCode(t *testing.T, s *Service, h http.Handler, target, purpose string, c *Credentials) (string, string) {
	t.Helper()
	path := "/api/auth/v1/otp/send"
	w := call(t, h, path, map[string]any{"channel": "email", "target": target, "purpose": purpose}, c)
	if w.Code != 200 {
		t.Fatalf("send code: %d %s", w.Code, w.Body)
	}
	var challenge struct {
		ID string `json:"challenge_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &challenge); err != nil {
		t.Fatal(err)
	}
	messages := capturedMessages(s.App)
	if len(messages) == 0 {
		t.Fatal("verification email was not sent through Pebble mailer")
	}
	var code string
	for _, field := range strings.FieldsFunc(messages[len(messages)-1], func(r rune) bool { return r < '0' || r > '9' }) {
		if len(field) == 6 {
			code = field
			break
		}
	}
	if code == "" {
		t.Fatal("verification email did not contain a six digit code")
	}
	return challenge.ID, code
}
func register(t *testing.T, s *Service, h http.Handler, target string) Credentials {
	t.Helper()
	id, code := getCode(t, s, h, target, "register", nil)
	return issued(t, call(t, h, "/api/auth/v1/signup", map[string]any{"challenge_id": id, "channel": "email", "target": target, "purpose": "register", "code": code, "password": "A secure random password 3947!"}, nil))
}
func TestRepeatedLoginKeepsOneDeviceAndRotatesItsSession(t *testing.T) {
	s, h := testService(t)
	c := register(t, s, h, "same-device@example.test")
	deviceID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	payload := map[string]any{"channel": "email", "target": "SAME-DEVICE@example.test", "password": "A secure random password 3947!", "device_id": deviceID, "device_platform": "iOS", "device_model": "iPhone", "device_os_version": "18.1", "app_version": "1.2", "app_build": "7"}
	first := issued(t, call(t, h, "/api/auth/v1/signin/password", payload, nil))
	second := issued(t, call(t, h, "/api/auth/v1/signin/password", payload, nil))
	var devices, active int
	if err := s.App.DB().NewQuery(`SELECT count(*) FROM _auth_devices WHERE user_id={:u}`).Bind(dbx.Params{"u": c.Record.ID}).Row(&devices); err != nil || devices != 2 {
		t.Fatalf("expected two devices (registration install and explicit test install), got %d: %v", devices, err)
	}
	if err := s.App.DB().NewQuery(`SELECT count(*) FROM _auth_sessions WHERE user_id={:u} AND device_id=(SELECT id FROM _auth_devices WHERE user_id={:u} AND device_key_hash={:hash}) AND revoked_at IS NULL`).Bind(dbx.Params{"u": c.Record.ID, "hash": hash(deviceID)}).Row(&active); err != nil || active != 1 {
		t.Fatalf("expected exactly one active session on repeated-login device, got %d: %v", active, err)
	}
	if w := call(t, h, "/api/auth/v1/user", nil, &first); w.Code != 401 {
		t.Fatalf("previous same-device session should be revoked, got %d", w.Code)
	}
	if w := call(t, h, "/api/auth/v1/user", nil, &second); w.Code != 200 {
		t.Fatalf("replacement same-device session invalid: %d", w.Code)
	}
	devicesResponse := call(t, h, "/api/auth/v1/devices", nil, &second)
	var registered []RegisteredDevice
	if devicesResponse.Code != 200 || json.Unmarshal(devicesResponse.Body.Bytes(), &registered) != nil {
		t.Fatalf("device listing failed: %d %s", devicesResponse.Code, devicesResponse.Body)
	}
	found := false
	for _, device := range registered {
		if device.Model == "iPhone" {
			found = true
			if device.Platform != "iOS" || device.OSVersion != "18.1" || device.AppVersion != "1.2" || device.AppBuild != "7" || device.Sessions != 1 {
				t.Fatalf("device metadata/session count not updated: %+v", device)
			}
		}
	}
	if !found {
		t.Fatal("stable device was not returned")
	}
	var stableDeviceID string
	for _, device := range registered {
		if device.Model == "iPhone" {
			stableDeviceID = device.ID
			break
		}
	}
	if stableDeviceID == "" {
		t.Fatal("device ID was not returned")
	}
	// Re-signing in updates technical metadata on the existing device record.
	third := issued(t, call(t, h, "/api/auth/v1/signin/password", payload, nil))
	devicesResponse = call(t, h, "/api/auth/v1/devices", nil, &third)
	if devicesResponse.Code == 200 {
		registered = nil
		_ = json.Unmarshal(devicesResponse.Body.Bytes(), &registered)
		found = false
		for _, device := range registered {
			if device.ID == stableDeviceID && device.Model == "iPhone" {
				found = true
			}
		}
		if !found {
			t.Fatal("device model metadata was not retained")
		}
	}
	if out := adminCall(t, s, h, "devices/revoke", map[string]string{"device_id": stableDeviceID}); out.Code != 200 {
		t.Fatalf("device session revocation failed: %d %s", out.Code, out.Body)
	}
	if out := call(t, h, "/api/auth/v1/user", nil, &third); out.Code != 401 {
		t.Fatalf("revoked device session remained active: %d", out.Code)
	}
	fourth := issued(t, call(t, h, "/api/auth/v1/signin/password", payload, nil))
	if out := call(t, h, "/api/auth/v1/user", nil, &fourth); out.Code != 200 {
		t.Fatalf("same device could not sign in again: %d %s", out.Code, out.Body)
	}
	var retained int
	if err := s.App.DB().NewQuery(`SELECT count(*) FROM _auth_devices WHERE id={:id} AND user_id={:user}`).Bind(dbx.Params{"id": stableDeviceID, "user": c.Record.ID}).Row(&retained); err != nil || retained != 1 {
		t.Fatalf("device record was removed during revocation: %d (%v)", retained, err)
	}
}

func TestVerifiedRegistrationSignaturesRefreshAndRevoke(t *testing.T) {
	s, h := testService(t)
	users, err := s.App.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.Fields.Add(&core.TextField{Name: "department", Max: 120})
	users.Fields.Add(&core.PasswordField{Name: "private_pin", Min: 6})
	if err := s.App.Save(users); err != nil {
		t.Fatal(err)
	}
	c := register(t, s, h, "user@example.test")
	users, err = s.App.FindCollectionByNameOrId("users")
	if err != nil || !users.IsBase() || users.Fields.GetByName("email") != nil || users.Fields.GetByName("extra") != nil {
		t.Fatal("legacy users schema")
	}
	if w := call(t, h, "/api/auth/v1/user", nil, &c); w.Code != 200 {
		t.Fatalf("me: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "/api/auth/v1/user", map[string]any{"extra": map[string]any{"department": "设计"}}, &c); w.Code != 200 {
		t.Fatalf("update extra: %d %s", w.Code, w.Body)
	}
	var profile User
	if w := call(t, h, "/api/auth/v1/user", nil, &c); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &profile) != nil || profile.Extra["department"] != "设计" || len(profile.Extra) != 1 {
		t.Fatalf("extra profile was not returned: %d %s", w.Code, w.Body)
	}
	for _, patch := range []map[string]any{
		{"password": "invalid"},
		{"extra": map[string]any{"password": "invalid"}},
		{"extra": map[string]any{"passwordConfirm": "invalid"}},
		{"name": "不应保存", "extra": map[string]any{"private_pin": "invalid", "department": "不应保存"}},
	} {
		if res := call(t, h, "/api/auth/v1/user", patch, &c); res.Code != 400 {
			t.Fatalf("credential in profile accepted: %d", res.Code)
		}
	}
	var unchanged User
	if w := call(t, h, "/api/auth/v1/user", nil, &c); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &unchanged) != nil || unchanged.Name != profile.Name || unchanged.Extra["department"] != "设计" || len(unchanged.Extra) != 1 {
		t.Fatal("rejected profile update leaked credential fields or partially modified the record")
	}
	if w := call(t, h, "/api/auth/v1/user", map[string]any{"extra": map[string]any{"unconfigured": "value"}}, &c); w.Code != 400 {
		t.Fatalf("unknown profile field accepted: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "/api/auth/v1/user", nil, nil); w.Code != 401 {
		t.Fatal("unsigned accepted")
	}
	for _, path := range []string{"/api/collections/users/auth-with-password", "/api/collections/users/records", "/api/batch"} {
		if w := call(t, h, path, map[string]any{}, &c); w.Code != 403 {
			t.Fatalf("bypass %s: %d", path, w.Code)
		}
	}
	logged := issued(t, call(t, h, "/api/auth/v1/signin/password", map[string]any{"channel": "email", "target": "USER@example.test", "password": "A secure random password 3947!"}, nil))
	if logged.Record.ID != c.Record.ID {
		t.Fatal("wrong account")
	}
	body := map[string]any{"refresh_token": c.Refresh}
	replacement := issued(t, call(t, h, "/api/auth/v1/session/refresh", body, &c))
	if replacement.Refresh == c.Refresh {
		t.Fatal("refresh did not rotate")
	}
	if _, err := s.App.DB().NewQuery(`UPDATE _auth_refresh_tokens SET used_at=1 WHERE token_hash={:hash}`).Bind(dbx.Params{"hash": hash(c.Refresh)}).Execute(); err != nil {
		t.Fatal(err)
	}
	retry := issued(t, call(t, h, "/api/auth/v1/session/refresh", body, &c))
	if retry.Refresh != replacement.Refresh || retry.Access == replacement.Access {
		t.Fatal("the direct parent should recover the current refresh token and receive a new access token")
	}
	next := issued(t, call(t, h, "/api/auth/v1/session/refresh", map[string]any{"refresh_token": replacement.Refresh}, &replacement))
	if next.Refresh == replacement.Refresh {
		t.Fatal("current refresh token should rotate")
	}
	if w := call(t, h, "/api/auth/v1/session/refresh", body, &c); w.Code != 401 || !strings.Contains(w.Body.String(), refreshReplay) {
		t.Fatalf("refresh replay returned %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "/api/auth/v1/user", nil, &replacement); w.Code != 401 {
		t.Fatal("replayed session not revoked")
	}
	if w := call(t, h, "/api/auth/v1/user", nil, &logged); w.Code != 200 {
		t.Fatal("other session incorrectly revoked")
	}
}
func TestAnonymousUpgradePasswordAndReset(t *testing.T) {
	s, h := testService(t)
	if _, err := s.App.DB().NewQuery(`UPDATE _auth_providers SET enabled=1 WHERE key='anonymous'`).Execute(); err != nil {
		t.Fatal(err)
	}
	var registeredEvents []modules.Event
	s.QueueUserRegistered = func(app core.App, event modules.Event) error {
		if !app.IsTransactional() {
			t.Error("registration event was not queued in the account transaction")
		}
		registeredEvents = append(registeredEvents, event)
		return nil
	}
	c := issued(t, call(t, h, "/api/auth/v1/signin/anonymous", map[string]any{}, nil))
	if len(registeredEvents) != 0 {
		t.Fatal("guest creation queued a registration event")
	}
	id, code := getCode(t, s, h, "guest@example.test", "bind", &c)
	c2 := issued(t, call(t, h, "/api/auth/v1/identities", map[string]any{"challenge_id": id, "channel": "email", "target": "guest@example.test", "purpose": "bind", "code": code, "password": "Guest password with randomness 782!"}, &c))
	if c2.Record.ID != c.Record.ID || c2.Record.AccountType != "registered" {
		t.Fatal("guest not upgraded in place")
	}
	if len(registeredEvents) != 1 || registeredEvents[0].User.ID != c.Record.ID {
		t.Fatalf("expected one registration event for the upgraded account: %+v", registeredEvents)
	}
	if w := call(t, h, "/api/auth/v1/user", nil, &c); w.Code != 401 {
		t.Fatal("old guest session active")
	}
	if w := call(t, h, "/api/auth/v1/identities", map[string]any{"password": "Updated random secret value 482!"}, &c2); w.Code != 400 {
		t.Fatal("binding a new identity must reject password updates")
	}
	if w := call(t, h, "/api/auth/v1/user/password", map[string]any{"password": "Updated random secret value 482!"}, &c2); w.Code != 403 {
		t.Fatal("password change without reverify")
	}
	if w := call(t, h, "/api/auth/v1/reauthenticate", map[string]any{"password": "Guest password with randomness 782!"}, &c2); w.Code != 200 {
		t.Fatalf("reverify: %d %s", w.Code, w.Body)
	}
	c3 := issued(t, call(t, h, "/api/auth/v1/user/password", map[string]any{"password": "Updated random secret value 482!"}, &c2))
	if w := call(t, h, "/api/auth/v1/user", nil, &c2); w.Code != 401 {
		t.Fatal("old password session active")
	}
	// Allow a reset challenge past the send cooldown in this isolated test.
	_, _ = s.App.DB().NewQuery(`UPDATE _auth_challenges SET created_at=created_at-120 WHERE channel='email'`).Execute()
	id, code = getCode(t, s, h, "guest@example.test", "reset", nil)
	if w := call(t, h, "/api/auth/v1/password/reset", map[string]any{"challenge_id": id, "channel": "email", "target": "guest@example.test", "code": code, "password": "Reset new random password 9393!"}, nil); w.Code != 200 {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "/api/auth/v1/user", nil, &c3); w.Code != 401 {
		t.Fatal("reset did not revoke old sessions")
	}
}
func TestSignatureReplayDisabledUserAndExpiry(t *testing.T) {
	s, h := testService(t)
	c := register(t, s, h, "security@example.test")
	r := httptest.NewRequest("GET", "https://sync.example/api/auth/v1/user", nil)
	r.Header.Set("Authorization", "Bearer "+c.Access)
	key, _ := base64.RawURLEncoding.DecodeString(c.SigningKey)
	signature.Sign(r, c.KeyID, key, time.Now())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("signed request: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal("nonce reused")
	}
	_, _ = s.App.DB().NewQuery(`UPDATE _auth_access_tokens SET expires_at=1 WHERE session_id={:id}`).Bind(dbx.Params{"id": c.SessionID}).Execute()
	w = call(t, h, "/api/auth/v1/user", nil, &c)
	if w.Code != 401 || !bytes.Contains(w.Body.Bytes(), []byte("ACCESS_EXPIRED")) {
		t.Fatalf("expiry error: %s", w.Body)
	}
	c = issued(t, call(t, h, "/api/auth/v1/session/refresh", map[string]any{"refresh_token": c.Refresh}, &c))
	u, _ := s.App.FindRecordById("users", c.Record.ID)
	u.Set("status", "disabled")
	if err := s.App.Save(u); err != nil {
		t.Fatal(err)
	}
	if w := call(t, h, "/api/auth/v1/user", nil, &c); w.Code != 401 {
		t.Fatal("disabled account accepted")
	}
}

func TestSessionLimitsApplyAtRefresh(t *testing.T) {
	s, h := testService(t)
	const email = "session-limits@example.test"
	initial := register(t, s, h, email)
	p, err := s.policy(s.App)
	if err != nil || p.Access != 3600 || p.Idle != 0 || p.Absolute != 0 {
		t.Fatalf("default session policy: %+v, %v", p, err)
	}
	if _, err := s.App.DB().NewQuery(`UPDATE _auth_sessions SET created_at=1,refreshed_at=1 WHERE id={:id}`).Bind(dbx.Params{"id": initial.SessionID}).Execute(); err != nil {
		t.Fatal(err)
	}
	issued(t, call(t, h, "/api/auth/v1/session/refresh", map[string]any{"refresh_token": initial.Refresh}, &initial))

	for _, tt := range []struct {
		name     string
		idle     int
		absolute int
		aged     string
		code     string
	}{
		{name: "idle", idle: 60, aged: "refreshed_at", code: sessionInactive},
		{name: "absolute", absolute: 60, aged: "created_at", code: sessionExpired},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.App.DB().NewQuery(`UPDATE _auth_settings SET policy=json_set(policy,'$.idle_seconds',{:idle},'$.absolute_seconds',{:absolute})`).Bind(dbx.Params{"idle": tt.idle, "absolute": tt.absolute}).Execute(); err != nil {
				t.Fatal(err)
			}
			c := issued(t, call(t, h, "/api/auth/v1/signin/password", map[string]any{"channel": "email", "target": email, "password": "A secure random password 3947!"}, nil))
			if _, err := s.App.DB().NewQuery("UPDATE _auth_sessions SET " + tt.aged + "=1 WHERE id={:id}").Bind(dbx.Params{"id": c.SessionID}).Execute(); err != nil {
				t.Fatal(err)
			}
			if w := call(t, h, "/api/auth/v1/user", nil, &c); w.Code != 200 {
				t.Fatalf("access before refresh: %d %s", w.Code, w.Body)
			}
			if w := call(t, h, "/api/auth/v1/session/refresh", map[string]any{"refresh_token": c.Refresh}, &c); w.Code != 401 || !strings.Contains(w.Body.String(), tt.code) {
				t.Fatalf("refresh after limit: %d %s", w.Code, w.Body)
			}
			if w := call(t, h, "/api/auth/v1/user", nil, &c); w.Code != 401 || !strings.Contains(w.Body.String(), sessionRevoked) {
				t.Fatalf("access after refresh: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestLogoutRevokesSessionWithExpiredAccessAndRotatedRefresh(t *testing.T) {
	s, h := testService(t)
	c := register(t, s, h, "expired-logout@example.test")
	current := issued(t, call(t, h, "/api/auth/v1/session/refresh", map[string]any{"refresh_token": c.Refresh}, &c))
	if _, err := s.App.DB().NewQuery(`UPDATE _auth_access_tokens SET expires_at=1 WHERE token_hash={:hash}`).Bind(dbx.Params{"hash": hash(c.Access)}).Execute(); err != nil {
		t.Fatal(err)
	}
	if w := call(t, h, "/api/auth/v1/signout", map[string]any{"refresh_token": c.Refresh}, &c); w.Code != 200 {
		t.Fatalf("logout: %d %s", w.Code, w.Body)
	}
	if w := call(t, h, "/api/auth/v1/session/refresh", map[string]any{"refresh_token": current.Refresh}, &current); w.Code != 401 || !strings.Contains(w.Body.String(), sessionRevoked) {
		t.Fatalf("refresh after logout: %d %s", w.Code, w.Body)
	}
}

func TestLoginOTPCannotRegister(t *testing.T) {
	s, h := testService(t)
	email := "new-login@example.test"
	id, code := getCode(t, s, h, email, "login", nil)
	body := map[string]any{"challenge_id": id, "channel": "email", "purpose": "login", "target": email, "code": code}
	w := call(t, h, "/api/auth/v1/otp/verify", body, nil)
	if w.Code != 404 || !strings.Contains(w.Body.String(), "ACCOUNT_NOT_FOUND") {
		t.Fatalf("unexpected login: %d %s", w.Code, w.Body)
	}
	if _, err := findIdentity(s.App, "email", email); err == nil {
		t.Fatal("login created an account")
	}
}

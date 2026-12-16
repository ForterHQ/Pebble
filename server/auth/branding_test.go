package auth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"

	"pebble/server/auth/challenge"
)

func brandingSettingsCall(t *testing.T, s *Service, h http.Handler, body any) *httptest.ResponseRecorder {
	t.Helper()
	adminCall(t, s, h, "config", nil)
	admin, err := s.App.FindAuthRecordByEmail("_superusers", "admin@example.test")
	if err != nil {
		t.Fatal(err)
	}
	token, err := admin.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("PATCH", "https://sync.example/api/settings", bytes.NewReader(raw))
	req.Header.Set("Authorization", token)
	req.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	return out
}

func TestBrandingSettingsAndPublicIsolation(t *testing.T) {
	s, h := testService(t)
	if s.App.Settings().Meta.AppName != "Pebble" || s.App.Settings().Meta.SenderAddress != "pebble@pebble.com" {
		t.Fatal("default brand must be Pebble")
	}
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 40, G: 120, B: 100, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	logo := "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	out := brandingSettingsCall(t, s, h, map[string]any{"meta": map[string]any{"appName": "Default Pebble", "appNames": map[string]string{"en": "Pebble Journal", "zh-CN": "卵石日记"}, "logo": logo}})
	if out.Code != 200 {
		t.Fatalf("settings save: %d %s", out.Code, out.Body)
	}
	if err := s.App.ReloadSettings(); err != nil {
		t.Fatal(err)
	}
	if productName(s.App, "en-US") != "Pebble Journal" || productName(s.App, "zh-Hans") != "卵石日记" || productName(s.App, "ja") != "Pebble Journal" {
		t.Fatal("localized product fallback incorrect")
	}
	// This endpoint also has to work for an HTTP production administrator login.
	s.Mode = "production"
	req := httptest.NewRequest("GET", "http://sync.example/api/branding?locale=en-US", nil)
	out = httptest.NewRecorder()
	h.ServeHTTP(out, req)
	var payload map[string]any
	if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &payload) != nil || len(payload) != 2 || payload["appName"] != "Pebble Journal" || payload["logo"] != logo {
		t.Fatalf("unsafe or missing public branding: %d %s", out.Code, out.Body)
	}
	if s.App.Settings().Meta.SenderAddress == "" {
		t.Fatal("partial branding save erased settings")
	}
	out = brandingSettingsCall(t, s, h, map[string]any{"meta": map[string]any{"logo": "data:image/svg+xml;base64,PHN2Zz4="}})
	if out.Code != 400 || s.App.Settings().Meta.Logo != logo {
		t.Fatal("unsafe logo accepted or mutated settings")
	}
	out = brandingSettingsCall(t, s, h, map[string]any{"meta": map[string]any{"logo": "", "appNames": map[string]string{"en": ""}}})
	if out.Code != 200 || s.App.Settings().Meta.Logo != "" || productName(s.App, "en") != "Default Pebble" {
		t.Fatalf("reset failed: %d %s", out.Code, out.Body)
	}
}

func TestLocalizedProductInPreviewAndDelivery(t *testing.T) {
	s, h := testService(t)
	cfg, err := s.App.Settings().Clone()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Meta.AppNames = map[string]string{"en": "Pebble Notes", "ja": "小石日記"}
	cfg.Meta.SenderNames = map[string]string{"ja": "Pebble 日本語"}
	cfg.SMTP.Enabled = true
	if err = s.App.Save(cfg); err != nil {
		t.Fatal(err)
	}
	for _, locale := range []string{"en-US", "ja-JP", "de"} {
		out := adminCall(t, s, h, "templates/preview", map[string]string{"locale": locale, "subject": "{{PRODUCT_NAME}}", "body": "{{PRODUCT_NAME}} {{CODE}}"})
		var data map[string]string
		if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &data) != nil || data["subject"] != productName(s.App, locale) {
			t.Fatalf("preview %s: %d %s", locale, out.Code, out.Body)
		}
	}
	if err = s.deliver(s.App, codeRequest{Channel: "email", Purpose: "login", Target: "test@example.test", Locale: "ja-JP"}, challenge.Proof{Code: "846201"}); err != nil {
		t.Fatal(err)
	}
	senders := capturedSenders(s.App)
	if len(senders) != 1 {
		t.Fatalf("expected one delivered message, got sender list: %v", senders)
	}
	parsedSender, err := mail.ParseAddress(senders[0])
	if err != nil || parsedSender.Name != "Pebble 日本語" || parsedSender.Address != s.App.Settings().Meta.SenderAddress {
		t.Fatalf("localized sender identity was not used: %v", senders)
	}
	s.App.Settings().Meta.SenderNames = nil
	if got := notificationSenderName(s.App, "ja-JP"); got != "小石日記" {
		t.Fatalf("sender name should fall back to the localized product name, got %q", got)
	}
	messages := capturedMessages(s.App)
	if len(messages) != 1 || !strings.Contains(messages[0], "小石日記") || !strings.Contains(messages[0], "846201") {
		t.Fatal("real message did not use localized product and code")
	}
}

func TestInvalidBrandingAndDisabledMethodDeliveryTest(t *testing.T) {
	s, h := testService(t)
	for _, meta := range []map[string]any{
		{"logo": "data:image/png;base64," + strings.Repeat("A", 350001)},
		{"logo": "data:image/jpeg;base64,bm90IGFuIGltYWdl"},
		{"appNames": map[string]string{"en": strings.Repeat("界", 256)}},
		{"appNames": map[string]string{"<script>": "Pebble"}},
	} {
		if out := brandingSettingsCall(t, s, h, map[string]any{"meta": meta}); out.Code != 400 {
			t.Fatalf("invalid branding accepted: %d", out.Code)
		}
	}
	email, _ := s.provider(s.App, "email")
	if out := adminCall(t, s, h, "providers/email", map[string]any{"enabled": false, "config": email.Config}); out.Code != 200 {
		t.Fatal(out.Body)
	}
	payload := map[string]string{"channel": "email", "purpose": "login", "target": "server-test@example.test", "locale": "en"}
	if out := call(t, h, "/api/auth/v1/challenges", payload, nil); out.Code != 400 {
		t.Fatal("disabled login allowed app challenges")
	}
	if out := adminCall(t, s, h, "test-delivery", payload); out.Code != 200 {
		t.Fatalf("admin must be able to test delivery before enabling login: %d %s", out.Code, out.Body)
	}
	email, _ = s.provider(s.App, "email")
	if email.Enabled {
		t.Fatal("delivery test enabled login")
	}
	req := httptest.NewRequest("GET", "http://sync.example/api/settings", nil)
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	if out.Code != 403 {
		t.Fatal("public branding bypassed private settings protection")
	}
}

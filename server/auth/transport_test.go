package auth

import (
	"net/http/httptest"
	"testing"
)

func TestSecureTransportTrustBoundary(t *testing.T) {
	t.Setenv("PEBBLE_PUBLIC_URL", "https://sync.example.com")
	t.Setenv("PEBBLE_TRUSTED_PROXY_CIDRS", "10.0.0.0/8")
	r := httptest.NewRequest("POST", "http://sync.example.com/api/auth/v1/verify", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	r.RemoteAddr = "203.0.113.1:2222"
	if secureTransport(r) {
		t.Fatal("spoofed proxy accepted")
	}
	r.RemoteAddr = "10.0.0.2:2222"
	if !secureTransport(r) {
		t.Fatal("trusted proxy rejected")
	}
	r.Host = "evil.example.com"
	if secureTransport(r) {
		t.Fatal("wrong authority accepted")
	}
}
func TestNotificationTemplatesOnlyAllowExplicitVariables(t *testing.T) {
	values := map[string]string{"PRODUCT_NAME": "日常", "CODE": "123456", "EXPIRES_MINUTES": "5"}
	got, e := render("{{ PRODUCT_NAME }}：{{CODE}}，{{EXPIRES_MINUTES}} 分钟", values)
	if e != nil || got != "日常：123456，5 分钟" {
		t.Fatal(got, e)
	}
	for _, text := range []string{"{{.CODE}}", "{{printf CODE}}", "{{UNKNOWN}}", "{{CODE", "{{CODE}}{{end}}"} {
		if _, e := render(text, values); e == nil {
			t.Fatal("template accepted", text)
		}
	}
}

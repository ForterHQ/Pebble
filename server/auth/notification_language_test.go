package auth

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pebble/pebble/core"
)

func TestNotificationLanguageRegionMatching(t *testing.T) {
	cases := []struct{ locale, region, want string }{
		{"en-US", "CN", "en"}, {"zh-Hant-HK", "", "zh-TW"}, {"zh-Hans-SG", "", "zh-CN"},
		{"zh", "TW", "zh-TW"}, {"zh-Hans", "TW", "zh-CN"}, {"zh-Hant", "CN", "zh-TW"},
		{"pt", "PT", "pt"}, {"pt", "BR", "pt-BR"}, {"pt-PT", "BR", "pt"},
		{"ja-JP", "US", "ja"}, {"en_US", "", "en"},
	}
	for _, tc := range cases {
		t.Run(tc.locale+"/"+tc.region, func(t *testing.T) {
			got, ok := matchNotificationLocale(tc.locale, tc.region)
			if !ok || got != tc.want {
				t.Fatalf("got %s %v; want %s", got, ok, tc.want)
			}
		})
	}
	for _, value := range []string{"", "zz-ZZ", "../../en", "*"} {
		if _, ok := matchNotificationLocale(value, ""); ok {
			t.Fatalf("unsupported language accepted: %s", value)
		}
	}
}

func TestRequestLanguageDeterminesActualMail(t *testing.T) {
	s, h := testService(t)
	cfg, err := s.App.Settings().Clone()
	if err != nil {
		t.Fatal(err)
	}
	cfg.SMTP.Enabled = true
	if err = s.App.Save(cfg); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ locale, region, header, want string }{
		{"", "", "fr-CA, en-US;q=0.8", "fr"},
		{"ja-JP", "US", "en-US", "ja"},
		{"zh", "TW", "en-US", "zh-TW"},
		{"pt", "PT", "en-US", "pt"},
		{"", "", "zz-ZZ, de-DE;q=0.9", "de"},
		{"", "", "de;q=0, en;q=1", "en"},
		{"", "", "fr;q=0.5, de-DE;q=0.9, en;q=0.2", "de"},
		{"", "", "../../en, ja-JP;q=0.8", "ja"},
		{"", "", "zz-ZZ", "zh-CN"},
	}
	for index, tc := range cases {
		body, _ := json.Marshal(map[string]string{"channel": "email", "purpose": "register", "target": string(rune('a'+index)) + "@example.test", "locale": tc.locale, "region": tc.region})
		req := httptest.NewRequest("POST", "https://sync.example/api/auth/v1/challenges", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept-Language", tc.header)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		var result struct {
			Locale string `json:"locale"`
		}
		if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &result) != nil || result.Locale != tc.want {
			t.Fatalf("%s %s: %d %s", tc.locale, tc.header, out.Code, out.Body)
		}
		row, err := s.messageTemplate(s.App, "register", tc.want, "email")
		if err != nil {
			t.Fatal(err)
		}
		subject, _ := render(row.Subject, map[string]string{"PRODUCT_NAME": productName(s.App, tc.want)})
		messages := capturedMessages(s.App)
		actual := messages[len(messages)-1]
		if !strings.Contains(actual, subject) || strings.Contains(actual, "{{CODE}}") || actual == "" {
			t.Fatalf("wrong actual delivery for %s", tc.want)
		}
	}
}

func TestNotificationLanguageUsesConfiguredFallback(t *testing.T) {
	s, _ := testService(t)
	if _, err := s.App.DB().NewQuery(`UPDATE _auth_settings SET default_locale='ja' WHERE id='default'`).Execute(); err != nil {
		t.Fatal(err)
	}
	re := &core.RequestEvent{App: s.App}
	re.Request = httptest.NewRequest("POST", "/", nil)
	re.Request.Header.Set("Accept-Language", "zz-ZZ, *;q=0.1")
	got, err := notificationRequestLocale(re, "zz-ZZ", "US")
	if err != nil || got != "ja" {
		t.Fatalf("got %s %v; want configured ja", got, err)
	}
}

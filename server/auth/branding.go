package auth

import (
	"strings"

	"github.com/pebble/pebble/core"
)

func productName(app core.App, locale string) string {
	locale = canonicalNotificationLocale(locale)
	if name := strings.TrimSpace(app.Settings().Meta.AppNames[locale]); name != "" {
		return name
	}
	if name := strings.TrimSpace(app.Settings().Meta.AppNames["en"]); name != "" {
		return name
	}
	if name := strings.TrimSpace(app.Settings().Meta.AppName); name != "" {
		return name
	}
	return "Pebble"
}

func notificationSenderName(app core.App, locale string) string {
	locale = canonicalNotificationLocale(locale)
	if name := strings.TrimSpace(app.Settings().Meta.SenderNames[locale]); name != "" {
		return name
	}
	if name := strings.TrimSpace(app.Settings().Meta.SenderNames["en"]); name != "" {
		return name
	}
	return productName(app, locale)
}

func (s *Service) bindBranding(e *core.ServeEvent) {
	// Public allowlist: never include SMTP credentials or other settings here.
	e.Router.GET("/api/branding", func(re *core.RequestEvent) error {
		re.Response.Header().Set("Cache-Control", "no-store")
		return re.JSON(200, map[string]any{"appName": productName(re.App, re.Request.URL.Query().Get("locale")), "logo": re.App.Settings().Meta.Logo})
	})
}

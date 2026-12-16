package auth

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed locales/notifications.json
var notificationDefaultsJSON []byte

type NotificationLocale struct {
	Code            string `json:"code"`
	Name            string `json:"name"`
	CodeSubject     string `json:"code_subject"`
	CodeBody        string `json:"code_body"`
	SecuritySubject string `json:"security_subject"`
	SecurityBody    string `json:"security_body"`
	LoginSubject    string `json:"login_subject"`
	LoginBody       string `json:"login_body"`
}

func notificationLocales() []NotificationLocale {
	var rows []NotificationLocale
	if err := json.Unmarshal(notificationDefaultsJSON, &rows); err != nil {
		panic(err)
	}
	return rows
}
func supportedLocale(code string) bool {
	for _, row := range notificationLocales() {
		if row.Code == code {
			return true
		}
	}
	return false
}
func defaultTemplates() []Template {
	rows := []Template{}
	for _, locale := range notificationLocales() {
		for _, purpose := range []string{"login", "register", "bind", "reverify", "reset", "security", "login_notice"} {
			subject, body := locale.CodeSubject, locale.CodeBody
			if purpose == "security" {
				subject, body = locale.SecuritySubject, locale.SecurityBody
			}
			if purpose == "login_notice" {
				subject, body = locale.LoginSubject, locale.LoginBody
			}
			rows = append(rows, Template{ID: "default-" + locale.Code + "-" + purpose, Purpose: purpose, Locale: locale.Code, Channel: "email", Version: 1, Subject: subject, Body: body, ParamOrder: "[]"})
			if purpose != "security" && purpose != "login_notice" {
				rows = append(rows, Template{ID: fmt.Sprintf("default-phone-%s-%s", locale.Code, purpose), Purpose: purpose, Locale: locale.Code, Channel: "phone", Region: "+86", Provider: "tencent_sms", Version: 1, Body: body, ParamOrder: `["CODE","EXPIRES_MINUTES"]`})
			}
		}
	}
	return rows
}

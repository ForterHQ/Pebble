package auth

import (
	"encoding/json"
	"errors"
	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/mails"
	"github.com/pocketbase/dbx"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"pebble/server/auth/challenge"
	"strings"
	"testing"
	"time"
)

func adminCall(t *testing.T, s *Service, h http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	return adminRequest(t, s, h, method, path, body)
}

func adminRequest(t *testing.T, s *Service, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	col, err := s.App.FindCollectionByNameOrId("_superusers")
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.App.FindAuthRecordByEmail(col, "admin@example.test")
	if err != nil {
		r = core.NewRecord(col)
		r.SetEmail("admin@example.test")
		r.SetPassword("test-password-for-admin-123")
		if err = s.App.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	token, err := r.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "https://sync.example/api/auth/v1/admin/"+path, strings.NewReader(string(raw)))
	req.Header.Set("Authorization", token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}
func TestThirtyLocalesAndTemplateValidation(t *testing.T) {
	s, h := testService(t)
	if len(notificationLocales()) != 30 {
		t.Fatal("expected 30 built-in languages")
	}
	for _, l := range notificationLocales() {
		row, err := s.messageTemplate(s.App, "login", l.Code, "email")
		if err != nil {
			t.Fatal(err)
		}
		if row.Locale != l.Code {
			t.Fatalf("unexpected language fallback: %s", l.Code)
		}
		body, err := render(row.Body, map[string]string{"PRODUCT_NAME": "Demo", "CODE": "024681", "EXPIRES_MINUTES": "5"})
		if err != nil || !strings.Contains(body, "024681") || !strings.Contains(body, "5") {
			t.Fatalf("code missing for %s", l.Code)
		}
	}
	w := adminCall(t, s, h, "templates", nil)
	var rows []Template
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rows) != nil || len(rows) != 360 {
		t.Fatalf("latest template listing: %d, count %d", w.Code, len(rows))
	}
	row, _ := s.messageTemplate(s.App, "login", "zh-CN", "email")
	row.Body = "没有验证码的通知"
	if w = adminCall(t, s, h, "templates", row); w.Code != 400 {
		t.Fatalf("missing code template accepted: %d", w.Code)
	}
	row.Body = "测试验证码 {{ CODE }}，{{EXPIRES_MINUTES}} 分钟有效。"
	if w = adminCall(t, s, h, "templates", row); w.Code != 200 {
		t.Fatalf("save failed: %d %s", w.Code, w.Body)
	}
	if err := s.initTemplates(s.App); err != nil {
		t.Fatal(err)
	}
	saved, err := s.messageTemplate(s.App, "login", "zh-CN", "email")
	if err != nil || saved.Body != row.Body || saved.Version != 2 {
		t.Fatal("restart overwrote published custom template")
	}
}

func TestSMTPServerListKeepsPasswordsPrivateAndPreservesUnchangedCredentials(t *testing.T) {
	s, h := testService(t)
	initial := map[string]any{"smtpServers": []map[string]any{{
		"id": "primary", "name": "Primary", "enabled": true, "host": "smtp.example.test",
		"port": 587, "username": "mailer@example.test", "password": "smtp-secret", "authMethod": "PLAIN",
	}}}
	if response := brandingSettingsCall(t, s, h, initial); response.Code != 200 {
		t.Fatalf("save SMTP list: %d %s", response.Code, response.Body)
	}
	if got := s.App.Settings().SMTPServers[0].Password; got != "smtp-secret" {
		t.Fatalf("SMTP credential was not stored: %q", got)
	}
	settingsJSON, err := json.Marshal(s.App.Settings())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(settingsJSON), "smtp-secret") || !strings.Contains(string(settingsJSON), `"passwordSet":true`) {
		t.Fatalf("SMTP password was exposed or saved marker missing: %s", settingsJSON)
	}
	updated := map[string]any{"smtpServers": []map[string]any{{
		"id": "primary", "name": "Primary changed", "enabled": true, "host": "smtp.example.test",
		"port": 587, "username": "mailer@example.test", "authMethod": "PLAIN",
	}}}
	if response := brandingSettingsCall(t, s, h, updated); response.Code != 200 {
		t.Fatalf("update SMTP list: %d %s", response.Code, response.Body)
	}
	if got := s.App.Settings().SMTPServers[0].Password; got != "smtp-secret" {
		t.Fatalf("unchanged SMTP credential was lost: %q", got)
	}
}
func TestDevelopmentSMTPDeliversActualVerificationMessage(t *testing.T) {
	s, h := testService(t)
	s.App.Settings().SMTPServers = []core.SMTPConfig{{
		ID: "primary", Name: "Primary", Enabled: true, Host: "smtp.example.test", Port: 587,
	}}
	w := call(t, h, "/api/auth/v1/challenges", map[string]any{"channel": "email", "target": "user@example.test", "purpose": "register", "locale": "ja-JP"}, nil)
	messages := capturedMessages(s.App)
	if w.Code != 200 || len(messages) != 1 {
		t.Fatalf("Pebble mailer not used: %d %s", w.Code, w.Body)
	}
	if transports := capturedTransports(s.App); len(transports) != 1 || transports[0] != "smtp" {
		t.Fatalf("configured SMTP transport was not selected: %v", transports)
	}
	if !strings.Contains(messages[0], "確認コード") {
		t.Fatal("locale fallback not used")
	}
	digits := false
	for _, word := range strings.FieldsFunc(messages[0], func(r rune) bool { return r < '0' || r > '9' }) {
		if len(word) == 6 {
			digits = true
		}
	}
	if !digits {
		t.Fatal("SMTP message did not contain a six digit code")
	}
	// Pebble's separate login notification stays concise and configurable.
	col, _ := s.App.FindCollectionByNameOrId("_superusers")
	admin := core.NewRecord(col)
	admin.SetEmail("admin@example.test")
	admin.SetPassword("admin-password-very-long")
	if err := s.App.Save(admin); err != nil {
		t.Fatal(err)
	}
	if err := mails.SendRecordAuthAlert(s.App, admin, "IP and verbose user agent"); err != nil {
		t.Fatal(err)
	}
	messages = capturedMessages(s.App)
	if len(messages) != 2 || strings.Contains(messages[1], "IP and verbose") || !strings.Contains(messages[1], "新设备") {
		t.Fatal("old verbose login alert remains")
	}
}

func TestEmailWithoutSMTPUsesPebbleSendmailAndPublishedTemplate(t *testing.T) {
	s, h := testService(t)
	if s.App.Settings().SMTP.Enabled {
		t.Fatal("expected SMTP to be disabled")
	}
	row, err := s.messageTemplate(s.App, "register", "zh-CN", "email")
	if err != nil {
		t.Fatal(err)
	}
	row.Subject = "自定义注册标题"
	row.Body = "自定义验证码 {{CODE}} 有效 {{EXPIRES_MINUTES}} 分钟"
	if out := adminCall(t, s, h, "templates", row); out.Code != 200 {
		t.Fatalf("save template: %d %s", out.Code, out.Body)
	}
	meta := s.App.Settings().Meta
	meta.SenderNames = map[string]string{"zh-CN": "自定义发件人"}
	meta.SenderAddress = "noreply@example.test"
	s.App.Settings().Meta = meta
	w := call(t, h, "/api/auth/v1/challenges", map[string]any{"channel": "email", "target": "user@example.test", "purpose": "register", "locale": "zh-CN"}, nil)
	if w.Code != 200 {
		t.Fatalf("send verification email: %d %s", w.Code, w.Body)
	}
	messages := capturedMessages(s.App)
	if len(messages) != 1 || !strings.Contains(messages[0], "自定义注册标题") || !strings.Contains(messages[0], "自定义验证码") {
		t.Fatalf("published template was not used: %v", messages)
	}
	if transports := capturedTransports(s.App); len(transports) != 1 || transports[0] != "sendmail" {
		t.Fatalf("sendmail fallback not selected with SMTP disabled: %v", transports)
	}
	senders := capturedSenders(s.App)
	if len(senders) != 1 {
		t.Fatalf("sender identity was not applied independently of SMTP: %v", senders)
	}
	parsedSender, err := mail.ParseAddress(senders[0])
	if err != nil || parsedSender.Name != "自定义发件人" || parsedSender.Address != "noreply@example.test" {
		t.Fatalf("sender identity was not applied independently of SMTP: %v", senders)
	}
}

func TestPebbleAuthAlertUsesSavedAuthServiceTemplate(t *testing.T) {
	s, h := testService(t)
	row, err := s.messageTemplate(s.App, "login_notice", "", "email")
	if err != nil {
		t.Fatal(err)
	}
	row.Subject = "{{PRODUCT_NAME}} 登录通知已更新"
	row.Body = "自定义通知 {{PRODUCT_NAME}}：{{ALERT_INFO}}"
	if out := adminCall(t, s, h, "templates", row); out.Code != 200 {
		t.Fatalf("save auth alert template: %d %s", out.Code, out.Body)
	}
	admin, err := s.App.FindAuthRecordByEmail("_superusers", "admin@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if err = mails.SendRecordAuthAlert(s.App, admin, "192.0.2.4 new device"); err != nil {
		t.Fatal(err)
	}
	messages := capturedMessages(s.App)
	if len(messages) != 1 || !strings.Contains(messages[0], "登录通知已更新") || !strings.Contains(messages[0], "192.0.2.4 new device") || strings.Contains(messages[0], "new location") {
		t.Fatalf("Pebble auth alert did not use the saved authentication template: %v", messages)
	}
}

func TestAdminCanRevealSavedSMTPCredential(t *testing.T) {
	s, h := testService(t)
	const secret = "saved-smtp-credential"
	s.App.Settings().SMTPServers = []core.SMTPConfig{{ID: "primary", Password: secret}}
	w := adminCall(t, s, h, "smtp/credential?id=primary", nil)
	var response map[string]string
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response["password"] != secret {
		t.Fatalf("saved SMTP credential was not returned to the authenticated admin: %d %s", w.Code, w.Body)
	}
}

func TestAdminGenericEmailTestUsesCustomTextAndDefaults(t *testing.T) {
	s, h := testService(t)
	if out := adminCall(t, s, h, "test-email", map[string]string{
		"target": "test@example.test", "subject": "自定义主题", "body": "自定义正文",
	}); out.Code != 200 {
		t.Fatalf("generic email test failed: %d %s", out.Code, out.Body)
	}
	if out := adminCall(t, s, h, "test-email", map[string]string{"target": "test@example.test"}); out.Code != 200 {
		t.Fatalf("default email test failed: %d %s", out.Code, out.Body)
	}
	messages := capturedMessages(s.App)
	if len(messages) != 2 || messages[0] != "自定义主题\n自定义正文" || messages[1] != "测试\n测试" {
		t.Fatalf("generic test email contents mismatch: %v", messages)
	}
}

func TestAttemptFreezePersistsAndCoversPasswordAndCode(t *testing.T) {
	s, h := testService(t)
	policy, _ := s.policy(s.App)
	policy.MaxFailures = 2
	raw, _ := json.Marshal(policy)
	if _, err := s.App.DB().NewQuery(`UPDATE _auth_settings SET policy={:p} WHERE id='default'`).Bind(dbx.Params{"p": string(raw)}).Execute(); err != nil {
		t.Fatal(err)
	}
	id, code := getCode(t, s, h, "lock@example.test", "login", nil)
	body := map[string]any{"channel": "email", "target": "lock@example.test", "password": "incorrect"}
	if w := call(t, h, "/api/auth/v1/password/login", body, nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	err := s.consumeProof(s.App, id, "login", "email", "lock@example.test", "wrong", policy.CodeAttempts, func(core.App) error { return nil })
	if !errors.Is(err, challenge.ErrInvalidProof) {
		t.Fatal(err)
	}
	if err = s.checkAttempts(s.App, "email", "lock@example.test", policy); !errors.Is(err, errAccountLocked) {
		t.Fatal("not frozen")
	}
	if w := call(t, h, "/api/auth/v1/password/login", body, nil); w.Code != 429 {
		t.Fatal("password not frozen")
	}
	called := false
	if err = s.consumeProof(s.App, id, "login", "email", "lock@example.test", code, policy.CodeAttempts, func(core.App) error { called = true; return nil }); !errors.Is(err, errAccountLocked) || called {
		t.Fatal("valid code bypassed freeze")
	}
	if _, err = s.App.DB().NewQuery(`UPDATE _auth_attempt_limits SET locked_until={:expired}`).Bind(dbx.Params{"expired": time.Now().Unix() - 1}).Execute(); err != nil {
		t.Fatal(err)
	}
	if err = s.checkAttempts(s.App, "email", "lock@example.test", policy); err != nil {
		t.Fatal("freeze did not expire")
	}
}

func TestEmailDeliveryFailureMessagesAreActionableAndRedacted(t *testing.T) {
	scenarios := []struct {
		transport string
		err       string
		want      string
	}{
		{"smtp", "smtp mail from: 553 Mail from must equal authorized user", "邮件服务商拒绝了发件邮箱。请确认 SMTP 用户名对应的邮箱已获准作为发件邮箱。"},
		{"smtp", "smtp authentication: 535 invalid credentials", "SMTP 认证失败，请检查用户名、授权码和认证方式。"},
		{"smtp", "smtp tls handshake: connection reset by peer", "SMTP TLS 连接失败。465 端口自动使用隐式 TLS；587 端口应关闭隐式 TLS并使用 STARTTLS。"},
		{"smtp", "smtp connect: i/o timeout", "SMTP 服务器连接失败或响应超时，请检查网络、主机、端口和 TLS 设置。"},
		{"sendmail", "failed to locate executable", "测试邮件发送失败，系统邮件程序未接受发送请求，请检查 sendmail 配置。"},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.err, func(t *testing.T) {
			got := emailDeliveryFailureMessage(scenario.transport, errors.New(scenario.err))
			if got != scenario.want {
				t.Fatalf("unexpected failure message: %q", got)
			}
		})
	}
}

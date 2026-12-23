package auth

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/mailer"
	"github.com/pocketbase/dbx"
	"pebble/server/auth/credentials"
)

func (s *Service) bindAdmin(e *core.ServeEvent) {
	g := e.Router.Group("/api/auth/v1/admin")
	g.Bind(apis.RequireSuperuserAuth())
	g.GET("/smtp/credential", func(re *core.RequestEvent) error {
		id := re.Request.URL.Query().Get("id")
		password := ""
		for _, server := range re.App.Settings().SMTPServers {
			if server.ID == id {
				password = server.Password
				break
			}
		}
		s.audit(re.App, "admin.smtp.credential", "revealed", "admin", re.Auth.Id, "")
		return re.JSON(200, map[string]string{"password": password})
	})
	g.GET("/config", func(re *core.RequestEvent) error {
		providers := []Provider{}
		for _, key := range []string{"email", "phone", "apple", "wechat", "google", "anonymous", "tencent_sms"} {
			p, err := s.provider(re.App, key)
			if err != nil {
				return err
			}
			if key == "apple" {
				p.AndroidReady = s.appleBrowserConfig().ready()
				p.Ready = s.providerConfigured(re.App, p)
			}
			providers = append(providers, p)
		}
		p, err := s.policy(re.App)
		if err != nil {
			return err
		}
		var locale string
		var version int
		if err = re.App.DB().NewQuery(`SELECT default_locale,version FROM _auth_settings WHERE id='default'`).Row(&locale, &version); err != nil {
			return err
		}
		transport := "系统邮件程序（sendmail）"
		if smtpEnabled(re.App.Settings()) {
			transport = "SMTP"
		}
		return re.JSON(200, map[string]any{"providers": providers, "policy": p, "default_locale": locale, "version": version, "mode": s.Mode, "product_name": re.App.Settings().Meta.AppName, "product_names": re.App.Settings().Meta.AppNames, "locales": notificationLocales(), "smtp_enabled": smtpEnabled(re.App.Settings()), "email_transport": transport})
	})
	g.POST("/providers/{key}", s.saveProvider)
	g.POST("/policy", func(re *core.RequestEvent) error {
		var req struct {
			Policy  Policy `json:"policy"`
			Locale  string `json:"default_locale"`
			Version int    `json:"version"`
		}
		if read(re, &req) != nil {
			return fail(re, 400, "INVALID_INPUT", "策略格式无效")
		}
		p := req.Policy
		if p.AttemptWindow < 60 || p.AttemptWindow > 86400 || p.MaxFailures < 1 || p.MaxFailures > 100 || p.LockSeconds < 60 || p.LockSeconds > 604800 || p.PasswordMin < credentials.MinPasswordLength || p.PasswordMin > 128 || p.CodeSeconds < 60 || p.CodeSeconds > 900 || p.CodeAttempts < 1 || p.CodeAttempts > 10 || p.Resend < 30 || p.Resend > 300 || p.Access < 60 || p.Access > 3600 || !validSessionLimit(p.Idle) || !validSessionLimit(p.Absolute) || p.Window < 30 || p.Window > 300 || !supportedLocale(req.Locale) {
			return fail(re, 400, "INVALID_POLICY", "安全策略超出允许范围")
		}
		b, _ := json.Marshal(p)
		result, err := re.App.DB().NewQuery(`UPDATE _auth_settings SET policy={:p},default_locale={:l},version=version+1,updated_at={:now},updated_by={:u} WHERE id='default' AND version={:version}`).Bind(dbx.Params{"p": string(b), "l": req.Locale, "now": time.Now().Unix(), "u": re.Auth.Id, "version": req.Version}).Execute()
		if err != nil {
			return err
		}
		n, _ := result.RowsAffected()
		if n != 1 {
			return fail(re, 409, "CONFIG_CHANGED", "配置已变化，请重新读取")
		}
		s.audit(re.App, "admin.policy", "ok", "admin", "", "")
		return re.JSON(200, map[string]bool{"ok": true})
	})
	g.GET("/templates", func(re *core.RequestEvent) error {
		rows := []Template{}
		err := re.App.DB().NewQuery(`SELECT ` + templateColumns + ` FROM _auth_templates WHERE state='published' ORDER BY purpose,channel,locale`).All(&rows)
		if err != nil {
			return err
		}
		return re.JSON(200, rows)
	})
	g.GET("/templates/defaults", func(re *core.RequestEvent) error { return re.JSON(200, defaultTemplates()) })
	g.POST("/templates", s.saveTemplate)
	g.POST("/templates/preview", func(re *core.RequestEvent) error {
		var req struct {
			Locale  string `json:"locale"`
			Subject string `json:"subject"`
			Body    string `json:"body"`
		}
		if read(re, &req) != nil {
			return fail(re, 400, "INVALID_INPUT", "模板格式无效")
		}
		values := map[string]string{"PRODUCT_NAME": productName(re.App, req.Locale), "CODE": "123456", "EXPIRES_MINUTES": "5"}
		subject, err := render(req.Subject, values)
		if err != nil {
			return fail(re, 400, "INVALID_TEMPLATE", "模板变量无效")
		}
		body, err := render(req.Body, values)
		if err != nil {
			return fail(re, 400, "INVALID_TEMPLATE", "模板变量无效")
		}
		return re.JSON(200, map[string]string{"subject": subject, "body": body})
	})
	g.POST("/test-delivery", s.sendCode)
	g.POST("/test-email", s.sendTestEmail)
	g.GET("/users", s.listAdminUsers).Bind(apis.SkipSuccessActivityLog())
	g.DELETE("/users/{id}", s.deleteAdminUser)
	g.GET("/users/{id}/identities/{identity}/subject", s.revealAdminUserIdentity)
	g.GET("/users/{id}", func(re *core.RequestEvent) error {
		u, err := re.App.FindRecordById("users", re.Request.PathValue("id"))
		if err != nil {
			return re.NotFoundError("用户不存在", nil)
		}
		ids := []Identity{}
		if err = re.App.DB().NewQuery(`SELECT id,user_id,provider,namespace,subject_normalized,verified_at,disabled_at FROM _auth_identities WHERE user_id={:u} ORDER BY created_at,id`).Bind(dbx.Params{"u": u.Id}).All(&ids); err != nil {
			return err
		}
		for i := range ids {
			if ids[i].Provider == "email" || ids[i].Provider == "phone" {
				ids[i].Subject = mask(ids[i].Subject)
			}
		}
		sessions := []Session{}
		if err = re.App.DB().NewQuery(`SELECT id,user_id,keyid,device_id,created_at,last_seen_at,refreshed_at,revoked_at FROM _auth_sessions WHERE user_id={:u} ORDER BY created_at DESC LIMIT 100`).Bind(dbx.Params{"u": u.Id}).All(&sessions); err != nil {
			return err
		}
		devices, err := loadDevices(re.App, u.Id)
		if err != nil {
			return err
		}
		return re.JSON(200, map[string]any{"user": UserFromRecord(u), "identities": ids, "devices": devices, "sessions": sessions,
			"created": u.GetString("created"), "last_login_at": u.GetInt("last_login_at")})
	})
	g.PUT("/users/{id}/sync-claims", s.saveSyncClaims)
	g.POST("/users/{id}/extra", func(re *core.RequestEvent) error {
		var req struct {
			Extra map[string]any `json:"extra"`
		}
		if read(re, &req) != nil || req.Extra == nil {
			return fail(re, 400, "INVALID_INPUT", "扩展资料格式无效")
		}
		raw, err := json.Marshal(req.Extra)
		if err != nil || len(raw) > 262144 {
			return fail(re, 400, "INVALID_INPUT", "扩展资料不能超过 256 KB")
		}
		u, err := re.App.FindRecordById("users", re.Request.PathValue("id"))
		if err != nil {
			return re.NotFoundError("用户不存在", nil)
		}
		if err = setUserExtra(u, req.Extra); err != nil {
			return fail(re, 400, "INVALID_INPUT", err.Error())
		}
		if err = re.App.Save(u); err != nil {
			return fail(re, 400, "SAVE_FAILED", "扩展资料保存失败")
		}
		s.audit(re.App, "admin.user.extra", "ok", "admin", u.Id, "")
		return re.JSON(200, map[string]any{"extra": UserFromRecord(u).Extra})
	})
	// Read-only browser for Pebble and Pebble system tables. Table names
	// are sourced from sqlite_master and quoted; this endpoint never accepts SQL.
	g.GET("/system/tables", func(re *core.RequestEvent) error {
		rows := []struct {
			Name string `db:"name" json:"name"`
		}{}
		err := re.App.DB().NewQuery(`SELECT name FROM sqlite_master WHERE type='table' AND name GLOB '_*' AND name NOT LIKE 'sqlite_%' ORDER BY name`).All(&rows)
		if err != nil {
			return err
		}
		return re.JSON(200, rows)
	})
	g.GET("/system/tables/{name}", func(re *core.RequestEvent) error {
		name := re.Request.PathValue("name")
		var exists int
		if err := re.App.DB().NewQuery(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name={:n} AND name NOT LIKE 'sqlite_%'`).Bind(dbx.Params{"n": name}).Row(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return re.NotFoundError("数据表不存在", nil)
		}
		page, _ := strconv.Atoi(re.Request.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		if page > 10000 {
			page = 10000
		}
		quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
		rows, err := re.App.DB().NewQuery(`SELECT * FROM ` + quoted + ` LIMIT 100 OFFSET ` + strconv.Itoa((page-1)*100)).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		columns, err := rows.Columns()
		if err != nil {
			return err
		}
		result := []map[string]any{}
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				return err
			}
			item := map[string]any{}
			for i, column := range columns {
				lower := strings.ToLower(column)
				if strings.Contains(lower, "password") || strings.Contains(lower, "secret") || strings.Contains(lower, "token") || strings.Contains(lower, "credential") || strings.Contains(lower, "signing_key") || strings.Contains(lower, "private_key") || strings.Contains(lower, "code_hash") || lower == "config" || lower == "value" {
					item[column] = "[已隐藏]"
				} else {
					item[column] = values[i]
				}
			}
			result = append(result, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return re.JSON(200, map[string]any{"name": name, "page": page, "page_size": 100, "columns": columns, "rows": result})
	})
	g.POST("/users/{id}/status", func(re *core.RequestEvent) error {
		var req struct {
			Status string `json:"status"`
		}
		if read(re, &req) != nil || (req.Status != "active" && req.Status != "disabled") {
			return fail(re, 400, "INVALID_INPUT", "用户状态无效")
		}
		err := re.App.RunInTransaction(func(tx core.App) error {
			u, err := tx.FindRecordById("users", re.Request.PathValue("id"))
			if err != nil {
				return err
			}
			u.Set("status", req.Status)
			if err = tx.Save(u); err != nil {
				return err
			}
			if req.Status == "disabled" {
				if err := s.revoke(tx, u.Id, ""); err != nil {
					return err
				}
			}
			return auditAdminUser(tx, "admin.user.status."+req.Status, re.Auth.Id, u.Id)
		})
		if errors.Is(err, sql.ErrNoRows) {
			return fail(re, 404, "USER_NOT_FOUND", "用户不存在")
		}
		if err != nil {
			return err
		}
		return re.JSON(200, map[string]any{"ok": true, "status": req.Status})
	})
	g.POST("/devices/revoke", func(re *core.RequestEvent) error {
		var req struct {
			DeviceID string `json:"device_id"`
		}
		if read(re, &req) != nil || req.DeviceID == "" {
			return fail(re, 400, "INVALID_INPUT", "设备信息无效")
		}
		_, err := re.App.DB().NewQuery(`UPDATE _auth_sessions SET revoked_at={:now} WHERE device_id={:device} AND revoked_at IS NULL`).Bind(dbx.Params{"now": time.Now().Unix(), "device": req.DeviceID}).Execute()
		if err != nil {
			return err
		}
		return re.JSON(200, map[string]bool{"ok": true})
	})
	g.POST("/sessions/revoke", func(re *core.RequestEvent) error {
		var req struct {
			Session string `json:"session_id"`
		}
		if read(re, &req) != nil {
			return fail(re, 400, "INVALID_INPUT", "会话请求无效")
		}
		_, err := re.App.DB().NewQuery(`UPDATE _auth_sessions SET revoked_at={:now} WHERE id={:id}`).Bind(dbx.Params{"now": time.Now().Unix(), "id": req.Session}).Execute()
		if err != nil {
			return err
		}
		s.audit(re.App, "admin.session.revoke", "ok", "admin", "", "")
		return re.JSON(200, map[string]bool{"ok": true})
	})
	g.GET("/audit", func(re *core.RequestEvent) error {
		type item struct {
			Event   string `db:"event" json:"event"`
			Result  string `db:"result" json:"result"`
			User    string `db:"user_id" json:"user_id"`
			Target  string `db:"masked_target" json:"masked_target"`
			Created int64  `db:"created_at" json:"created_at"`
		}
		rows := []item{}
		err := re.App.DB().NewQuery(`SELECT event,result,COALESCE(user_id,'') AS user_id,COALESCE(masked_target,'') AS masked_target,created_at FROM _auth_audit ORDER BY created_at DESC LIMIT 200`).All(&rows)
		if err != nil {
			return err
		}
		return re.JSON(200, rows)
	})
}

func smtpEnabled(settings *core.Settings) bool {
	if len(settings.SMTPServers) > 0 {
		for _, server := range settings.SMTPServers {
			if server.Enabled {
				return true
			}
		}
		return false
	}
	return false
}
func (s *Service) saveProvider(re *core.RequestEvent) error {
	key := re.Request.PathValue("key")
	existing, err := s.provider(re.App, key)
	if err != nil {
		return fail(re, 404, "NOT_FOUND", "登录提供方不存在")
	}
	var req struct {
		Enabled bool           `json:"enabled"`
		Config  map[string]any `json:"config"`
		Secret  string         `json:"secret"`
		Revoke  bool           `json:"revoke_sessions"`
	}
	if read(re, &req) != nil || req.Config == nil {
		return fail(re, 400, "INVALID_INPUT", "提供方配置无效")
	}
	allowed := map[string]bool{"password": true, "code": true}
	if key == "anonymous" {
		allowed = map[string]bool{}
	}
	if key == "apple" || key == "google" || key == "wechat" {
		allowed = map[string]bool{"client_id": true, "redirect_uri": true}
	}
	if key == "tencent_sms" {
		allowed = map[string]bool{"secret_id": true, "app_id": true, "sign_name": true, "region": true}
	}
	for k, v := range req.Config {
		if !allowed[k] {
			return fail(re, 400, "INVALID_INPUT", "不支持的配置字段")
		}
		switch k {
		case "password", "code":
			if _, ok := v.(bool); !ok {
				return fail(re, 400, "INVALID_INPUT", "开关必须为布尔值")
			}
		default:
			if value, ok := v.(string); !ok || len(value) > 2048 {
				return fail(re, 400, "INVALID_INPUT", "配置值无效")
			}
		}
	}
	if (key == "email" || key == "phone") && req.Enabled {
		password, _ := req.Config["password"].(bool)
		code, _ := req.Config["code"].(bool)
		if !password && !code {
			return fail(re, 400, "INVALID_INPUT", "至少保留一种登录方式")
		}
	}
	existing.Config = req.Config
	existing.Enabled = req.Enabled
	if req.Secret != "" {
		if len(req.Secret) > 8192 {
			return fail(re, 400, "INVALID_INPUT", "密钥过长")
		}
		b, err := s.Keys.Encrypt([]byte(req.Secret), []byte("provider:"+key))
		if err != nil {
			return err
		}
		existing.SecretRef = base64.RawStdEncoding.EncodeToString(b)
		existing.SecretSet = true
	}
	if existing.Enabled && !s.providerConfigured(re.App, existing) {
		return fail(re, 400, "NOT_CONFIGURED", "请先补全该登录方式的配置")
	}
	b, _ := json.Marshal(req.Config)
	err = re.App.RunInTransaction(func(tx core.App) error {
		_, err := tx.DB().NewQuery(`UPDATE _auth_providers SET enabled={:enabled},config={:config},secret_ref={:secret},updated_at={:now},updated_by={:u} WHERE key={:k}`).Bind(dbx.Params{"enabled": req.Enabled, "config": string(b), "secret": existing.SecretRef, "now": time.Now().Unix(), "u": re.Auth.Id, "k": key}).Execute()
		if err != nil {
			return err
		}
		if !req.Enabled && req.Revoke {
			_, err = tx.DB().NewQuery(`UPDATE _auth_sessions SET revoked_at={:now} WHERE login_identity_id IN (SELECT id FROM _auth_identities WHERE provider={:k})`).Bind(dbx.Params{"now": time.Now().Unix(), "k": key}).Execute()
		}
		return err
	})
	if err != nil {
		return err
	}
	s.audit(re.App, "admin.provider."+key, "ok", "admin", "", "")
	return re.JSON(200, map[string]bool{"ok": true})
}

func (s *Service) sendTestEmail(re *core.RequestEvent) error {
	var req struct {
		Target  string `json:"target"`
		Subject string `json:"subject"`
		Body    string `json:"body"`
		Locale  string `json:"locale"`
	}
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "测试邮件内容无效")
	}
	req.Target = strings.TrimSpace(req.Target)
	address, err := mail.ParseAddress(req.Target)
	if err != nil || address.Address != req.Target || address.Name != "" {
		return fail(re, 400, "INVALID_INPUT", "请输入有效的单个收件邮箱")
	}
	if req.Subject == "" {
		req.Subject = "测试"
	}
	if req.Body == "" {
		req.Body = "测试"
	}
	if len(req.Subject) > 300 || strings.ContainsAny(req.Subject, "\r\n") || len(req.Body) > 16000 {
		return fail(re, 400, "INVALID_INPUT", "邮件主题或正文过长")
	}
	meta := re.App.Settings().Meta
	started := time.Now()
	transport := "sendmail"
	if smtpEnabled(re.App.Settings()) {
		transport = "smtp"
	}
	if err = re.App.NewMailClient().Send(&mailer.Message{
		From:    mail.Address{Name: notificationSenderName(re.App, req.Locale), Address: meta.SenderAddress},
		To:      []mail.Address{{Address: address.Address}},
		Subject: req.Subject,
		Text:    req.Body,
	}); err != nil {
		re.App.Logger().Error("测试邮件发送失败", "transport", transport, "elapsed_ms", time.Since(started).Milliseconds(), "error", err)
		return fail(re, 503, "DELIVERY_FAILED", emailDeliveryFailureMessage(transport, err))
	}
	re.App.Logger().Info("测试邮件已提交邮件传输", "transport", transport, "elapsed_ms", time.Since(started).Milliseconds())
	transportName := "系统邮件程序（sendmail）"
	if transport == "smtp" {
		transportName = "SMTP"
	}
	return re.JSON(200, map[string]any{"ok": true, "email_transport": transportName, "elapsed_ms": time.Since(started).Milliseconds()})
}

func emailDeliveryFailureMessage(transport string, err error) string {
	if transport != "smtp" {
		return "测试邮件发送失败，系统邮件程序未接受发送请求，请检查 sendmail 配置。"
	}

	reason := strings.ToLower(err.Error())
	switch {
	case strings.Contains(reason, "mail from must equal authorized user"):
		return "邮件服务商拒绝了发件邮箱。请确认 SMTP 用户名对应的邮箱已获准作为发件邮箱。"
	case strings.Contains(reason, "smtp authentication") || strings.Contains(reason, "535") || strings.Contains(reason, "authentication failed"):
		return "SMTP 认证失败，请检查用户名、授权码和认证方式。"
	case strings.Contains(reason, "smtp tls") || strings.Contains(reason, "smtp starttls") || strings.Contains(reason, "handshake") || strings.Contains(reason, "certificate") || strings.Contains(reason, "unencrypted connection"):
		return "SMTP TLS 连接失败。465 端口自动使用隐式 TLS；587 端口应关闭隐式 TLS并使用 STARTTLS。"
	case strings.Contains(reason, "timeout") || strings.Contains(reason, "reset by peer") || strings.Contains(reason, "connection refused") || strings.Contains(reason, "unexpected eof") || strings.Contains(reason, "eof") || strings.Contains(reason, "no such host") || strings.Contains(reason, "lookup") || strings.Contains(reason, "network is unreachable"):
		return "SMTP 服务器连接失败或响应超时，请检查网络、主机、端口和 TLS 设置。"
	default:
		return "SMTP 拒绝发送测试邮件，请检查服务器配置；详细错误已记录在服务端日志。"
	}
}

func (s *Service) saveTemplate(re *core.RequestEvent) error {
	var req Template
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "模板格式无效")
	}
	if req.Purpose != "login" && req.Purpose != "register" && req.Purpose != "bind" && req.Purpose != "reverify" && req.Purpose != "reset" && req.Purpose != "security" && req.Purpose != "login_notice" {
		return fail(re, 400, "INVALID_INPUT", "模板用途无效")
	}
	if !supportedLocale(req.Locale) || len(req.Body) > 16000 || len(req.Subject) > 300 || req.Channel != "email" && req.Channel != "phone" {
		return fail(re, 400, "INVALID_INPUT", "模板内容无效")
	}
	isNotice := req.Purpose == "security" || req.Purpose == "login_notice"
	values := map[string]string{"PRODUCT_NAME": "示例应用", "CODE": "123456", "EXPIRES_MINUTES": "5"}
	if req.Purpose == "login_notice" {
		values["ALERT_INFO"] = "2026-11-20 12:00:00 · 192.0.2.1 · iOS"
	}
	if _, err := render(req.Subject+req.Body, values); err != nil {
		return fail(re, 400, "INVALID_TEMPLATE", "模板变量无效，请检查当前用途支持的参数")
	}
	if !isNotice && !hasTemplateVariable(req.Body, "CODE") {
		return fail(re, 400, "INVALID_TEMPLATE", "验证码模板正文必须包含 {{CODE}}")
	}
	if req.Channel == "email" {
		req.Region = ""
		req.Provider = ""
		req.ProviderID = ""
		req.ParamOrder = "[]"
		if strings.TrimSpace(req.Subject) == "" || strings.TrimSpace(req.Body) == "" || strings.ContainsAny(req.Subject, "\r\n") {
			return fail(re, 400, "INVALID_TEMPLATE", "请输入邮件标题和正文；标题不能换行")
		}
		if isNotice && (hasTemplateVariable(req.Subject+req.Body, "CODE") || hasTemplateVariable(req.Subject+req.Body, "EXPIRES_MINUTES")) {
			return fail(re, 400, "INVALID_TEMPLATE", "账号通知只支持 PRODUCT_NAME 变量")
		}
	} else {
		req.ProviderID = strings.TrimSpace(req.ProviderID)
		if req.Provider != "tencent_sms" || req.Region != "+86" || isNotice || req.ProviderID == "" {
			return fail(re, 400, "INVALID_TEMPLATE", "保存短信模板需要腾讯云审核后的模板 ID 和 +86 地区")
		}
		var params []string
		if json.Unmarshal([]byte(req.ParamOrder), &params) != nil {
			return fail(re, 400, "INVALID_TEMPLATE", "参数顺序必须是 JSON 数组")
		}
		if !slices.Contains(params, "CODE") {
			return fail(re, 400, "INVALID_TEMPLATE", "短信参数必须包含 CODE")
		}
		for _, p := range params {
			if _, ok := values[p]; !ok {
				return fail(re, 400, "INVALID_TEMPLATE", "短信参数无效")
			}
		}
	}
	var changed bool
	err := re.App.RunInTransaction(func(tx core.App) error {
		params := dbx.Params{"purpose": req.Purpose, "locale": req.Locale, "channel": req.Channel, "region": req.Region, "provider": req.Provider}
		const match = `purpose={:purpose} AND locale={:locale} AND channel={:channel} AND region={:region} AND provider_key={:provider}`
		var current Template
		if err := tx.DB().NewQuery(`SELECT ` + templateColumns + ` FROM _auth_templates WHERE ` + match + ` AND state='published'`).Bind(params).One(&current); err != nil {
			return err
		}
		if req.Version != current.Version {
			return errors.New("模板已被修改，请刷新后重试")
		}
		if req.Subject == current.Subject && req.Body == current.Body && req.ProviderID == current.ProviderID && req.ParamOrder == current.ParamOrder {
			req = current
			return nil
		}
		var version int
		if err := tx.DB().NewQuery(`SELECT MAX(version) FROM _auth_templates WHERE ` + match).Bind(params).Row(&version); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`UPDATE _auth_templates SET state='archived' WHERE ` + match + ` AND state='published'`).Bind(params).Execute(); err != nil {
			return err
		}
		req.ID = random(24)
		req.Version = version + 1
		params["id"] = req.ID
		params["version"] = req.Version
		params["subject"] = req.Subject
		params["body"] = req.Body
		params["template"] = req.ProviderID
		params["order"] = req.ParamOrder
		params["now"] = time.Now().Unix()
		params["u"] = re.Auth.Id
		_, err := tx.DB().NewQuery(`INSERT INTO _auth_templates(id,purpose,locale,channel,region,provider_key,version,state,subject,body,provider_template_id,param_order,updated_at,updated_by) VALUES({:id},{:purpose},{:locale},{:channel},{:region},{:provider},{:version},'published',{:subject},{:body},{:template},{:order},{:now},{:u})`).Bind(params).Execute()
		changed = err == nil
		return err
	})
	if err != nil {
		return fail(re, 409, "SAVE_FAILED", err.Error())
	}
	if changed {
		s.audit(re.App, "admin.template", "ok", "admin", "", "")
	}
	return re.JSON(200, req)
}

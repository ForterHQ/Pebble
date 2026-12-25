package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/pebble/pebble/apis"
	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/hook"
	"github.com/pocketbase/dbx"
	"pebble/server/auth/challenge"
	"pebble/server/modules"
	"pebble/server/modules/outbox"
)

type codeRequest struct {
	Channel string `json:"channel"`
	Target  string `json:"target"`
	Purpose string `json:"purpose"`
	Locale  string `json:"locale"`
	Region  string `json:"region"`
}
type verifyRequest struct {
	codeRequest
	ChallengeID string `json:"challenge_id"`
	Code        string `json:"code"`
	Password    string `json:"password"`
	Name        string `json:"name"`
	DeviceInfo
}

func (s *Service) proofs(app core.App) challenge.Service {
	return challenge.Service{App: app, Secret: s.proofKey}
}
func (s *Service) bind(e *core.ServeEvent) {
	s.bindBranding(e)
	// Pebble remains the administration API. App users use only the unified
	// signed routes, so public CRUD/batch/files/realtime cannot bypass signatures.
	e.Router.Bind(&hook.Handler[*core.RequestEvent]{Priority: apis.DefaultLoadAuthTokenMiddlewarePriority + 1, Func: func(re *core.RequestEvent) error {
		path := re.Request.URL.Path
		if strings.HasPrefix(path, "/api/auth/v1/") || strings.HasPrefix(path, "/api/cloud/v1/") || (strings.HasPrefix(path, "/api/sync/v1/") && path != "/api/sync/v1/status" && !re.HasSuperuserAuth()) {
			secure(re)
		}
		if strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/api/auth/v1/") && !strings.HasPrefix(path, "/api/cloud/v1/") && !strings.HasPrefix(path, "/api/sync/v1/") && path != "/api/health" && !(path == "/api/branding" && re.Request.Method == "GET") {
			adminAuth := strings.HasPrefix(path, "/api/collections/_superusers/") && !strings.Contains(path, "/records")
			assetRead := re.Request.Method == "GET" && strings.HasPrefix(path, "/api/assets/v1/")
			if !adminAuth && !assetRead && !re.HasSuperuserAuth() {
				return fail(re, 403, "ADMIN_ONLY", "请通过统一认证和同步接口访问")
			}
		}
		return re.Next()
	}})
	e.Router.GET("/api/auth/v1/methods", func(re *core.RequestEvent) error {
		p, err := s.policy(re.App)
		if err != nil {
			return err
		}
		methods := []Provider{}
		for _, key := range []string{"email", "phone", "apple", "wechat", "google", "anonymous"} {
			v, err := s.provider(re.App, key)
			if err != nil {
				return err
			}
			v.SecretRef = ""
			if key == "apple" && re.Request.URL.Query().Get("platform") == "android" {
				v.Ready = s.appleBrowserConfig().ready()
			}
			v.Config = map[string]any{"password": v.Bool("password"), "code": v.Bool("code"), "client_id": v.String("client_id"), "redirect_uri": v.String("redirect_uri")}
			methods = append(methods, v)
		}
		locale, err := notificationRequestLocale(re, re.Request.URL.Query().Get("locale"), re.Request.URL.Query().Get("region"))
		if err != nil {
			return err
		}
		return re.JSON(200, map[string]any{
			"methods":              methods,
			"registration_enabled": p.Registration,
			"password_min_length":  p.PasswordMin,
			"product_name":         productName(re.App, locale),
			"mode":                 s.Mode,
		})
	})
	e.Router.POST("/api/auth/v1/otp/send", s.sendCode).BindFunc(func(re *core.RequestEvent) error {
		if re.Request.Header.Get("Authorization") != "" {
			return s.Middleware(false).Func(re)
		}
		return re.Next()
	})
	e.Router.POST("/api/auth/v1/otp/verify", s.verifyCode)
	e.Router.POST("/api/auth/v1/signup", s.verifyCode)
	e.Router.POST("/api/auth/v1/signin/password", s.passwordLogin)
	e.Router.POST("/api/auth/v1/password/reset", s.resetPassword)
	e.Router.POST("/api/auth/v1/signin/anonymous", s.anonymous)
	e.Router.POST("/api/auth/v1/session/refresh", s.refreshRoute)
	e.Router.POST("/api/auth/v1/signout", s.logoutRoute)
	e.Router.GET("/api/auth/v1/user", func(re *core.RequestEvent) error {
		return re.JSON(200, s.userView(re.App, re.Get("authSession").(Session), re.Auth))
	}).Bind(s.Middleware(true))
	e.Router.GET("/api/auth/v1/events", s.streamEvents).Bind(s.Middleware(false), apis.SkipSuccessActivityLog())
	e.Router.PATCH("/api/auth/v1/user", s.updateProfile).Bind(s.Middleware(true))
	e.Router.GET("/api/auth/v1/user/avatar", s.serveAvatar).Bind(s.Middleware(false))
	e.Router.GET("/api/auth/v1/users/{id}", s.readUserProfile).Bind(s.Middleware(false))
	e.Router.POST("/api/auth/v1/users/lookup", s.lookupUserProfiles).Bind(s.MiddlewareWithBodyLimit(false, 8192))
	e.Router.GET("/api/auth/v1/profiles/events", s.streamProfiles).Bind(s.Middleware(false), apis.SkipSuccessActivityLog())
	e.Router.GET("/api/auth/v1/profile-image/{id}/{version}", s.serveProfileImage).Bind(apis.SkipSuccessActivityLog())
	e.Router.GET("/api/auth/v1/users/{id}/avatar/{version}", s.readUserAvatar).Bind(s.Middleware(false))
	e.Router.GET("/api/auth/v1/identities", func(re *core.RequestEvent) error {
		identities := []Identity{}
		err := re.App.DB().NewQuery(`SELECT id,user_id,provider,namespace,subject_normalized,verified_at,disabled_at FROM _auth_identities WHERE user_id={:u}`).Bind(dbx.Params{"u": re.Auth.Id}).All(&identities)
		if err != nil {
			return err
		}
		return re.JSON(200, identities)
	}).Bind(s.Middleware(true))
	e.Router.GET("/api/auth/v1/devices", func(re *core.RequestEvent) error {
		devices, err := loadDevices(re.App, re.Auth.Id)
		if err != nil {
			return err
		}
		return re.JSON(200, devices)
	}).Bind(s.Middleware(true))
	e.Router.GET("/api/auth/v1/sessions", func(re *core.RequestEvent) error {
		result := []Session{}
		err := re.App.DB().NewQuery(`SELECT id,user_id,keyid,device_id,created_at,last_seen_at,refreshed_at,revoked_at FROM _auth_sessions WHERE user_id={:u} ORDER BY created_at DESC LIMIT 100`).Bind(dbx.Params{"u": re.Auth.Id}).All(&result)
		if err != nil {
			return err
		}
		return re.JSON(200, result)
	}).Bind(s.Middleware(true))
	e.Router.POST("/api/auth/v1/reauthenticate", s.reverify).Bind(s.Middleware(false))
	e.Router.POST("/api/auth/v1/identities", s.bindIdentity).Bind(s.Middleware(true))
	e.Router.DELETE("/api/auth/v1/identities/{id}", s.unbindIdentity).Bind(s.Middleware(true))
	e.Router.POST("/api/auth/v1/user/password", s.changePassword).Bind(s.Middleware(true))
	e.Router.DELETE("/api/auth/v1/sessions/{id}", s.revokeDevice).Bind(s.Middleware(true))
	e.Router.DELETE("/api/auth/v1/devices/{id}", s.revokeAllDeviceSessions).Bind(s.Middleware(true))
	e.Router.POST("/api/auth/v1/oauth/authorize", s.prepareOAuth)
	e.Router.POST(AppleBrowserCallbackPath(s.Mode), s.appleBrowserCallback)
	e.Router.POST("/api/auth/v1/oauth/exchange", s.completeOAuth)
	e.Router.POST("/api/auth/v1/identities/oauth/authorize", s.prepareOAuth).Bind(s.Middleware(false))
	e.Router.POST("/api/auth/v1/identities/oauth/exchange", s.completeOAuth).Bind(s.Middleware(true))
	s.bindAdmin(e)
}
func (s *Service) sendCode(re *core.RequestEvent) error {
	var req codeRequest
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "验证码请求无效")
	}
	if !s.limit(re.RemoteIP(), "code", 20, time.Hour) {
		return fail(re, 429, "RATE_LIMITED", "请求过于频繁")
	}
	target, err := normalize(req.Channel, req.Target)
	if err != nil {
		return fail(re, 400, "INVALID_INPUT", err.Error())
	}
	if req.Channel == "phone" && !strings.HasPrefix(target, "+86") {
		return fail(re, 400, "UNSUPPORTED_REGION", "当前短信仅支持 +86 手机号")
	}
	req.Target = target
	if req.Purpose == "bind" || req.Purpose == "reverify" {
		if re.Auth == nil {
			return fail(re, 401, "AUTH_REQUIRED", "需要登录")
		}
	} else if req.Purpose != "login" && req.Purpose != "register" && req.Purpose != "reset" {
		return fail(re, 400, "INVALID_INPUT", "验证码用途无效")
	}
	p, err := s.policy(re.App)
	if err != nil {
		return err
	}
	if err = s.checkAttempts(re.App, req.Channel, target, p); err != nil {
		return fail(re, 429, "ACCOUNT_LOCKED", "尝试次数过多，请在冻结期后重试")
	}
	provider, err := s.provider(re.App, req.Channel)
	isAdminTest := re.HasSuperuserAuth() && re.Request.URL.Path == "/api/auth/v1/admin/test-delivery"
	if !isAdminTest && (err != nil || !provider.Enabled || !provider.Ready) {
		return fail(re, 400, "METHOD_UNAVAILABLE", "登录方式未启用或未配置")
	}
	if !isAdminTest && req.Purpose == "register" && !p.Registration {
		return fail(re, 403, "REGISTRATION_DISABLED", "暂未开放注册")
	}
	if !isAdminTest && req.Purpose == "login" && !provider.Bool("code") {
		return fail(re, 400, "METHOD_DISABLED", "验证码登录已关闭")
	}
	proofService := s.proofs(re.App)
	// Serialize send reservations on this single-file server; delivery happens after
	// inserting the reservation, so an unknown send result still retains cooldown.
	s.mu.Lock()
	var last int64
	var count int
	var attempts int
	err = re.App.DB().NewQuery(`SELECT COALESCE(MAX(created_at),0),count(*),COALESCE(SUM(attempts),0) FROM _auth_challenges WHERE channel={:c} AND target_lookup_hash={:t} AND created_at>{:since}`).Bind(dbx.Params{"c": req.Channel, "t": proofService.TargetHash(req.Channel, target), "since": time.Now().Unix() - 3600}).Row(&last, &count, &attempts)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if time.Now().Unix()-last < int64(p.Resend) || count >= 10 || attempts >= 25 {
		s.mu.Unlock()
		return fail(re, 429, "RATE_LIMITED", "请稍后再发送验证码")
	}
	proof, err := proofService.Create(req.Purpose, req.Channel, target, 1, seconds(p.CodeSeconds))
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if row, ok := re.Get("authSession").(Session); ok {
		_, err = re.App.DB().NewQuery(`UPDATE _auth_challenges SET user_id={:u},session_id={:s} WHERE id={:id}`).Bind(dbx.Params{"u": re.Auth.Id, "s": row.ID, "id": proof.ID}).Execute()
		if err != nil {
			return err
		}
	}
	req.Locale, err = notificationRequestLocale(re, req.Locale, req.Region)
	if err != nil {
		return err
	}
	started := time.Now()
	transport := ""
	if req.Channel == "email" {
		transport = "sendmail"
		if smtpEnabled(re.App.Settings()) {
			transport = "smtp"
		}
	}
	if err = s.deliver(re.App, req, proof); err != nil {
		re.App.Logger().Error("验证码发送失败", "channel", req.Channel, "transport", transport, "elapsed_ms", time.Since(started).Milliseconds(), "error", err)
		s.audit(re.App, "code.delivery", "failed", "system", "", mask(target))
		return fail(re, 503, "DELIVERY_FAILED", "验证码发送失败，请检查服务配置并在冷却后重试")
	}
	re.App.Logger().Info("验证码已提交发送", "channel", req.Channel, "transport", transport, "elapsed_ms", time.Since(started).Milliseconds())
	s.audit(re.App, "code.delivery", "accepted", "system", "", mask(target))
	return re.JSON(200, map[string]any{"challenge_id": proof.ID, "expires_at": proof.ExpiresAt.Unix(), "retry_after": p.Resend, "masked_destination": mask(target), "locale": req.Locale})
}
func (s *Service) verifyCode(re *core.RequestEvent) error {
	var req verifyRequest
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "验证请求无效")
	}
	register := re.Request.URL.Path == "/api/auth/v1/signup"
	if (register && req.Purpose != "register") || (!register && (req.Purpose != "login" || req.Password != "" || req.Name != "")) {
		return fail(re, 400, "INVALID_INPUT", "验证用途无效")
	}
	if !s.limit(re.RemoteIP(), "verify", 60, time.Minute) {
		return fail(re, 429, "RATE_LIMITED", "请求过于频繁")
	}
	target, err := normalize(req.Channel, req.Target)
	if err != nil {
		return fail(re, 400, "INVALID_INPUT", err.Error())
	}
	p, err := s.policy(re.App)
	if err != nil {
		return err
	}
	var encoded string
	if req.Password != "" {
		encoded, err = s.passwordHash(re.App, req.Password)
		if err != nil {
			return fail(re, 400, "WEAK_PASSWORD", err.Error())
		}
	}
	var result Credentials
	err = s.consumeProof(re.App, req.ChallengeID, req.Purpose, req.Channel, target, req.Code, p.CodeAttempts, func(tx core.App) error {
		provider, err := s.provider(tx, req.Channel)
		if err != nil || !provider.Enabled || !provider.Ready {
			return errMethodDisabled
		}
		if req.Purpose == "login" && !provider.Bool("code") {
			return errMethodDisabled
		}
		_, lookupErr := findIdentity(tx, req.Channel, target)
		if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
			return lookupErr
		}
		if register {
			if !p.Registration {
				return errRegistrationDisabled
			}
			if lookupErr == nil {
				return errAlreadyRegistered
			}
		} else if errors.Is(lookupErr, sql.ErrNoRows) {
			return errAccountMissing
		}
		u, i, err := s.accountForVerifiedIdentity(tx, req.Channel, req.Channel, target, req.Name)
		if err != nil {
			return err
		}
		if encoded != "" {
			if err = setPassword(tx, u.Id, encoded); err != nil {
				return err
			}
		}
		result, err = s.login(tx, u, i.ID, req.DeviceInfo, re.RemoteIP(), re.Request.UserAgent())
		return err
	})
	if err != nil {
		return otpFailure(re, err)
	}
	s.audit(re.App, "login.code", "ok", "user", result.Record.ID, mask(target))
	return re.JSON(200, result)
}
func (s *Service) passwordLogin(re *core.RequestEvent) error {
	var req struct {
		Channel  string `json:"channel"`
		Target   string `json:"target"`
		Password string `json:"password"`
		DeviceInfo
	}
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "登录请求无效")
	}
	if !s.limit(re.RemoteIP(), "password", 15, time.Minute) {
		return fail(re, 429, "RATE_LIMITED", "请求过于频繁")
	}
	target, err := normalize(req.Channel, req.Target)
	if err != nil {
		return fail(re, 401, "LOGIN_FAILED", "账号或密码错误")
	}
	policy, err := s.policy(re.App)
	if err != nil {
		return err
	}
	if err = s.checkAttempts(re.App, req.Channel, target, policy); err != nil {
		return fail(re, 429, "ACCOUNT_LOCKED", "尝试次数过多，请在冻结期后重试")
	}
	if !s.limit(target, "password-target", 20, 15*time.Minute) {
		return fail(re, 429, "RATE_LIMITED", "请稍后重试")
	}
	provider, err := s.provider(re.App, req.Channel)
	if err != nil || !provider.Enabled || !provider.Bool("password") {
		return fail(re, 400, "METHOD_DISABLED", "密码登录已关闭")
	}
	identity, err := findIdentity(re.App, req.Channel, target)
	passwordValid := s.verifyPassword(re.App, identity.UserID, req.Password)
	if err != nil || identity.Disabled != nil || identity.Verified == nil || !passwordValid {
		if err := s.failedAttempt(re.App, req.Channel, target, policy); err != nil {
			return err
		}
		return fail(re, 401, "LOGIN_FAILED", "账号或密码错误")
	}
	var result Credentials
	err = re.App.RunInTransaction(func(tx core.App) error {
		u, err := tx.FindRecordById("users", identity.UserID)
		if err != nil || u.GetString("status") != "active" {
			return errors.New("账号不可用")
		}
		result, err = s.login(tx, u, identity.ID, req.DeviceInfo, re.RemoteIP(), re.Request.UserAgent())
		return err
	})
	if err != nil {
		return fail(re, 401, "LOGIN_FAILED", "账号或密码错误")
	}
	s.audit(re.App, "login.password", "ok", "user", identity.UserID, mask(target))
	return re.JSON(200, result)
}
func (s *Service) anonymous(re *core.RequestEvent) error {
	if !s.limit(re.RemoteIP(), "anonymous", 10, time.Hour) {
		return fail(re, 429, "RATE_LIMITED", "请求过于频繁")
	}
	var req struct {
		DeviceInfo
	}
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "请求无效")
	}
	var out Credentials
	err := re.App.RunInTransaction(func(tx core.App) error {
		p, err := s.policy(tx)
		if err != nil {
			return err
		}
		provider, err := s.provider(tx, "anonymous")
		if err != nil || !p.Registration || !provider.Enabled {
			return errors.New("游客登录未启用")
		}
		u, err := s.newUser(tx, "anonymous", "")
		if err != nil {
			return err
		}
		out, err = s.login(tx, u, "", req.DeviceInfo, re.RemoteIP(), re.Request.UserAgent())
		return err
	})
	if err != nil {
		return fail(re, 400, "METHOD_DISABLED", "游客登录暂不可用")
	}
	return re.JSON(200, out)
}

type refreshRequest struct {
	Token string `json:"refresh_token"`
}

func (s *Service) logoutRoute(re *core.RequestEvent) error {
	keyID, err := s.verifySignature(re, 0)
	if errors.Is(err, sql.ErrNoRows) {
		return re.JSON(200, map[string]bool{"ok": true})
	}
	if err != nil {
		return s.signatureFailure(re, err)
	}
	var req refreshRequest
	if read(re, &req) != nil || req.Token == "" {
		return fail(re, 400, "INVALID_INPUT", "退出请求无效")
	}
	invalidToken := false
	err = re.App.RunInTransaction(func(tx core.App) error {
		row, err := s.getSession(tx, keyID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil || row.Revoked != nil {
			return err
		}
		var matches int
		err = tx.DB().NewQuery(`SELECT count(*) FROM _auth_refresh_tokens WHERE session_id={:id} AND token_hash={:hash}`).Bind(dbx.Params{"id": row.ID, "hash": hash(req.Token)}).Row(&matches)
		if err != nil {
			return err
		}
		if matches == 0 {
			invalidToken = true
			return nil
		}
		payload, err := json.Marshal(map[string]string{"session_id": row.ID, "user_id": row.UserID})
		if err != nil {
			return err
		}
		event := modules.Event{Name: modules.EventUserLoggingOut.String(), User: modules.User{ID: row.UserID, Environment: s.Mode}, Payload: payload}
		if s.Extensions != nil && s.Extensions.HasEvent(event.Name, modules.Before) {
			if err := s.Extensions.Dispatch(re.Request.Context(), event, modules.Before); err != nil {
				return err
			}
		}
		if _, err := tx.DB().NewQuery(`UPDATE _auth_sessions SET revoked_at={:now} WHERE id={:id}`).Bind(dbx.Params{"now": time.Now().Unix(), "id": row.ID}).Execute(); err != nil {
			return err
		}
		event.Name = modules.EventUserLoggedOut.String()
		return outbox.Enqueue(tx, s.Extensions, event)
	})
	if err != nil {
		return err
	}
	if invalidToken {
		return fail(re, 401, refreshInvalid, "刷新凭证已失效")
	}
	return re.JSON(200, map[string]bool{"ok": true})
}

func (s *Service) refreshRoute(re *core.RequestEvent) error {
	keyID, err := s.verifySignature(re, 0)
	if err != nil {
		return s.signatureFailure(re, err)
	}
	var req refreshRequest
	if read(re, &req) != nil || req.Token == "" {
		return fail(re, 400, "INVALID_INPUT", "刷新请求无效")
	}
	out, code, err := s.refresh(re.App, keyID, req.Token)
	if err != nil {
		return err
	}
	if code != "" {
		return fail(re, 401, code, "刷新凭证已失效")
	}
	return re.JSON(200, out)
}
func mask(target string) string {
	if i := strings.Index(target, "@"); i >= 0 {
		return target[:min(i, 1)] + "***" + target[i:]
	}
	if len(target) > 4 {
		return "***" + target[len(target)-4:]
	}
	return "***"
}
func (s *Service) audit(app core.App, event, result, actor, user, target string) {
	_, _ = app.DB().NewQuery(`INSERT INTO _auth_audit(id,event,result,actor_type,user_id,masked_target,created_at) VALUES({:id},{:event},{:result},{:actor},{:user},{:target},{:now})`).Bind(dbx.Params{"id": random(18), "event": event, "result": result, "actor": actor, "user": user, "target": target, "now": time.Now().Unix()}).Execute()
}

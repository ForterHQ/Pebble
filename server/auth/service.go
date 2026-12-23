package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pebble/pebble/tools/hook"
	"github.com/pocketbase/dbx"
	"pebble/server/auth/credentials"
	"pebble/server/auth/oauth"
	"pebble/server/auth/signature"
	"pebble/server/modules"
	"pebble/server/modules/outbox"
)

type Service struct {
	App                 core.App
	Mode                string
	Extensions          *modules.Platform
	QueueUserRegistered func(core.App, modules.Event) error
	Keys                credentials.KeyRing
	proofKey            []byte
	oauthVerifier       oauth.Adapter
	dummyHash           string
	mu                  sync.Mutex
	events              userEventSubscribers
}

func Install(app core.App, mode string) (*Service, error) {
	return InstallWithExtensions(app, mode, nil)
}

func InstallWithExtensions(app core.App, mode string, registry *modules.Platform) (*Service, error) {
	s := &Service{App: app, Mode: mode, Extensions: registry, oauthVerifier: oauth.OIDC{}}
	userChanged := func(e *core.RecordEvent) error {
		s.events.notify(e.Record.Id)
		return e.Next()
	}
	app.OnRecordAfterUpdateSuccess("users").BindFunc(userChanged)
	app.OnRecordAfterDeleteSuccess("users").BindFunc(userChanged)
	app.OnRecordDeleteRequest("users").BindFunc(func(e *core.RecordRequestEvent) error {
		return e.ForbiddenError("请在「认证服务 → 认证用户」中删除账号", nil)
	})
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if err := s.init(e.App); err != nil {
			return err
		}
		e.App.Cron().Add("auth-private-cleanup", "*/10 * * * *", func() { s.cleanup(e.App) })
		if s.Extensions != nil {
			e.App.Cron().Add("pebble-business-event-outbox", "* * * * *", func() {
				if err := outbox.Drain(e.App, s.Extensions, 100); err != nil {
					e.App.Logger().Error("Pebble business event delivery failed", "error", err)
				}
			})
		}
		return nil
	})
	app.OnMailerRecordAuthAlertSend().BindFunc(func(e *core.MailerRecordEvent) error {
		row, err := s.messageTemplate(e.App, "login_notice", "", "email")
		if err != nil {
			return err
		}
		info, _ := e.Meta["info"].(string)
		values := map[string]string{"PRODUCT_NAME": productName(e.App, row.Locale), "ALERT_INFO": html.UnescapeString(info)}
		subject, err := render(row.Subject, values)
		if err != nil {
			return err
		}
		body, err := render(row.Body, values)
		if err != nil {
			return err
		}
		e.Message.Subject, e.Message.Text = subject, body
		e.Message.HTML = "<p>" + strings.ReplaceAll(html.EscapeString(body), "\n", "<br>") + "</p>"
		return e.Next()
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error { s.bind(e); return e.Next() })
	return s, nil
}
func random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
func hash(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }
func derive(key []byte, label string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(label))
	return h.Sum(nil)
}
func read(e *core.RequestEvent, v any) error {
	return readJSON(e, v, 65536)
}

func readJSON(e *core.RequestEvent, v any, limit int64) error {
	b, err := io.ReadAll(io.LimitReader(e.Request.Body, limit+1))
	if err != nil || int64(len(b)) > limit {
		return errors.New("请求过大")
	}
	e.Request.Body = io.NopCloser(strings.NewReader(string(b)))
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	if err = d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("请求格式无效")
	}
	return nil
}
func fail(e *core.RequestEvent, status int, code, message string) error {
	return e.JSON(status, map[string]any{"code": code, "message": message})
}
func secure(e *core.RequestEvent) { e.Response.Header().Set("Cache-Control", "no-store") }
func (s *Service) verifySignature(e *core.RequestEvent, maxBody int64) (string, error) {
	policy, err := s.policy(e.App)
	if err != nil {
		return "", err
	}
	var keyID string
	store := signature.PersistentStore{App: e.App, ResolveKey: func(id string) ([]byte, error) {
		keyID = id
		return s.signingKey(e.App, id)
	}}
	v := signature.Verifier{Store: store, Window: seconds(policy.Window), MaxBody: maxBody}
	err = v.Verify(e.Request)
	return keyID, err
}

func (s *Service) signatureFailure(e *core.RequestEvent, err error) error {
	switch {
	case errors.Is(err, signature.ErrBodyTooLarge):
		return fail(e, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "请求超出大小限制")
	case errors.Is(err, sql.ErrNoRows):
		return fail(e, http.StatusUnauthorized, sessionNotFound, "登录会话不存在")
	case errors.Is(err, signature.ErrInvalid):
		s.audit(e.App, "signature.rejected", "invalid", "system", "", "")
		return fail(e, http.StatusUnauthorized, "INVALID_SIGNATURE", "请求签名无效或已被使用")
	default:
		return err
	}
}

func (s *Service) Middleware(activity bool) *hook.Handler[*core.RequestEvent] {
	return s.MiddlewareWithBodyLimit(activity, 2<<20)
}

func (s *Service) MiddlewareWithBodyLimit(activity bool, maxBody int64) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{Func: func(e *core.RequestEvent) error {
		secure(e)
		keyID, err := s.verifySignature(e, maxBody)
		if err != nil {
			return s.signatureFailure(e, err)
		}
		bearer := strings.TrimPrefix(e.Request.Header.Get("Authorization"), "Bearer ")
		session, user, _, code, err := s.authenticate(e.App, bearer, keyID)
		if err != nil {
			return err
		}
		if code != "" {
			return fail(e, 401, code, "用户凭证已过期或已撤销")
		}
		e.Auth = user
		e.Set("authSession", session)
		err = e.Next()
		if err == nil && activity && e.Status() < 400 {
			_ = s.touch(e.App, session, e.RemoteIP())
		}
		return err
	}}
}

func (s *Service) cleanup(app core.App) {
	now := time.Now().Unix()
	statements := []string{
		`DELETE FROM _auth_attempt_limits WHERE locked_until < {:now} AND window_start < {:past}`,
		`DELETE FROM _auth_nonces WHERE expires_at < {:now}`,
		`DELETE FROM _auth_access_tokens WHERE expires_at < {:now}`,
		`DELETE FROM _auth_refresh_tokens WHERE session_id IN (SELECT id FROM _auth_sessions WHERE revoked_at < {:past})`,
		`DELETE FROM _auth_challenges WHERE expires_at < {:past}`,
		`DELETE FROM _auth_audit WHERE created_at < {:retention}`,
	}
	for _, q := range statements {
		_, _ = app.DB().NewQuery(q).Bind(dbx.Params{"now": now, "past": now - 86400, "retention": now - 90*86400}).Execute()
	}
}

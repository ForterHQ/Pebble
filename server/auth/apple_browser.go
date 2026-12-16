package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

type browserApple struct{ clientID, secret, redirect, appRedirect, callbackPath string }

const appleCallbackPath = "/api/auth/v1/oauth/apple/callback"

func AppleBrowserCallbackPath(environment string) string {
	if environment == "production" {
		return appleCallbackPath + "/production"
	}
	return appleCallbackPath
}

func (s *Service) appleBrowserConfig() browserApple {
	value := func(name string) string {
		full := "PEBBLE_APPLE_ANDROID_" + name
		if scoped := os.Getenv(full + "_" + strings.ToUpper(s.Mode)); scoped != "" {
			return scoped
		}
		return os.Getenv(full)
	}
	callback := value("APP_REDIRECT")
	if callback == "" {
		callback = "com.pebble.demo://oauth/apple"
	}
	return browserApple{
		clientID:     value("CLIENT_ID"),
		secret:       value("CLIENT_SECRET"),
		redirect:     value("REDIRECT_URI"),
		appRedirect:  callback,
		callbackPath: AppleBrowserCallbackPath(s.Mode),
	}
}

var appScheme = regexp.MustCompile(`^[a-z][a-z0-9+.-]*\.[a-z0-9+.-]+$`)

func (c browserApple) ready() bool {
	web, webErr := url.Parse(c.redirect)
	app, appErr := url.Parse(c.appRedirect)
	return c.clientID != "" && c.secret != "" && webErr == nil &&
		web.Scheme == "https" && web.Host != "" && web.Path == c.callbackPath &&
		web.User == nil && web.RawQuery == "" && web.Fragment == "" && appErr == nil &&
		appScheme.MatchString(app.Scheme) && app.Host != "" && app.User == nil && app.RawQuery == "" && app.Fragment == ""
}

func validBrowserProof(proof string) bool {
	b, err := base64.RawURLEncoding.Strict().DecodeString(proof)
	return err == nil && len(b) == 32
}

// Apple sends the authorization code to the HTTPS endpoint. Keep it in the
// encrypted, single-use challenge. The deep link carries only the public state.
func (s *Service) appleBrowserCallback(re *core.RequestEvent) error {
	c := s.appleBrowserConfig()
	if !c.ready() {
		return fail(re, 404, "METHOD_UNAVAILABLE", "Apple 登录尚未配置 Android 服务")
	}
	re.Request.Body = http.MaxBytesReader(re.Response, re.Request.Body, 64<<10)
	if err := re.Request.ParseForm(); err != nil {
		return fail(re, 400, "INVALID_INPUT", "第三方授权无效")
	}
	state := re.Request.PostForm.Get("state")
	code := re.Request.PostForm.Get("code")
	cancelled := re.Request.PostForm.Get("error") == "user_cancelled_authorize"
	if !validBrowserProof(state) || (!cancelled && (code == "" || len(code) > 8192)) {
		return fail(re, 400, "INVALID_INPUT", "第三方授权无效")
	}
	params := dbx.Params{"proof": hash(state), "now": time.Now().Unix()}
	err := re.App.RunInTransaction(func(tx core.App) error {
		var row struct {
			ID        string `db:"id"`
			Encrypted []byte `db:"context_encrypted"`
		}
		if err := tx.DB().NewQuery(`SELECT id, context_encrypted FROM _auth_challenges
			WHERE purpose='oauth' AND provider_key='apple' AND proof_hash={:proof} AND used_at IS NULL AND expires_at>{:now}`).Bind(params).One(&row); err != nil {
			return err
		}
		raw, err := s.Keys.Decrypt(row.Encrypted, []byte("oauth:"+row.ID))
		if err != nil {
			return err
		}
		var oauth oauthContext
		if err := json.Unmarshal(raw, &oauth); err != nil {
			return err
		}
		if oauth.State != state || oauth.BrowserProof == "" || oauth.BrowserCode != "" || oauth.BrowserClientID != c.clientID {
			return errors.New("invalid browser challenge")
		}
		if cancelled {
			return nil
		}
		oauth.BrowserCode = code
		raw, err = json.Marshal(oauth)
		if err != nil {
			return err
		}
		encrypted, err := s.Keys.Encrypt(raw, []byte("oauth:"+row.ID))
		if err != nil {
			return err
		}
		_, err = tx.DB().NewQuery(`UPDATE _auth_challenges SET context_encrypted={:context} WHERE id={:id}`).
			Bind(dbx.Params{"id": row.ID, "context": encrypted}).Execute()
		return err
	})
	if err != nil {
		return fail(re, 400, "OAUTH_FAILED", "第三方授权流程无效或已过期")
	}
	app, _ := url.Parse(c.appRedirect)
	query := url.Values{"state": {state}}
	if cancelled {
		query.Set("error", "cancelled")
	}
	app.RawQuery = query.Encode()
	re.Response.Header().Set("Cache-Control", "no-store")
	re.Response.Header().Set("Referrer-Policy", "no-referrer")
	re.Response.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	return re.HTML(200, `<!doctype html><html lang="zh"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Apple 登录</title><a href="`+html.EscapeString(app.String())+`">返回应用</a></html>`)
}

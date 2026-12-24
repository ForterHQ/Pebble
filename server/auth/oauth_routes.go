package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
	provideroauth "pebble/server/auth/oauth"
)

type oauthContext struct {
	Provider, Nonce, State, Verifier, UserID, SessionID, Purpose string
	BrowserProof, BrowserCode, BrowserClientID                   string
}

func (s *Service) prepareOAuth(re *core.RequestEvent) error {
	var req struct {
		Provider     string `json:"provider"`
		Platform     string `json:"platform"`
		BrowserProof string `json:"code_challenge"`
	}
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "第三方登录请求无效")
	}
	if req.Provider != "apple" && req.Provider != "google" && req.Provider != "wechat" {
		return fail(re, 400, "INVALID_INPUT", "不支持的第三方")
	}
	if !s.limit(re.RemoteIP(), "oauth", 30, time.Minute) {
		return fail(re, 429, "RATE_LIMITED", "请求过于频繁")
	}
	p, err := s.provider(re.App, req.Provider)
	if err != nil || !p.Enabled || (!p.Ready && req.Platform == "") {
		return fail(re, 400, "METHOD_UNAVAILABLE", "登录方式未启用或未配置")
	}
	c := oauthContext{Provider: req.Provider, Nonce: random(32), State: random(32), Verifier: random(48), Purpose: "login"}
	browser := s.appleBrowserConfig()
	if req.Platform != "" {
		if req.Provider != "apple" || req.Platform != "android" || !validBrowserProof(req.BrowserProof) {
			return fail(re, 400, "INVALID_INPUT", "第三方登录请求无效")
		}
		if !browser.ready() {
			return fail(re, 400, "METHOD_UNAVAILABLE", "Apple 登录尚未配置 Android 服务")
		}
		c.BrowserProof, c.BrowserClientID = req.BrowserProof, browser.clientID
	}

	if re.Auth != nil {
		row := re.Get("authSession").(Session)
		if re.Auth.GetString("account_type") != "anonymous" && !s.recent(re.App, row) {
			return fail(re, 403, "REVERIFY_REQUIRED", "绑定前请重新验证")
		}
		c.UserID = re.Auth.Id
		c.SessionID = row.ID
		c.Purpose = "bind"
	}
	id := random(24)
	raw, _ := json.Marshal(c)
	encrypted, err := s.Keys.Encrypt(raw, []byte("oauth:"+id))
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	_, err = re.App.DB().NewQuery(`INSERT INTO _auth_challenges(id,purpose,channel,provider_key,user_id,session_id,proof_hash,context_encrypted,policy_version,created_at,expires_at) VALUES({:id},'oauth','oauth',{:p},{:u},{:s},{:proof},{:context},1,{:now},{:expires})`).Bind(dbx.Params{"id": id, "p": req.Provider, "u": c.UserID, "s": c.SessionID, "proof": hash(c.State), "context": encrypted, "now": now, "expires": now + 300}).Execute()
	if err != nil {
		return err
	}
	authURL := ""
	clientID, redirect := p.String("client_id"), p.String("redirect_uri")
	if c.BrowserProof != "" {
		clientID, redirect = browser.clientID, browser.redirect
		q := url.Values{"client_id": {clientID}, "redirect_uri": {redirect}, "response_type": {"code"}, "response_mode": {"form_post"}, "state": {c.State}, "nonce": {c.Nonce}}
		authURL = "https://appleid.apple.com/auth/authorize?" + q.Encode()
	}
	if req.Provider == "google" {
		challenge := sha256.Sum256([]byte(c.Verifier))
		q := url.Values{"client_id": {p.String("client_id")}, "redirect_uri": {p.String("redirect_uri")}, "response_type": {"code"}, "scope": {"openid email profile"}, "state": {c.State}, "nonce": {c.Nonce}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"}}
		authURL = "https://accounts.google.com/o/oauth2/v2/auth?" + q.Encode()
	}
	return re.JSON(200, map[string]any{"challenge_id": id, "provider": req.Provider, "nonce": c.Nonce, "state": c.State, "authorization_url": authURL, "client_id": clientID, "redirect_uri": redirect, "expires_at": now + 300})
}
func (s *Service) completeOAuth(re *core.RequestEvent) error {
	var req struct {
		Challenge       string `json:"challenge_id"`
		State           string `json:"state"`
		Code            string `json:"code"`
		BrowserVerifier string `json:"code_verifier"`
		DeviceInfo
	}
	if read(re, &req) != nil || (req.Code == "" && req.BrowserVerifier == "") {
		return fail(re, 400, "INVALID_INPUT", "第三方授权无效")
	}
	if !s.limit(re.RemoteIP(), "oauth-complete", 30, time.Minute) {
		return fail(re, 429, "RATE_LIMITED", "请求过于频繁")
	}
	var c oauthContext
	err := re.App.RunInTransaction(func(tx core.App) error {
		var row struct {
			Encrypted []byte `db:"context_encrypted"`
			Hash      []byte `db:"proof_hash"`
			Expires   int64  `db:"expires_at"`
			Used      *int64 `db:"used_at"`
		}
		err := tx.DB().NewQuery(`SELECT context_encrypted,proof_hash,expires_at,used_at FROM _auth_challenges WHERE id={:id} AND purpose='oauth'`).Bind(dbx.Params{"id": req.Challenge}).One(&row)
		if err != nil {
			return err
		}
		if row.Used != nil || row.Expires <= time.Now().Unix() || subtle.ConstantTimeCompare(row.Hash, hash(req.State)) != 1 {
			return errors.New("invalid oauth challenge")
		}
		b, err := s.Keys.Decrypt(row.Encrypted, []byte("oauth:"+req.Challenge))
		if err != nil {
			return err
		}
		if err = json.Unmarshal(b, &c); err != nil {
			return err
		}
		if c.BrowserProof != "" {
			derived := sha256.Sum256([]byte(req.BrowserVerifier))
			if req.Code != "" || c.BrowserCode == "" || len(req.BrowserVerifier) != 43 ||
				subtle.ConstantTimeCompare([]byte(c.BrowserProof), []byte(base64.RawURLEncoding.EncodeToString(derived[:]))) != 1 {
				return errors.New("invalid browser authorization proof")
			}
			req.Code = c.BrowserCode
		} else if req.Code == "" || req.BrowserVerifier != "" {
			return errors.New("unexpected browser authorization proof")
		}
		if c.Purpose == "bind" {
			if re.Auth == nil {
				return errors.New("binding requires signed session")
			}
			session := re.Get("authSession").(Session)
			if re.Auth.Id != c.UserID || session.ID != c.SessionID {
				return errors.New("different binding actor")
			}
		} else if re.Auth != nil {
			return errors.New("unexpected account context")
		}
		_, err = tx.DB().NewQuery(`UPDATE _auth_challenges SET used_at={:now} WHERE id={:id} AND used_at IS NULL`).Bind(dbx.Params{"now": time.Now().Unix(), "id": req.Challenge}).Execute()
		return err
	})
	if err != nil {
		return fail(re, 400, "OAUTH_FAILED", "第三方授权流程无效或已过期")
	}
	p, err := s.provider(re.App, c.Provider)
	if err != nil || !p.Enabled || (!p.Ready && c.BrowserProof == "") {
		return fail(re, 400, "METHOD_UNAVAILABLE", "第三方登录已关闭")
	}
	config := provideroauth.Config{Provider: c.Provider, ClientID: p.String("client_id"), Redirect: p.String("redirect_uri")}
	if c.BrowserProof != "" {
		browser := s.appleBrowserConfig()
		if !browser.ready() || browser.clientID != c.BrowserClientID {
			return fail(re, 400, "METHOD_UNAVAILABLE", "Apple 登录尚未配置 Android 服务")
		}
		config.ClientID, config.Secret, config.Redirect = browser.clientID, browser.secret, browser.redirect
	} else {
		config.Secret, err = s.secret(p)
		if err != nil {
			return err
		}
	}
	identity, err := s.oauthVerifier.Verify(re.Request.Context(), config, provideroauth.Grant{Code: req.Code, Verifier: c.Verifier, Nonce: c.Nonce})
	if err != nil {
		s.audit(re.App, "login.oauth", "failed", "system", "", "")
		return fail(re, 400, "OAUTH_FAILED", "第三方授权验证失败，请重新授权")
	}
	var out Credentials
	err = re.App.RunInTransaction(func(tx core.App) error {
		current, err := s.provider(tx, c.Provider)
		if err != nil || !current.Enabled {
			return errors.New("第三方登录已关闭")
		}
		if c.BrowserProof != "" {
			browser := s.appleBrowserConfig()
			if !browser.ready() || browser.clientID != config.ClientID {
				return errors.New("Apple 网页配置已变化")
			}
		} else if !current.Ready || current.String("client_id") != config.ClientID {
			return errors.New("第三方登录配置已变化")
		}
		namespaceID := current.String("client_id")
		if namespaceID == "" {
			namespaceID = config.ClientID
		}
		namespace := c.Provider + ":" + namespaceID
		var u *core.Record
		var i Identity
		if c.Purpose == "bind" {
			u, err = tx.FindRecordById("users", c.UserID)
			if err != nil || u.GetString("status") != "active" {
				return errors.New("账号不可用")
			}
			if u.GetString("account_type") != "anonymous" && !s.recent(tx, re.Get("authSession").(Session)) {
				return errors.New("需要重新验证")
			}
			i, err = addIdentity(tx, u.Id, c.Provider, namespace, identity.Subject)
			if err != nil {
				return err
			}
			if err = s.promoteUser(tx, u); err != nil {
				return err
			}
			if err = s.revoke(tx, u.Id, ""); err != nil {
				return err
			}
		} else {
			u, i, err = s.accountForVerifiedIdentity(tx, c.Provider, namespace, identity.Subject, identity.Name)
			if err != nil {
				return err
			}
		}
		if identity.RevocationToken != "" {
			token := identity.RevocationToken
			if c.BrowserProof != "" {
				token = "apple-web:" + config.ClientID + "\n" + token
			}
			b, err := s.Keys.Encrypt([]byte(token), []byte("identity:"+i.ID))
			if err != nil {
				return err
			}
			if _, err = tx.DB().NewQuery(`UPDATE _auth_identities SET revocation_credential_encrypted={:b} WHERE id={:id}`).Bind(dbx.Params{"b": b, "id": i.ID}).Execute(); err != nil {
				return err
			}
		}
		issue := s.login
		if c.Purpose == "bind" {
			issue = s.issue
		}
		out, err = issue(tx, u, i.ID, req.DeviceInfo, re.RemoteIP(), re.Request.UserAgent())
		if c.Purpose == "bind" {
			out.LinkedIdentity = &i
		}
		return err
	})
	if err != nil {
		return fail(re, 400, "OAUTH_FAILED", "身份已被绑定或当前账号不允许此操作")
	}
	event := "login.oauth"
	if c.Purpose == "bind" {
		event = "identity.bind.oauth"
	}
	s.audit(re.App, event, "ok", "user", out.Record.ID, "")
	return re.JSON(200, out)
}
func (s *Service) revokeExternal(app core.App, i Identity) error {
	if i.Provider != "apple" {
		return nil
	}
	var encrypted []byte
	if err := app.DB().NewQuery(`SELECT revocation_credential_encrypted FROM _auth_identities WHERE id={:id}`).Bind(dbx.Params{"id": i.ID}).Row(&encrypted); err != nil {
		return err
	}
	if len(encrypted) == 0 {
		return nil
	}
	token, err := s.Keys.Decrypt(encrypted, []byte("identity:"+i.ID))
	if err != nil {
		return err
	}
	if strings.HasPrefix(string(token), "apple-web:") {
		clientID, credential, ok := strings.Cut(strings.TrimPrefix(string(token), "apple-web:"), "\n")
		browser := s.appleBrowserConfig()
		if !ok || !browser.ready() || browser.clientID != clientID {
			return errors.New("Apple browser credential configuration unavailable")
		}
		return (provideroauth.OIDC{}).RevokeApple(context.Background(), provideroauth.Config{
			Provider: "apple", ClientID: browser.clientID, Secret: browser.secret,
		}, credential)
	}
	p, err := s.provider(app, "apple")
	if err != nil {
		return err
	}
	secret, err := s.secret(p)
	if err != nil {
		return err
	}
	return (provideroauth.OIDC{}).RevokeApple(context.Background(), provideroauth.Config{Provider: "apple", ClientID: p.String("client_id"), Secret: secret}, string(token))
}

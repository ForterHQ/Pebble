package auth

import (
	"errors"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

func (s *Service) actorChallenge(app core.App, id string, row Session) bool {
	var count int
	err := app.DB().NewQuery(`SELECT count(*) FROM _auth_challenges WHERE id={:id} AND user_id={:u} AND session_id={:s} AND used_at IS NULL`).Bind(dbx.Params{"id": id, "u": row.UserID, "s": row.ID}).Row(&count)
	return err == nil && count == 1
}
func (s *Service) recent(app core.App, row Session) bool {
	var n int
	err := app.DB().NewQuery(`SELECT count(*) FROM _auth_challenges WHERE user_id={:u} AND session_id={:s} AND purpose='reverify' AND used_at>{:since}`).Bind(dbx.Params{"u": row.UserID, "s": row.ID, "since": time.Now().Unix() - 300}).Row(&n)
	return err == nil && n > 0
}
func (s *Service) reverify(re *core.RequestEvent) error {
	var req struct {
		Password  string `json:"password"`
		Challenge string `json:"challenge_id"`
		Channel   string `json:"channel"`
		Target    string `json:"target"`
		Code      string `json:"code"`
	}
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "重新验证请求无效")
	}
	row := re.Get("authSession").(Session)
	if !s.limit(row.ID, "reverify", 10, time.Minute) {
		return fail(re, 429, "RATE_LIMITED", "请稍后重试")
	}
	if req.Password != "" {
		if !s.verifyPassword(re.App, re.Auth.Id, req.Password) {
			return fail(re, 401, "VERIFICATION_FAILED", "密码无效")
		}
		now := time.Now().Unix()
		_, err := re.App.DB().NewQuery(`INSERT INTO _auth_challenges(id,purpose,channel,user_id,session_id,proof_hash,policy_version,created_at,expires_at,used_at) VALUES({:id},'reverify','password',{:u},{:s},{:proof},1,{:now},{:expires},{:now})`).Bind(dbx.Params{"id": random(24), "u": re.Auth.Id, "s": row.ID, "proof": hash(random(32)), "now": now, "expires": now + 300}).Execute()
		if err != nil {
			return err
		}
	} else {
		target, err := normalize(req.Channel, req.Target)
		if err != nil {
			return fail(re, 400, "INVALID_INPUT", err.Error())
		}
		i, err := findIdentity(re.App, req.Channel, target)
		if err != nil || i.UserID != re.Auth.Id || i.Disabled != nil || !s.actorChallenge(re.App, req.Challenge, row) {
			return fail(re, 400, "VERIFICATION_FAILED", "身份或验证码无效")
		}
		p, err := s.policy(re.App)
		if err != nil {
			return err
		}
		err = s.consumeProof(re.App, req.Challenge, "reverify", req.Channel, target, req.Code, p.CodeAttempts, func(core.App) error { return nil })
		if err != nil {
			return fail(re, 400, "VERIFICATION_FAILED", "验证码无效")
		}
	}
	return re.JSON(200, map[string]int64{"valid_until": time.Now().Unix() + 300})
}
func (s *Service) bindIdentity(re *core.RequestEvent) error {
	var req verifyRequest
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "绑定请求无效")
	}
	row := re.Get("authSession").(Session)
	if re.Auth.GetString("account_type") != "anonymous" && !s.recent(re.App, row) {
		return fail(re, 403, "REVERIFY_REQUIRED", "请先验证当前账号")
	}
	target, err := normalize(req.Channel, req.Target)
	if err != nil {
		return fail(re, 400, "INVALID_INPUT", err.Error())
	}
	if !s.actorChallenge(re.App, req.ChallengeID, row) {
		return fail(re, 400, "VERIFICATION_FAILED", "绑定挑战不属于当前会话")
	}
	var encoded string
	if req.Password != "" {
		encoded, err = s.passwordHash(re.App, req.Password)
		if err != nil {
			return fail(re, 400, "WEAK_PASSWORD", err.Error())
		}
	}
	p, err := s.policy(re.App)
	if err != nil {
		return err
	}
	var out Credentials
	err = s.consumeProof(re.App, req.ChallengeID, "bind", req.Channel, target, req.Code, p.CodeAttempts, func(tx core.App) error {
		provider, err := s.provider(tx, req.Channel)
		if err != nil || !provider.Enabled || !provider.Ready {
			return errors.New("渠道未启用")
		}
		// For now replacing a bound contact requires explicit unlink after proving
		// another available login method. Never silently transfers another identity.
		i, err := addIdentity(tx, re.Auth.Id, req.Channel, req.Channel, target)
		if err != nil {
			return err
		}
		u, err := tx.FindRecordById("users", re.Auth.Id)
		if err != nil {
			return err
		}
		if err = s.promoteUser(tx, u); err != nil {
			return err
		}
		if encoded != "" {
			if err = setPassword(tx, u.Id, encoded); err != nil {
				return err
			}
		}
		if err = s.revoke(tx, u.Id, ""); err != nil {
			return err
		}
		out, err = s.issueForDevice(tx, u, i.ID, row.DeviceID)
		return err
	})
	if err != nil {
		return fail(re, 400, "BIND_FAILED", "验证码无效或该身份已绑定")
	}
	s.notifySecurity(re.App, re.Auth.Id)
	return re.JSON(200, out)
}
func (s *Service) resetPassword(re *core.RequestEvent) error {
	var req verifyRequest
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "重置请求无效")
	}
	if !s.limit(re.RemoteIP(), "reset", 20, time.Minute) {
		return fail(re, 429, "RATE_LIMITED", "请稍后重试")
	}
	target, err := normalize(req.Channel, req.Target)
	if err != nil {
		return fail(re, 400, "INVALID_INPUT", err.Error())
	}
	encoded, err := s.passwordHash(re.App, req.Password)
	if err != nil {
		return fail(re, 400, "WEAK_PASSWORD", err.Error())
	}
	p, err := s.policy(re.App)
	if err != nil {
		return err
	}
	var user string
	err = s.consumeProof(re.App, req.ChallengeID, "reset", req.Channel, target, req.Code, p.CodeAttempts, func(tx core.App) error {
		provider, err := s.provider(tx, req.Channel)
		if err != nil || !provider.Enabled {
			return errors.New("渠道已关闭")
		}
		i, err := findIdentity(tx, req.Channel, target)
		if err != nil || i.Disabled != nil || i.Verified == nil {
			return errors.New("身份无效")
		}
		user = i.UserID
		if err = setPassword(tx, user, encoded); err != nil {
			return err
		}
		return s.revoke(tx, user, "")
	})
	if err != nil {
		return fail(re, 400, "VERIFICATION_FAILED", "重置失败，请检查验证码及账号")
	}
	s.notifySecurity(re.App, user)
	return re.JSON(200, map[string]bool{"ok": true})
}
func (s *Service) changePassword(re *core.RequestEvent) error {
	var req struct {
		Password string `json:"password"`
	}
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "密码请求无效")
	}
	row := re.Get("authSession").(Session)
	if !s.recent(re.App, row) {
		return fail(re, 403, "REVERIFY_REQUIRED", "请先验证已有身份或密码")
	}
	encoded, err := s.passwordHash(re.App, req.Password)
	if err != nil {
		return fail(re, 400, "WEAK_PASSWORD", err.Error())
	}
	var out Credentials
	err = re.App.RunInTransaction(func(tx core.App) error {
		if err := setPassword(tx, re.Auth.Id, encoded); err != nil {
			return err
		}
		if err := s.revoke(tx, re.Auth.Id, ""); err != nil {
			return err
		}
		var err error
		out, err = s.issueForDevice(tx, re.Auth, "", row.DeviceID)
		return err
	})
	if err != nil {
		return err
	}
	s.notifySecurity(re.App, re.Auth.Id)
	return re.JSON(200, out)
}
func (s *Service) unbindIdentity(re *core.RequestEvent) error {
	var req struct {
		ID string `json:"identity_id"`
	}
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "解绑请求无效")
	}
	row := re.Get("authSession").(Session)
	if !s.recent(re.App, row) {
		return fail(re, 403, "REVERIFY_REQUIRED", "请先重新验证")
	}
	err := re.App.RunInTransaction(func(tx core.App) error {
		identities := []Identity{}
		if err := tx.DB().NewQuery(`SELECT id,user_id,provider,namespace,subject_normalized,disabled_at FROM _auth_identities WHERE user_id={:u} AND disabled_at IS NULL`).Bind(dbx.Params{"u": re.Auth.Id}).All(&identities); err != nil {
			return err
		}
		var selected *Identity
		available := false
		for _, i := range identities {
			if i.ID == req.ID {
				copy := i
				selected = &copy
				continue
			}
			p, err := s.provider(tx, i.Provider)
			if err != nil {
				return err
			}
			if p.Enabled && s.providerConfigured(tx, p) && (i.Provider != "email" && i.Provider != "phone" || p.Bool("code") || p.Bool("password") && hasPassword(tx, re.Auth.Id)) {
				available = true
			}
		}
		if selected == nil || !available {
			return errors.New("必须保留至少一种启用且可用的登录方式")
		}
		if err := s.revokeExternal(tx, *selected); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`DELETE FROM _auth_identities WHERE id={:id} AND user_id={:u}`).Bind(dbx.Params{"id": req.ID, "u": re.Auth.Id}).Execute(); err != nil {
			return err
		}
		return s.revoke(tx, re.Auth.Id, "")
	})
	if err != nil {
		return fail(re, 400, "UNBIND_FAILED", err.Error())
	}
	s.notifySecurity(re.App, re.Auth.Id)
	return re.JSON(200, map[string]bool{"ok": true})
}
func hasPassword(app core.App, user string) bool {
	var n int
	err := app.DB().NewQuery(`SELECT count(*) FROM _auth_passwords WHERE user_id={:u}`).Bind(dbx.Params{"u": user}).Row(&n)
	return err == nil && n == 1
}
func (s *Service) revokeAllDeviceSessions(re *core.RequestEvent) error {
	var req struct {
		DeviceID string `json:"device_id"`
	}
	if read(re, &req) != nil || req.DeviceID == "" {
		return fail(re, 400, "INVALID_INPUT", "设备信息无效")
	}
	_, err := re.App.DB().NewQuery(`UPDATE _auth_sessions SET revoked_at={:now} WHERE device_id={:device} AND user_id={:user} AND revoked_at IS NULL`).Bind(dbx.Params{"now": time.Now().Unix(), "device": req.DeviceID, "user": re.Auth.Id}).Execute()
	if err != nil {
		return err
	}
	return re.JSON(200, map[string]bool{"ok": true})
}

func (s *Service) revokeDevice(re *core.RequestEvent) error {
	var req struct {
		ID string `json:"session_id"`
	}
	if read(re, &req) != nil {
		return fail(re, 400, "INVALID_INPUT", "会话请求无效")
	}
	_, err := re.App.DB().NewQuery(`UPDATE _auth_sessions SET revoked_at={:now} WHERE id={:id} AND user_id={:u}`).Bind(dbx.Params{"now": time.Now().Unix(), "id": req.ID, "u": re.Auth.Id}).Execute()
	if err != nil {
		return err
	}
	return re.JSON(200, map[string]bool{"ok": true})
}

package auth

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

type Session struct {
	ID        string `db:"id" json:"id"`
	UserID    string `db:"user_id" json:"user_id"`
	KeyID     string `db:"keyid" json:"key_id"`
	Key       []byte `db:"signing_key_encrypted" json:"-"`
	Created   int64  `db:"created_at" json:"created_at"`
	Seen      int64  `db:"last_seen_at" json:"last_seen_at"`
	Refreshed int64  `db:"refreshed_at" json:"refreshed_at"`
	Revoked   *int64 `db:"revoked_at" json:"revoked_at"`
	DeviceID  string `db:"device_id" json:"device_id"`
}
type User struct {
	Email        string         `json:"email,omitempty"`
	Phone        string         `json:"phone,omitempty"`
	ID           string         `json:"id"`
	CollectionID string         `json:"collectionId"`
	Name         string         `json:"name"`
	Avatar       string         `json:"avatar,omitempty"`
	AvatarURL    string         `json:"avatar_url,omitempty"`
	AccountType  string         `json:"account_type"`
	Status       string         `json:"status"`
	Updated      string         `json:"updated"`
	Extra        map[string]any `json:"extra"`
}

func isCredentialField(field core.Field) bool {
	switch strings.ToLower(field.GetName()) {
	case "password", "passwordconfirm", "password_confirm":
		return true
	}
	return field.Type() == core.FieldTypePassword
}

func UserFromRecord(r *core.Record) User {
	extra := map[string]any{}
	for _, field := range r.Collection().Fields {
		if field.GetSystem() || field.GetHidden() || isCredentialField(field) || field.GetName() == "id" {
			continue
		}
		extra[field.GetName()] = r.Get(field.GetName())
	}
	return User{ID: r.Id, CollectionID: r.Collection().Id, Name: r.GetString("name"), Avatar: r.GetString("avatar"), AccountType: r.GetString("account_type"), Status: r.GetString("status"), Updated: r.GetString("updated"), Extra: extra}
}

func (s *Service) userView(app core.App, session Session, record *core.Record) User {
	view := UserFromRecord(record)
	var contacts []Identity
	if err := app.DB().NewQuery(`SELECT provider,subject_normalized FROM _auth_identities WHERE user_id={:user} AND disabled_at IS NULL AND verified_at IS NOT NULL AND provider IN ('email','phone') ORDER BY verified_at,id`).Bind(dbx.Params{"user": record.Id}).All(&contacts); err == nil {
		for _, contact := range contacts {
			switch contact.Provider {
			case "email":
				view.Email = contact.Subject
			case "phone":
				view.Phone = contact.Subject
			}
		}
	}
	view.AvatarURL = s.avatarURL(session, record)
	return view
}

func setUserExtra(r *core.Record, values map[string]any) error {
	for key, value := range values {
		field := r.Collection().Fields.GetByName(key)
		if field == nil {
			return errors.New("扩展字段不存在：" + key)
		}
		if isCredentialField(field) {
			return errors.New("扩展资料不能包含密码字段：" + key)
		}
		if field.GetSystem() || key == "id" {
			return errors.New("不能通过扩展资料修改用户内置字段：" + key)
		}
		if field.GetHidden() {
			return errors.New("隐藏字段不能通过扩展资料修改：" + key)
		}
		r.Set(key, value)
	}
	return nil
}

type Credentials struct {
	LinkedIdentity *Identity `json:"linked_identity,omitempty"`
	Access         string    `json:"access_token"`
	Refresh        string    `json:"refresh_token"`
	SessionID      string    `json:"session_id"`
	KeyID          string    `json:"key_id"`
	SigningKey     string    `json:"signing_key"`
	Expires        int64     `json:"expires_at"`
	Record         User      `json:"record"`
}

func (s *Service) getSession(app core.App, keyid string) (Session, error) {
	var row Session
	err := app.DB().NewQuery(`SELECT id,user_id,keyid,signing_key_encrypted,device_id,created_at,last_seen_at,refreshed_at,revoked_at FROM _auth_sessions WHERE keyid={:k}`).Bind(dbx.Params{"k": keyid}).One(&row)
	return row, err
}

const (
	sessionNotFound     = "SESSION_NOT_FOUND"
	sessionRevoked      = "SESSION_REVOKED"
	accountInactive     = "ACCOUNT_INACTIVE"
	sessionExpired      = "SESSION_EXPIRED"
	sessionInactive     = "SESSION_INACTIVE"
	refreshInvalid      = "REFRESH_INVALID"
	refreshReplay       = "REFRESH_REPLAY"
	refreshReuseSeconds = 10
)

func sessionUser(app core.App, row Session) (*core.Record, string, error) {
	if row.Revoked != nil {
		return nil, sessionRevoked, nil
	}
	u, err := app.FindRecordById("users", row.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, accountInactive, nil
	}
	if err != nil {
		return nil, "", err
	}
	if u.GetString("status") != "active" {
		return nil, accountInactive, nil
	}
	return u, "", nil
}

func (s *Service) signingKey(app core.App, keyid string) ([]byte, error) {
	row, err := s.getSession(app, keyid)
	if err != nil {
		return nil, err
	}
	return s.Keys.Decrypt(row.Key, []byte("session:"+row.ID))
}
func (s *Service) authenticate(app core.App, token, keyid string) (Session, *core.Record, int64, string, error) {
	row, err := s.getSession(app, keyid)
	if errors.Is(err, sql.ErrNoRows) {
		return row, nil, 0, sessionNotFound, nil
	}
	if err != nil {
		return row, nil, 0, "", err
	}
	u, code, err := sessionUser(app, row)
	if err != nil || code != "" {
		return row, nil, 0, code, err
	}
	var access struct {
		Session string `db:"session_id"`
		Expires int64  `db:"expires_at"`
	}
	err = app.DB().NewQuery(`SELECT session_id,expires_at FROM _auth_access_tokens WHERE token_hash={:h}`).Bind(dbx.Params{"h": hash(token)}).One(&access)
	if errors.Is(err, sql.ErrNoRows) {
		return row, nil, 0, "INVALID_TOKEN", nil
	}
	if err != nil {
		return row, nil, 0, "", err
	}
	if access.Session != row.ID {
		return row, nil, 0, "INVALID_TOKEN", nil
	}
	if access.Expires <= time.Now().Unix() {
		return row, nil, 0, "ACCESS_EXPIRED", nil
	}
	return row, u, access.Expires, "", nil
}
func (s *Service) touch(app core.App, row Session, ip string) error {
	now := time.Now().Unix()
	_, err := app.DB().NewQuery(`UPDATE _auth_sessions SET last_seen_at=MAX(last_seen_at,{:now}) WHERE id={:id} AND revoked_at IS NULL`).Bind(dbx.Params{"now": now, "id": row.ID}).Execute()
	if err != nil {
		return err
	}
	_, err = app.DB().NewQuery(`UPDATE _auth_devices SET last_seen_at={:now},last_ip={:ip} WHERE id={:id}`).Bind(dbx.Params{"now": now, "ip": ip, "id": row.DeviceID}).Execute()
	return err
}
func (s *Service) issue(app core.App, u *core.Record, identity string, device DeviceInfo, ip, userAgent string) (Credentials, error) {
	deviceID, err := s.registerDevice(app, u.Id, device, ip, userAgent)
	if err != nil {
		return Credentials{}, err
	}
	return s.issueForDevice(app, u, identity, deviceID)
}

func (s *Service) login(app core.App, u *core.Record, identity string, device DeviceInfo, ip, userAgent string) (Credentials, error) {
	result, err := s.issue(app, u, identity, device, ip, userAgent)
	if err != nil {
		return Credentials{}, err
	}
	// Login metadata is separate from the user's profile modification time.
	_, err = app.DB().NewQuery(`UPDATE users SET last_login_at={:now}, last_login_identity_id={:identity} WHERE id={:id}`).
		Bind(dbx.Params{"now": time.Now().Unix(), "identity": identity, "id": u.Id}).Execute()
	return result, err
}

func (s *Service) issueForDevice(app core.App, u *core.Record, identity, deviceID string) (Credentials, error) {
	p, err := s.policy(app)
	if err != nil {
		return Credentials{}, err
	}
	now := time.Now().Unix()
	row := Session{ID: random(24), UserID: u.Id, KeyID: random(24), Created: now, Seen: now, Refreshed: now, DeviceID: deviceID}
	keyString := random(32)
	key, err := base64.RawURLEncoding.DecodeString(keyString)
	if err != nil {
		return Credentials{}, err
	}
	row.Key, err = s.Keys.Encrypt(key, []byte("session:"+row.ID))
	if err != nil {
		return Credentials{}, err
	}
	// A device has one active session. A new login rotates that device's
	// session while leaving sessions on the user's other devices untouched.
	_, err = app.DB().NewQuery(`UPDATE _auth_sessions SET revoked_at={:now} WHERE user_id={:user} AND device_id={:device} AND revoked_at IS NULL`).Bind(dbx.Params{"now": now, "user": u.Id, "device": deviceID}).Execute()
	if err != nil {
		return Credentials{}, err
	}
	_, err = app.DB().NewQuery(`INSERT INTO _auth_sessions(id,user_id,login_identity_id,device_id,keyid,signing_key_encrypted,created_at,last_seen_at,refreshed_at) VALUES({:id},{:user},{:identity},{:device},{:keyid},{:key},{:now},{:now},{:now})`).Bind(dbx.Params{"id": row.ID, "user": row.UserID, "identity": identity, "device": deviceID, "keyid": row.KeyID, "key": row.Key, "now": now}).Execute()
	if err != nil {
		return Credentials{}, err
	}
	refresh, err := s.newRefreshToken(app, row.ID, now)
	if err != nil {
		return Credentials{}, err
	}
	return s.issueAccess(app, row, u, keyString, refresh, now, p)
}

func (s *Service) newRefreshToken(app core.App, sessionID string, now int64) (string, error) {
	refresh := random(32)
	encrypted, err := s.Keys.Encrypt([]byte(refresh), []byte("refresh:"+sessionID))
	if err != nil {
		return "", err
	}
	_, err = app.DB().NewQuery(`INSERT INTO _auth_refresh_tokens(token_hash,session_id,issued_at,token_encrypted) VALUES({:hash},{:session},{:now},{:token})`).Bind(dbx.Params{"hash": hash(refresh), "session": sessionID, "now": now, "token": encrypted}).Execute()
	return refresh, err
}

func (s *Service) issueAccess(app core.App, row Session, u *core.Record, key, refresh string, now int64, p Policy) (Credentials, error) {
	c := Credentials{Access: random(32), Refresh: refresh, SessionID: row.ID, KeyID: row.KeyID, SigningKey: key, Expires: now + int64(p.Access), Record: s.userView(app, row, u)}
	_, err := app.DB().NewQuery(`INSERT INTO _auth_access_tokens(token_hash,session_id,issued_at,expires_at) VALUES({:hash},{:session},{:now},{:expires})`).Bind(dbx.Params{"hash": hash(c.Access), "session": row.ID, "now": now, "expires": c.Expires}).Execute()
	return c, err
}
func (s *Service) revoke(app core.App, user, except string) error {
	_, err := app.DB().NewQuery(`UPDATE _auth_sessions SET revoked_at={:now} WHERE user_id={:u} AND id!={:except} AND revoked_at IS NULL`).Bind(dbx.Params{"now": time.Now().Unix(), "u": user, "except": except}).Execute()
	return err
}
func (s *Service) refresh(app core.App, keyid, token string) (Credentials, string, error) {
	var out Credentials
	var code string
	err := app.RunInTransaction(func(tx core.App) error {
		row, err := s.getSession(tx, keyid)
		if errors.Is(err, sql.ErrNoRows) {
			code = sessionNotFound
			return nil
		}
		if err != nil {
			return err
		}
		u, blocked, err := sessionUser(tx, row)
		if err != nil || blocked != "" {
			code = blocked
			return err
		}
		p, err := s.policy(tx)
		if err != nil {
			return err
		}
		now := time.Now().Unix()
		tokenHash := hash(token)
		var old struct {
			Used        *int64 `db:"used_at"`
			Replacement []byte `db:"replacement_token_hash"`
		}
		err = tx.DB().NewQuery(`SELECT used_at,replacement_token_hash FROM _auth_refresh_tokens WHERE token_hash={:hash} AND session_id={:session}`).Bind(dbx.Params{"hash": tokenHash, "session": row.ID}).One(&old)
		if errors.Is(err, sql.ErrNoRows) {
			code = refreshInvalid
			return nil
		}
		if err != nil {
			return err
		}

		switch {
		case p.Absolute > 0 && now-row.Created >= int64(p.Absolute):
			code = sessionExpired
		case p.Idle > 0 && now-row.Refreshed >= int64(p.Idle):
			code = sessionInactive
		}
		if code != "" {
			_, err := tx.DB().NewQuery(`UPDATE _auth_sessions SET revoked_at={:now} WHERE id={:id}`).Bind(dbx.Params{"now": now, "id": row.ID}).Execute()
			return err
		}

		var refresh string
		if old.Used == nil {
			_, err = tx.DB().NewQuery(`UPDATE _auth_refresh_tokens SET used_at={:now},token_encrypted=NULL WHERE token_hash={:hash}`).Bind(dbx.Params{"now": now, "hash": tokenHash}).Execute()
			if err != nil {
				return err
			}
			refresh, err = s.newRefreshToken(tx, row.ID, now)
			if err != nil {
				return err
			}
			_, err = tx.DB().NewQuery(`UPDATE _auth_refresh_tokens SET replacement_token_hash={:replacement} WHERE token_hash={:hash}`).Bind(dbx.Params{"replacement": hash(refresh), "hash": tokenHash}).Execute()
		} else {
			var current struct {
				Hash  []byte `db:"token_hash"`
				Token []byte `db:"token_encrypted"`
			}
			err = tx.DB().NewQuery(`SELECT token_hash,token_encrypted FROM _auth_refresh_tokens WHERE session_id={:session} AND used_at IS NULL`).Bind(dbx.Params{"session": row.ID}).One(&current)
			if err != nil {
				return err
			}
			// The direct parent can recover the current token even after a long
			// disconnect. The short reuse window also covers overlapping refreshes.
			if !bytes.Equal(old.Replacement, current.Hash) && now-*old.Used > refreshReuseSeconds {
				code = refreshReplay
				_, err = tx.DB().NewQuery(`UPDATE _auth_sessions SET revoked_at={:now} WHERE id={:id}`).Bind(dbx.Params{"now": now, "id": row.ID}).Execute()
				return err
			}
			var plaintext []byte
			plaintext, err = s.Keys.Decrypt(current.Token, []byte("refresh:"+row.ID))
			refresh = string(plaintext)
		}
		if err != nil {
			return err
		}
		key, err := s.Keys.Decrypt(row.Key, []byte("session:"+row.ID))
		if err != nil {
			return err
		}
		out, err = s.issueAccess(tx, row, u, base64.RawURLEncoding.EncodeToString(key), refresh, now, p)
		if err != nil {
			return err
		}
		_, err = tx.DB().NewQuery(`UPDATE _auth_sessions SET refreshed_at={:now},last_seen_at=MAX(last_seen_at,{:now}) WHERE id={:id}`).Bind(dbx.Params{"now": now, "id": row.ID}).Execute()
		return err
	})
	return out, code, err
}

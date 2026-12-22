package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
	"pebble/server/auth/credentials"
	"pebble/server/modules"
	"pebble/server/modules/outbox"
)

type Identity struct {
	ID        string `db:"id" json:"id"`
	UserID    string `db:"user_id" json:"-"`
	Provider  string `db:"provider" json:"provider"`
	Namespace string `db:"namespace" json:"-"`
	Subject   string `db:"subject_normalized" json:"subject"`
	Verified  *int64 `db:"verified_at" json:"verified_at"`
	Disabled  *int64 `db:"disabled_at" json:"disabled_at"`
}

var phonePattern = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)

func normalize(channel, target string) (string, error) {
	target = strings.TrimSpace(target)
	switch channel {
	case "email":
		target = strings.ToLower(target)
		a, err := mail.ParseAddress(target)
		if err != nil || a.Address != target || len(target) > 254 {
			return "", errors.New("邮箱格式无效")
		}
	case "phone":
		if !phonePattern.MatchString(target) {
			return "", errors.New("手机号必须包含国家区号，例如 +8613800138000")
		}
	default:
		return "", errors.New("不支持的验证渠道")
	}
	return target, nil
}
func findIdentity(app core.App, namespace, subject string) (Identity, error) {
	var i Identity
	err := app.DB().NewQuery(`SELECT id,user_id,provider,namespace,subject_normalized,verified_at,disabled_at FROM _auth_identities WHERE namespace={:n} AND subject_normalized={:s}`).Bind(dbx.Params{"n": namespace, "s": subject}).One(&i)
	return i, err
}
func (s *Service) newUser(app core.App, kind, name string) (*core.Record, error) {
	c, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		return nil, err
	}
	u := core.NewRecord(c)
	u.Set("account_type", kind)
	u.Set("status", "active")
	u.Set("name", name)
	createdEvent := modules.EventUserRegistering.String()
	if kind == "anonymous" {
		createdEvent = modules.EventAnonymousUserCreating.String()
	}
	payload, err := json.Marshal(map[string]any{"id": u.Id, "account_type": kind, "name": name})
	if err != nil {
		return nil, err
	}
	if s.Extensions != nil && s.Extensions.HasEvent(createdEvent, modules.Before) {
		event := modules.Event{Name: createdEvent, User: modules.User{ID: u.Id, Environment: s.Mode}, Payload: payload}
		if err = s.Extensions.Dispatch(context.Background(), event, modules.Before); err != nil {
			return nil, err
		}
	}
	if err = app.Save(u); err != nil {
		return nil, err
	}
	for _, eventType := range []modules.EventType{modules.EventUserCreated, modules.EventUserRegistered} {
		if eventType == modules.EventUserRegistered && kind != "registered" {
			continue
		}
		if err := s.queueAccountEvent(app, u, eventType, payload); err != nil {
			return nil, err
		}
	}
	return u, nil
}

func (s *Service) queueAccountEvent(app core.App, user *core.Record, kind modules.EventType, payload json.RawMessage) error {
	event := modules.Event{ID: random(24), Name: kind.String(), User: modules.User{ID: user.Id, Environment: s.Mode}, Payload: payload}
	if err := outbox.Enqueue(app, s.Extensions, event); err != nil {
		return err
	}
	if kind == modules.EventUserRegistered && s.QueueUserRegistered != nil {
		return s.QueueUserRegistered(app, event)
	}
	return nil
}

func (s *Service) promoteUser(app core.App, user *core.Record) error {
	if user.GetString("account_type") != "anonymous" {
		return nil
	}
	user.Set("account_type", "registered")
	if err := app.Save(user); err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{"id": user.Id, "account_type": "registered", "name": user.GetString("name")})
	if err != nil {
		return err
	}
	return s.queueAccountEvent(app, user, modules.EventUserRegistered, payload)
}

func addIdentity(app core.App, user, provider, namespace, subject string) (Identity, error) {
	now := time.Now().Unix()
	i := Identity{ID: random(24), UserID: user, Provider: provider, Namespace: namespace, Subject: subject, Verified: &now}
	_, err := app.DB().NewQuery(`INSERT INTO _auth_identities(id,user_id,provider,namespace,subject_normalized,verified_at,created_at) VALUES({:id},{:user},{:provider},{:namespace},{:subject},{:now},{:now})`).Bind(dbx.Params{"id": i.ID, "user": user, "provider": provider, "namespace": namespace, "subject": subject, "now": now}).Execute()
	return i, err
}
func (s *Service) accountForVerifiedIdentity(app core.App, provider, namespace, subject, name string) (*core.Record, Identity, error) {
	identity, err := findIdentity(app, namespace, subject)
	if err == nil {
		if identity.Disabled != nil {
			return nil, identity, errors.New("身份已停用")
		}
		u, err := app.FindRecordById("users", identity.UserID)
		if err != nil || u.GetString("status") != "active" {
			return nil, identity, errors.New("账号已停用")
		}
		return u, identity, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, identity, err
	}
	policy, err := s.policy(app)
	if err != nil {
		return nil, identity, err
	}
	if !policy.Registration {
		return nil, identity, errors.New("暂未开放新用户注册")
	}
	u, err := s.newUser(app, "registered", name)
	if err != nil {
		return nil, identity, err
	}
	identity, err = addIdentity(app, u.Id, provider, namespace, subject)
	return u, identity, err
}
func (s *Service) passwordHash(app core.App, password string) (string, error) {
	p, err := s.policy(app)
	if err != nil {
		return "", err
	}
	if utf8.RuneCountInString(password) < p.PasswordMin {
		return "", fmt.Errorf("密码至少需要 %d 个字符", p.PasswordMin)
	}
	normalized := strings.ToLower(strings.TrimSpace(password))
	for _, common := range []string{"passwordpassword", "123456789012345", "1234567890123456", "qwertyuiopasdfgh", "correct horse battery staple", "aaaaaaaaaaaaaaa"} {
		if normalized == common {
			return "", errors.New("请勿使用常见密码")
		}
	}
	return credentials.HashPassword(password)
}
func setPassword(app core.App, user, encoded string) error {
	_, err := app.DB().NewQuery(`INSERT INTO _auth_passwords(user_id,scheme,hash,changed_at) VALUES({:u},'argon2id',{:h},{:now}) ON CONFLICT(user_id) DO UPDATE SET hash=excluded.hash,changed_at=excluded.changed_at`).Bind(dbx.Params{"u": user, "h": encoded, "now": time.Now().Unix()}).Execute()
	return err
}
func (s *Service) verifyPassword(app core.App, user, password string) bool {
	var encoded string
	if app.DB().NewQuery(`SELECT hash FROM _auth_passwords WHERE user_id={:u}`).Bind(dbx.Params{"u": user}).Row(&encoded) != nil {
		encoded = s.dummyHash
	}
	return credentials.VerifyPassword(password, encoded)
}

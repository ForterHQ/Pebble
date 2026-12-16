package auth

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
	"pebble/server/auth/credentials"
	"pebble/server/auth/store"
	"pebble/server/modules/outbox"
)

type Policy struct {
	AttemptWindow int  `json:"attempt_window_seconds"`
	MaxFailures   int  `json:"max_failures"`
	LockSeconds   int  `json:"lock_seconds"`
	Registration  bool `json:"registration_enabled"`
	PasswordMin   int  `json:"password_min_length"`
	CodeSeconds   int  `json:"code_seconds"`
	CodeAttempts  int  `json:"code_attempts"`
	Resend        int  `json:"code_resend_seconds"`
	Access        int  `json:"access_seconds"`
	Idle          int  `json:"idle_seconds"`
	Absolute      int  `json:"absolute_seconds"`
	Window        int  `json:"signature_window_seconds"`
}
type Provider struct {
	Key          string         `db:"key" json:"key"`
	Kind         string         `db:"kind" json:"kind"`
	Enabled      bool           `db:"enabled" json:"enabled"`
	ConfigRaw    string         `db:"config" json:"-"`
	SecretRef    string         `db:"secret_ref" json:"-"`
	Config       map[string]any `db:"-" json:"config"`
	SecretSet    bool           `db:"-" json:"secret_set"`
	Ready        bool           `db:"-" json:"ready"`
	AndroidReady bool           `db:"-" json:"android_ready,omitempty"`
}

func (p Provider) String(key string) string { s, _ := p.Config[key].(string); return s }
func (p Provider) Bool(key string) bool     { b, _ := p.Config[key].(bool); return b }
func (s *Service) policy(app core.App) (Policy, error) {
	var raw string
	err := app.DB().NewQuery(`SELECT policy FROM _auth_settings WHERE id='default'`).Row(&raw)
	p := Policy{AttemptWindow: 3600, MaxFailures: 10, LockSeconds: 86400}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &p)
	}
	return p, err
}
func (s *Service) provider(app core.App, key string) (Provider, error) {
	var p Provider
	err := app.DB().NewQuery(`SELECT key,kind,enabled,config,COALESCE(secret_ref,'') AS secret_ref FROM _auth_providers WHERE key={:k}`).Bind(dbx.Params{"k": key}).One(&p)
	if err == nil {
		err = json.Unmarshal([]byte(p.ConfigRaw), &p.Config)
	}
	if key == "email" {
		delete(p.Config, "delivery_mode")
	}
	p.SecretSet = p.SecretRef != ""
	p.Ready = s.ready(app, p)
	return p, err
}
func (s *Service) ready(app core.App, p Provider) bool {
	switch p.Key {
	case "anonymous":
		return true
	case "email":
		// NewMailClient uses SMTP when enabled and Pebble's sendmail fallback
		// otherwise. Transport failures are reported by the actual send attempt.
		return true
	case "phone":
		q, err := s.provider(app, "tencent_sms")
		if err != nil || !q.Enabled || !q.Ready {
			return false
		}
		var n int
		err = app.DB().NewQuery(`SELECT count(DISTINCT purpose) FROM _auth_templates WHERE channel='phone' AND region='+86' AND provider_key='tencent_sms' AND provider_template_id!='' AND state='published' AND purpose IN ('login','register','bind','reset','reverify')`).Row(&n)
		return err == nil && n == 5
	case "tencent_sms":
		return p.SecretSet && p.String("secret_id") != "" && p.String("app_id") != "" && p.String("sign_name") != ""
	default:
		return p.String("client_id") != "" && (p.Key == "google" || p.SecretSet)
	}
}

// The admin can enable Apple as soon as either platform is configured.
func (s *Service) providerConfigured(app core.App, p Provider) bool {
	return s.ready(app, p) || (p.Key == "apple" && s.appleBrowserConfig().ready())
}

func (s *Service) secret(p Provider) (string, error) {
	if p.SecretRef == "" {
		return "", nil
	}
	b, err := base64.RawStdEncoding.DecodeString(p.SecretRef)
	if err != nil {
		return "", err
	}
	b, err = s.Keys.Decrypt(b, []byte("provider:"+p.Key))
	return string(b), err
}
func (s *Service) init(app core.App) error {
	if err := store.Initialize(app); err != nil {
		return err
	}
	if s.Extensions != nil {
		if err := outbox.Initialize(app); err != nil {
			return err
		}
	}
	var key []byte
	if encoded := os.Getenv("PEBBLE_AUTH_MASTER_KEY"); encoded != "" {
		var err error
		key, err = base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(key) != 32 {
			return errors.New("PEBBLE_AUTH_MASTER_KEY 必须为 32 字节密钥的 Base64")
		}
	} else {
		path := filepath.Join(app.DataDir(), "auth-master.key")
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			key = make([]byte, 32)
			if _, err = rand.Read(key); err != nil {
				return err
			}
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			_, err = f.Write(key)
			closeErr := f.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
		} else if err != nil {
			return err
		} else {
			key = b
		}
		if len(key) != 32 {
			return errors.New("auth-master.key 无效")
		}
	}
	s.Keys = credentials.KeyRing{Current: 1, Keys: map[byte][]byte{1: key}}
	s.proofKey = derive(key, "verification-proofs")
	var err error
	s.dummyHash, err = credentials.HashPassword(random(32))
	if err != nil {
		return err
	}
	return s.initTemplates(app)
}
func seconds(n int) time.Duration { return time.Duration(n) * time.Second }

func validSessionLimit(seconds int) bool {
	return seconds == 0 || (seconds >= 300 && seconds <= 31536000)
}

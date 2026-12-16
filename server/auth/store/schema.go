// Package store defines the private tables for application authentication.
// These are not Pebble collections and must never be exposed for sync.
package store

import (
	"github.com/pebble/pebble/core"
)

// Initialize creates the authentication schema atomically from the current model.
func Initialize(app core.App) error {
	return app.RunInTransaction(func(tx core.App) error {
		// Replace the previous session format. Account data and provider settings
		// are independent of sessions and survive this one-time cutover.
		var legacy int
		if err := tx.DB().NewQuery(`SELECT count(*) FROM pragma_table_info('_auth_sessions') WHERE name='absolute_expires_at'`).Row(&legacy); err != nil {
			return err
		}
		if legacy != 0 {
			for _, statement := range []string{
				`DROP TABLE _auth_refresh_tokens`,
				`DROP TABLE _auth_access_tokens`,
				`DROP TABLE _auth_sessions`,
				`UPDATE _auth_settings SET policy=json_set(policy,'$.access_seconds',3600,'$.idle_seconds',0,'$.absolute_seconds',0),version=version+1,updated_at=CAST(strftime('%s','now') AS INTEGER) WHERE id='default'`,
			} {
				if _, err := tx.DB().NewQuery(statement).Execute(); err != nil {
					return err
				}
			}
		}
		for _, statement := range schema {
			if _, err := tx.DB().NewQuery(statement).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
}

var schema = []string{
	`CREATE TABLE IF NOT EXISTS _auth_sync_claims (user_id TEXT PRIMARY KEY NOT NULL REFERENCES users(id) ON DELETE CASCADE, claims TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS _auth_attempt_limits (target_hash BLOB PRIMARY KEY NOT NULL, window_start INTEGER NOT NULL, failures INTEGER NOT NULL, locked_until INTEGER NOT NULL DEFAULT 0)`,
	`CREATE TABLE IF NOT EXISTS _auth_identities (id TEXT PRIMARY KEY NOT NULL, user_id TEXT NOT NULL, provider TEXT NOT NULL, namespace TEXT NOT NULL, subject_normalized TEXT NOT NULL, verified_at INTEGER, disabled_at INTEGER, revocation_credential_encrypted BLOB, created_at INTEGER NOT NULL, UNIQUE(namespace,subject_normalized))`,
	`CREATE INDEX IF NOT EXISTS idx_auth_identities_user ON _auth_identities(user_id,provider)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_auth_identities_contact ON _auth_identities(user_id,provider) WHERE provider IN ('email','phone') AND disabled_at IS NULL`,
	`CREATE TABLE IF NOT EXISTS _auth_passwords (user_id TEXT PRIMARY KEY NOT NULL, scheme TEXT NOT NULL CHECK(scheme = 'argon2id'), hash TEXT NOT NULL, changed_at INTEGER NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS _auth_devices (id TEXT PRIMARY KEY NOT NULL, user_id TEXT NOT NULL, device_key_hash BLOB NOT NULL, platform TEXT NOT NULL, model TEXT NOT NULL DEFAULT '', os_version TEXT NOT NULL DEFAULT '', app_version TEXT NOT NULL DEFAULT '', app_build TEXT NOT NULL DEFAULT '', first_seen_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL, last_ip TEXT, user_agent TEXT, UNIQUE(user_id,device_key_hash))`,
	`CREATE INDEX IF NOT EXISTS idx_auth_devices_user ON _auth_devices(user_id,last_seen_at)`,
	`CREATE TABLE IF NOT EXISTS _auth_sessions (id TEXT PRIMARY KEY NOT NULL, user_id TEXT NOT NULL, login_identity_id TEXT, device_id TEXT NOT NULL, keyid TEXT NOT NULL UNIQUE, signing_key_encrypted BLOB NOT NULL, created_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL, refreshed_at INTEGER NOT NULL, revoked_at INTEGER)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_sessions_user ON _auth_sessions(user_id)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_sessions_identity ON _auth_sessions(login_identity_id)`,
	`CREATE TABLE IF NOT EXISTS _auth_access_tokens (token_hash BLOB PRIMARY KEY NOT NULL, session_id TEXT NOT NULL, issued_at INTEGER NOT NULL, expires_at INTEGER NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_access_session ON _auth_access_tokens(session_id)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_access_expiry ON _auth_access_tokens(expires_at)`,
	`CREATE TABLE IF NOT EXISTS _auth_refresh_tokens (token_hash BLOB PRIMARY KEY NOT NULL, session_id TEXT NOT NULL, issued_at INTEGER NOT NULL, token_encrypted BLOB, used_at INTEGER, replacement_token_hash BLOB)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_refresh_session ON _auth_refresh_tokens(session_id)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_auth_refresh_current ON _auth_refresh_tokens(session_id) WHERE used_at IS NULL`,
	`CREATE TABLE IF NOT EXISTS _auth_challenges (id TEXT PRIMARY KEY NOT NULL, purpose TEXT NOT NULL, channel TEXT NOT NULL, provider_key TEXT, target_lookup_hash BLOB, user_id TEXT, session_id TEXT, proof_hash BLOB NOT NULL, context_encrypted BLOB, attempts INTEGER NOT NULL DEFAULT 0, policy_version INTEGER NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, used_at INTEGER)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_challenges_target ON _auth_challenges(channel,target_lookup_hash,created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_challenges_expiry ON _auth_challenges(expires_at)`,
	`CREATE TABLE IF NOT EXISTS _auth_nonces (keyid TEXT NOT NULL, nonce TEXT NOT NULL, expires_at INTEGER NOT NULL, PRIMARY KEY(keyid,nonce))`,
	`CREATE INDEX IF NOT EXISTS idx_auth_nonces_expires ON _auth_nonces(expires_at)`,
	`CREATE TABLE IF NOT EXISTS _auth_settings (id TEXT PRIMARY KEY NOT NULL CHECK(id = 'default'), default_locale TEXT NOT NULL, policy TEXT NOT NULL, version INTEGER NOT NULL, updated_at INTEGER NOT NULL, updated_by TEXT)`,
	`CREATE TABLE IF NOT EXISTS _auth_providers (key TEXT PRIMARY KEY NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('login','sms_delivery')), enabled INTEGER NOT NULL CHECK(enabled IN (0,1)), config TEXT NOT NULL, secret_ref TEXT, updated_at INTEGER NOT NULL, updated_by TEXT)`,
	`CREATE TABLE IF NOT EXISTS _auth_templates (id TEXT PRIMARY KEY NOT NULL, purpose TEXT NOT NULL, locale TEXT NOT NULL, channel TEXT NOT NULL, region TEXT NOT NULL DEFAULT '', provider_key TEXT NOT NULL DEFAULT '', version INTEGER NOT NULL, state TEXT NOT NULL CHECK(state IN ('draft','published','archived')), subject TEXT, body TEXT, provider_template_id TEXT, param_order TEXT, updated_at INTEGER NOT NULL, updated_by TEXT, UNIQUE(purpose,locale,channel,region,provider_key,version))`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_auth_template_published ON _auth_templates(purpose,locale,channel,region,provider_key) WHERE state = 'published'`,
	`CREATE TABLE IF NOT EXISTS _auth_audit (id TEXT PRIMARY KEY NOT NULL, event TEXT NOT NULL, result TEXT NOT NULL, actor_type TEXT NOT NULL, actor_id TEXT, user_id TEXT, request_id TEXT, masked_target TEXT, details TEXT, created_at INTEGER NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_audit_time ON _auth_audit(created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_audit_user ON _auth_audit(user_id,created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_auth_audit_event ON _auth_audit(event,created_at)`,
	`INSERT INTO _auth_settings(id,default_locale,policy,version,updated_at) VALUES ('default','zh-CN','{"registration_enabled":true,"password_min_length":8,"code_seconds":300,"code_attempts":5,"code_resend_seconds":60,"access_seconds":3600,"idle_seconds":0,"absolute_seconds":0,"signature_window_seconds":300}',1,CAST(strftime('%s','now') AS INTEGER)) ON CONFLICT(id) DO NOTHING`,
	`INSERT INTO _auth_providers(key,kind,enabled,config,updated_at) VALUES ('email','login',1,'{"password":true,"code":true}',CAST(strftime('%s','now') AS INTEGER)), ('phone','login',0,'{"password":true,"code":true}',CAST(strftime('%s','now') AS INTEGER)), ('apple','login',0,'{}',CAST(strftime('%s','now') AS INTEGER)), ('google','login',0,'{}',CAST(strftime('%s','now') AS INTEGER)), ('wechat','login',0,'{}',CAST(strftime('%s','now') AS INTEGER)), ('anonymous','login',0,'{}',CAST(strftime('%s','now') AS INTEGER)), ('tencent_sms','sms_delivery',0,'{}',CAST(strftime('%s','now') AS INTEGER)) ON CONFLICT(key) DO NOTHING`,
}

package auth

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

type adminUserRow struct {
	ID            string `db:"id" json:"id"`
	AccountType   string `db:"account_type" json:"account_type"`
	Status        string `db:"status" json:"status"`
	Provider      string `db:"provider" json:"provider"`
	ProviderUID   string `db:"provider_uid" json:"provider_uid"`
	IdentityCount int    `db:"identity_count" json:"identity_count"`
	Created       string `db:"created" json:"created"`
	LastLoginAt   int64  `db:"last_login_at" json:"last_login_at"`
}

func (s *Service) listAdminUsers(re *core.RequestEvent) error {
	const pageSize = 25
	values := re.Request.URL.Query()
	page := 1
	if raw := values.Get("page"); raw != "" {
		var err error
		page, err = strconv.Atoi(raw)
		if err != nil || page < 1 {
			return fail(re, http.StatusBadRequest, "INVALID_INPUT", "页码必须为正整数")
		}
	}
	const criteria = `FROM users u WHERE
		({:status} = '' OR u.status = {:status})
		AND ({:provider} = '' OR ({:provider} = 'anonymous' AND u.account_type = 'anonymous') OR EXISTS (
			SELECT 1 FROM _auth_identities i WHERE i.user_id = u.id AND i.provider = {:provider} AND i.disabled_at IS NULL
		))
		AND ({:q} = '' OR instr(lower(u.id), {:q}) > 0 OR instr(lower(u.name), {:q}) > 0 OR EXISTS (
			SELECT 1 FROM _auth_identities i WHERE i.user_id = u.id AND instr(lower(i.subject_normalized), {:q}) > 0
		))`
	provider := values.Get("provider")
	switch provider {
	case "", "email", "phone", "apple", "wechat", "google", "anonymous":
	default:
		return fail(re, http.StatusBadRequest, "INVALID_INPUT", "认证方式无效")
	}
	status := values.Get("status")
	if status != "" && status != "active" && status != "disabled" {
		return fail(re, http.StatusBadRequest, "INVALID_INPUT", "账号状态无效")
	}
	query := strings.ToLower(strings.TrimSpace(values.Get("q")))
	if len(query) > 1024 {
		return fail(re, http.StatusBadRequest, "INVALID_INPUT", "搜索内容过长")
	}
	params := dbx.Params{"status": status, "provider": provider, "q": query}
	items := []adminUserRow{}
	var total, pages int
	err := re.App.RunInTransaction(func(tx core.App) error {
		if err := tx.DB().NewQuery(`SELECT count(*) ` + criteria).Bind(params).Row(&total); err != nil {
			return err
		}
		pages = (total + pageSize - 1) / pageSize
		page = min(page, max(1, pages))
		params["limit"] = pageSize
		params["offset"] = (page - 1) * pageSize
		return tx.DB().NewQuery(`WITH users_page AS (
			SELECT u.id, u.account_type, u.status, u.created, u.last_login_at, u.last_login_identity_id ` + criteria + `
			ORDER BY u.created DESC, u.id ASC LIMIT {:limit} OFFSET {:offset}
		)
		SELECT u.id, u.account_type, u.status, u.created, u.last_login_at,
			COALESCE(i.provider, CASE WHEN u.account_type = 'anonymous' THEN 'anonymous' ELSE '' END) AS provider,
			COALESCE(i.subject_normalized, '') AS provider_uid,
			(SELECT count(*) FROM _auth_identities active WHERE active.user_id = u.id AND active.disabled_at IS NULL) AS identity_count
		FROM users_page u
		LEFT JOIN _auth_identities i ON i.id = COALESCE(
			(SELECT recent.id FROM _auth_identities recent WHERE recent.id = u.last_login_identity_id AND recent.user_id = u.id AND recent.disabled_at IS NULL),
			(SELECT first.id FROM _auth_identities first WHERE first.user_id = u.id AND first.disabled_at IS NULL ORDER BY first.created_at, first.id LIMIT 1)
		)
		ORDER BY u.created DESC, u.id ASC`).Bind(params).All(&items)
	})
	if err != nil {
		return err
	}
	for i := range items {
		if items[i].Provider == "email" || items[i].Provider == "phone" {
			items[i].ProviderUID = mask(items[i].ProviderUID)
		}
	}
	return re.JSON(http.StatusOK, map[string]any{
		"items": items, "page": page, "page_size": pageSize, "total": total, "total_pages": pages,
	})
}

func (s *Service) revealAdminUserIdentity(re *core.RequestEvent) error {
	var subject string
	err := re.App.DB().NewQuery(`SELECT subject_normalized FROM _auth_identities WHERE id={:identity} AND user_id={:user}`).
		Bind(dbx.Params{"identity": re.Request.PathValue("identity"), "user": re.Request.PathValue("id")}).Row(&subject)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(re, http.StatusNotFound, "IDENTITY_NOT_FOUND", "该用户没有对应的登录身份")
	}
	if err != nil {
		return err
	}
	if err := auditAdminUser(re.App, "admin.user.identity.reveal", re.Auth.Id, re.Request.PathValue("id")); err != nil {
		return err
	}
	return re.JSON(http.StatusOK, map[string]string{"subject": subject})
}

func (s *Service) deleteAdminUser(re *core.RequestEvent) error {
	userID := re.Request.PathValue("id")
	err := re.App.RunInTransaction(func(tx core.App) error {
		user, err := tx.FindRecordById("users", userID)
		if err != nil {
			return err
		}
		if err := core.DeleteRecordWithoutCascade(re.Request.Context(), tx, user); err != nil {
			return err
		}
		params := dbx.Params{"user": userID}
		for _, statement := range []string{
			`DELETE FROM _auth_access_tokens WHERE session_id IN (SELECT id FROM _auth_sessions WHERE user_id={:user})`,
			`DELETE FROM _auth_refresh_tokens WHERE session_id IN (SELECT id FROM _auth_sessions WHERE user_id={:user})`,
			`DELETE FROM _auth_nonces WHERE keyid IN (SELECT keyid FROM _auth_sessions WHERE user_id={:user})`,
			`DELETE FROM _auth_challenges WHERE user_id={:user} OR session_id IN (SELECT id FROM _auth_sessions WHERE user_id={:user})`,
			`DELETE FROM _auth_sessions WHERE user_id={:user}`,
			`DELETE FROM _auth_devices WHERE user_id={:user}`,
			`DELETE FROM _auth_passwords WHERE user_id={:user}`,
			`DELETE FROM _auth_identities WHERE user_id={:user}`,
		} {
			if _, err := tx.DB().NewQuery(statement).Bind(params).Execute(); err != nil {
				return err
			}
		}
		return auditAdminUser(tx, "admin.user.delete", re.Auth.Id, userID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return fail(re, http.StatusNotFound, "USER_NOT_FOUND", "用户不存在")
	}
	var reference *core.RecordDeleteReferenceError
	if errors.As(err, &reference) {
		return fail(re, http.StatusConflict, "USER_REFERENCED", "集合字段 "+reference.Collection+"."+reference.Field+" 仍依赖此账号。请先处理关联记录，或停用该账号。")
	}
	if err != nil {
		return err
	}
	return re.NoContent(http.StatusNoContent)
}

func auditAdminUser(app core.App, event, adminID, userID string) error {
	_, err := app.DB().NewQuery(`INSERT INTO _auth_audit(id,event,result,actor_type,actor_id,user_id,created_at)
		VALUES({:id},{:event},'ok','admin',{:admin},{:user},{:now})`).
		Bind(dbx.Params{"id": random(18), "event": event, "admin": adminID, "user": userID, "now": time.Now().Unix()}).Execute()
	return err
}

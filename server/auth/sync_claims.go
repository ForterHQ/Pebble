package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

// SyncClaims revalidates an open stream's original session and reads claims
// assigned by the server. Profile fields and request parameters stay separate.
func (s *Service) SyncClaims(app core.App, authorization, keyID string) (map[string]any, int64, error) {
	bearer := strings.TrimPrefix(authorization, "Bearer ")
	_, user, expiry, code, err := s.authenticate(app, bearer, keyID)
	if err != nil {
		return nil, 0, err
	}
	if code != "" {
		return nil, 0, nil
	}
	var encoded string
	err = app.DB().NewQuery("SELECT claims FROM _auth_sync_claims WHERE user_id={:user}").
		Bind(dbx.Params{"user": user.Id}).Row(&encoded)
	claims := make(map[string]any)
	switch {
	case err == nil:
		decoder := json.NewDecoder(strings.NewReader(encoded))
		decoder.UseNumber()
		if err := decoder.Decode(&claims); err != nil {
			return nil, 0, err
		}
		if claims == nil {
			return nil, 0, errors.New("sync claims must be a JSON object")
		}
	case !errors.Is(err, sql.ErrNoRows):
		return nil, 0, err
	}
	claims["sub"] = user.Id
	claims["account_type"] = user.GetString("account_type")
	claims["exp"] = expiry
	return claims, expiry, nil
}

func (s *Service) saveSyncClaims(re *core.RequestEvent) error {
	var body struct {
		Claims map[string]json.RawMessage `json:"claims"`
	}
	if err := readJSON(re, &body, 16<<10); err != nil || body.Claims == nil {
		return fail(re, http.StatusBadRequest, "INVALID_INPUT", "同步声明必须是 JSON 对象")
	}
	for _, key := range []string{"sub", "account_type", "exp"} {
		if _, exists := body.Claims[key]; exists {
			return fail(re, http.StatusBadRequest, "INVALID_INPUT", "不能修改内置同步声明："+key)
		}
	}
	user, err := re.App.FindRecordById("users", re.Request.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		return re.NotFoundError("用户不存在", nil)
	}
	if err != nil {
		return err
	}
	claims, err := json.Marshal(body.Claims)
	if err != nil {
		return err
	}
	_, err = re.App.DB().NewQuery(`INSERT INTO _auth_sync_claims(user_id,claims) VALUES ({:user},{:claims})
		ON CONFLICT(user_id) DO UPDATE SET claims=excluded.claims`).
		Bind(dbx.Params{"user": user.Id, "claims": string(claims)}).Execute()
	if err != nil {
		return err
	}
	s.audit(re.App, "admin.user.sync_claims", "ok", "admin", user.Id, "")
	return re.NoContent(http.StatusNoContent)
}

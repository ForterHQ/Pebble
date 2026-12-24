package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

type testAdminUserPage struct {
	Items []adminUserRow `json:"items"`
	Page  int            `json:"page"`
	Total int            `json:"total"`
	Pages int            `json:"total_pages"`
}

func readAdminUserPage(t *testing.T, s *Service, h http.Handler, query string) testAdminUserPage {
	t.Helper()
	w := adminCall(t, s, h, "users"+query, nil)
	var result testAdminUserPage
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("list accounts: %d %s", w.Code, w.Body)
	}
	return result
}

func TestAdminUsersListSearchAndLastLogin(t *testing.T) {
	s, h := testService(t)
	const email = "directory@example.test"
	credentials := register(t, s, h, email)
	uid := credentials.Record.ID
	if w := call(t, h, "/api/auth/v1/admin/users", nil, &credentials); w.Code < http.StatusBadRequest {
		t.Fatalf("app user can read admin accounts: %d %s", w.Code, w.Body)
	}
	apple, err := addIdentity(s.App, uid, "apple", "apple:test", "001234.apple-subject")
	if err != nil {
		t.Fatal(err)
	}
	if got := readAdminUserPage(t, s, h, "?provider=apple&q="+url.QueryEscape(email)); got.Total != 1 || len(got.Items) != 1 ||
		got.Items[0].Provider != "email" || got.Items[0].ProviderUID != "d***@example.test" || got.Items[0].IdentityCount != 2 || got.Items[0].LastLoginAt <= 0 {
		t.Fatalf("unexpected account summary: %+v", got)
	}
	// An earlier timestamp makes any accidental update on refresh visible.
	if _, err = s.App.DB().NewQuery(`UPDATE users SET last_login_at=12345 WHERE id={:id}`).Bind(dbx.Params{"id": uid}).Execute(); err != nil {
		t.Fatal(err)
	}
	issued(t, call(t, h, "/api/auth/v1/session/refresh", map[string]any{"refresh_token": credentials.Refresh}, &credentials))
	if got := readAdminUserPage(t, s, h, "?q="+uid); got.Items[0].LastLoginAt != 12345 || got.Items[0].Provider != "email" {
		t.Fatalf("refresh changed the recorded login: %+v", got)
	}
	for i := 0; i < 25; i++ {
		if _, err := s.newUser(s.App, "anonymous", ""); err != nil {
			t.Fatal(err)
		}
	}
	if got := readAdminUserPage(t, s, h, "?page=2"); got.Total != 26 || got.Pages != 2 || got.Page != 2 || len(got.Items) != 1 {
		t.Fatalf("pagination result: %+v", got)
	}
	identityPath := "users/" + uid + "/identities/" + apple.ID + "/subject"
	if w := adminCall(t, s, h, identityPath, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), apple.Subject) {
		t.Fatalf("reveal identity: %d %s", w.Code, w.Body)
	}
}

func TestAdminUserStatusAndDeletionPreserveBusinessRecords(t *testing.T) {
	s, h := testService(t)
	credentials := register(t, s, h, "delete@example.test")
	uid := credentials.Record.ID
	path := "users/" + uid
	for _, status := range []string{"disabled", "active"} {
		if w := adminCall(t, s, h, path+"/status", map[string]string{"status": status}); w.Code != http.StatusOK {
			t.Fatalf("set status %s: %d %s", status, w.Code, w.Body)
		}
		if w := call(t, h, "/api/auth/v1/user", nil, &credentials); w.Code != http.StatusUnauthorized {
			t.Fatalf("revoked session accepted after status %s: %d %s", status, w.Code, w.Body)
		}
	}
	users, err := s.App.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	business := core.NewBaseCollection("account_reference_test")
	business.Fields.Add(&core.RelationField{Name: "owner", CollectionId: users.Id, MaxSelect: 1, CascadeDelete: true})
	if err := s.App.Save(business); err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(business)
	record.Set("owner", uid)
	if err := s.App.Save(record); err != nil {
		t.Fatal(err)
	}
	if w := adminRequest(t, s, h, http.MethodDelete, path, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "account_reference_test.owner") {
		t.Fatalf("expected related record to block deletion: %d %s", w.Code, w.Body)
	}
	if _, err := findIdentity(s.App, "email", "delete@example.test"); err != nil {
		t.Fatalf("failed deletion removed identity: %v", err)
	}
	owner := business.Fields.GetByName("owner").(*core.RelationField)
	owner.CascadeDelete = false
	owner.Required = true
	if err := s.App.Save(business); err != nil {
		t.Fatal(err)
	}
	if w := adminRequest(t, s, h, http.MethodDelete, path, nil); w.Code != http.StatusConflict {
		t.Fatalf("expected required reference to block deletion: %d %s", w.Code, w.Body)
	}
	owner.Required = false
	if err := s.App.Save(business); err != nil {
		t.Fatal(err)
	}
	if w := adminRequest(t, s, h, http.MethodDelete, path, nil); w.Code != http.StatusNoContent {
		t.Fatalf("delete account: %d %s", w.Code, w.Body)
	}
	if _, err := s.App.FindRecordById(users, uid); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("account still present: %v", err)
	}
	if _, err := findIdentity(s.App, "email", "delete@example.test"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("identity still present: %v", err)
	}
	if _, err := s.getSession(s.App, credentials.KeyID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("session still present: %v", err)
	}
	saved, err := s.App.FindRecordById(business, record.Id)
	if err != nil || saved.GetString("owner") != "" {
		t.Fatalf("optional reference was not cleared: %v", err)
	}
	var actor string
	if err := s.App.DB().NewQuery(`SELECT actor_id FROM _auth_audit WHERE user_id={:user} AND event='admin.user.delete'`).
		Bind(dbx.Params{"user": uid}).Row(&actor); err != nil || actor == "" {
		t.Fatalf("deletion audit is missing administrator: %q, %v", actor, err)
	}
}

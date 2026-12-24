package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pebble/server/auth/credentials"
)

func TestPasswordPolicyMinimum(t *testing.T) {
	s, handler := testService(t)
	policy, err := s.policy(s.App)
	if err != nil {
		t.Fatal(err)
	}
	if policy.PasswordMin != 8 {
		t.Fatalf("default password minimum = %d, want 8", policy.PasswordMin)
	}
	if _, err := s.passwordHash(s.App, "abc123!"); err == nil {
		t.Fatal("seven-character password accepted")
	}
	encoded, err := s.passwordHash(s.App, "abc123!x")
	if err != nil || !strings.HasPrefix(encoded, "$argon2id$") || !credentials.VerifyPassword("abc123!x", encoded) {
		t.Fatalf("eight-character password was not hashed and verified with Argon2id: %v", err)
	}

	save := func(minimum, version int) int {
		t.Helper()
		policy.PasswordMin = minimum
		return adminCall(t, s, handler, "policy", map[string]any{
			"policy": policy, "default_locale": "zh-CN", "version": version,
		}).Code
	}
	if status := save(7, 1); status != http.StatusBadRequest {
		t.Fatalf("saving a minimum of 7 returned %d", status)
	}
	if status := save(8, 1); status != http.StatusOK {
		t.Fatalf("saving a minimum of 8 returned %d", status)
	}
	if status := save(10, 2); status != http.StatusOK {
		t.Fatalf("saving a minimum of 10 returned %d", status)
	}
	if _, err := s.passwordHash(s.App, "abc123!x"); err == nil {
		t.Fatal("eight-character password accepted with a minimum of 10")
	}
	if _, err := s.passwordHash(s.App, "abc123!xyz"); err != nil {
		t.Fatalf("ten-character password rejected: %v", err)
	}
	if status := save(15, 3); status != http.StatusOK {
		t.Fatalf("saving a minimum of 15 returned %d", status)
	}
	methods := httptest.NewRecorder()
	handler.ServeHTTP(methods, httptest.NewRequest(http.MethodGet, "/api/auth/v1/methods", nil))
	var public struct {
		PasswordMin int `json:"password_min_length"`
	}
	if err := json.Unmarshal(methods.Body.Bytes(), &public); err != nil || methods.Code != http.StatusOK || public.PasswordMin != 15 {
		t.Fatalf("expected advertised minimum of 15, got %d (status %d, error %v)", public.PasswordMin, methods.Code, err)
	}

	const target = "password-policy@example.test"
	id, code := getCode(t, s, handler, target, "register", nil)
	payload := map[string]any{
		"channel": "email", "target": target, "purpose": "register",
		"challenge_id": id, "code": code, "password": "abc123!xyZ9",
	}
	short := call(t, handler, "/api/auth/v1/signup", payload, nil)
	var failure struct {
		Code    string
		Message string
	}
	if err := json.Unmarshal(short.Body.Bytes(), &failure); err != nil ||
		short.Code != http.StatusBadRequest || failure.Code != "WEAK_PASSWORD" ||
		failure.Message != "密码至少需要 15 个字符" {
		t.Fatalf("expected an 11-character password to report the 15-character minimum: %d %s", short.Code, short.Body)
	}
	if status := save(8, 4); status != http.StatusOK {
		t.Fatalf("restoring the minimum of 8 returned %d", status)
	}
	issued(t, call(t, handler, "/api/auth/v1/signup", payload, nil))
}

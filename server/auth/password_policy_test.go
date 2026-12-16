package auth

import (
	"net/http"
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
}

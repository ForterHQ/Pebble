package credentials

import (
	"bytes"
	"testing"
)

func TestPassword(t *testing.T) {
	for _, password := range []string{"1234567", "密码密码密码密"} {
		if _, err := HashPassword(password); err == nil {
			t.Fatalf("short password accepted: %q", password)
		}
	}
	for _, password := range []string{"abc123!x", "密码密码密码密码", "correct horse battery staple"} {
		encoded, err := HashPassword(password)
		if err != nil {
			t.Fatal(err)
		}
		if !VerifyPassword(password, encoded) || VerifyPassword("wrong", encoded) {
			t.Fatal("password verification failed")
		}
	}
	if VerifyPassword("abc123!x", "$argon2id$v=19$m=999999999,t=3,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA") {
		t.Fatal("unbounded parameters accepted")
	}
}
func TestKeyRing(t *testing.T) {
	ring := KeyRing{Current: 1, Keys: map[byte][]byte{1: bytes.Repeat([]byte{1}, 32)}}
	ciphertext, err := ring.Encrypt([]byte("session secret"), []byte("session-1"))
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := ring.Decrypt(ciphertext, []byte("session-1"))
	if err != nil || string(plaintext) != "session secret" {
		t.Fatal("round trip failed")
	}
	if _, err := ring.Decrypt(ciphertext, []byte("session-2")); err == nil {
		t.Fatal("wrong context accepted")
	}
	ciphertext[len(ciphertext)-1] ^= 1
	if _, err := ring.Decrypt(ciphertext, []byte("session-1")); err == nil {
		t.Fatal("tampering accepted")
	}
}

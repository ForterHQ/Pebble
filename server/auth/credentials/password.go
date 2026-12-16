// Package credentials holds primitives used by the new application auth system.
package credentials

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

var ErrInvalidPassword = errors.New("invalid password")

const (
	// MinPasswordLength is the minimum number of Unicode characters accepted by the password policy.
	MinPasswordLength = 8
	memoryKiB         = 64 * 1024
	iterations        = 3
	parallelism       = 1
	saltSize          = 16
	hashSize          = 32
)

// Limit parallel Argon2 operations so public login requests cannot exhaust memory.
var passwordSlots = make(chan struct{}, 4)

// HashPassword enforces the minimum length and accepts long Unicode passwords.
func HashPassword(password string) (string, error) {
	if !utf8.ValidString(password) || utf8.RuneCountInString(password) < MinPasswordLength || len(password) > 1024 {
		return "", ErrInvalidPassword
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	passwordSlots <- struct{}{}
	digest := argon2.IDKey([]byte(password), salt, iterations, memoryKiB, parallelism, hashSize)
	<-passwordSlots
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", memoryKiB, iterations, parallelism, base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(digest)), nil
}

// VerifyPassword only accepts bounded parameters to prevent hostile stored hashes
// from causing unbounded work or memory allocation.
func VerifyPassword(password, encoded string) bool {
	if len(password) > 1024 || !utf8.ValidString(password) {
		return false
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false
	}
	parameters := strings.Split(parts[3], ",")
	if len(parameters) != 3 {
		return false
	}
	parse := func(value, prefix string) (uint64, error) {
		if !strings.HasPrefix(value, prefix) {
			return 0, ErrInvalidPassword
		}
		return strconv.ParseUint(strings.TrimPrefix(value, prefix), 10, 32)
	}
	memory, e1 := parse(parameters[0], "m=")
	rounds, e2 := parse(parameters[1], "t=")
	lanes, e3 := parse(parameters[2], "p=")
	if e1 != nil || e2 != nil || e3 != nil || memory < 8192 || memory > 262144 || rounds < 1 || rounds > 10 || lanes < 1 || lanes > 4 {
		return false
	}
	salt, e1 := base64.RawStdEncoding.DecodeString(parts[4])
	expected, e2 := base64.RawStdEncoding.DecodeString(parts[5])
	if e1 != nil || e2 != nil || len(salt) < 16 || len(salt) > 64 || len(expected) != hashSize {
		return false
	}
	passwordSlots <- struct{}{}
	actual := argon2.IDKey([]byte(password), salt, uint32(rounds), uint32(memory), uint8(lanes), uint32(len(expected)))
	<-passwordSlots
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

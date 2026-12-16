package credentials

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
)

var ErrInvalidKey = errors.New("invalid encryption key or ciphertext")

// KeyRing loads its keys from configuration outside the database. The first byte
// of the ciphertext is a key version, allowing old keys to remain readable.
type KeyRing struct {
	Current byte
	Keys    map[byte][]byte
}

func (r KeyRing) Encrypt(plaintext, context []byte) ([]byte, error) {
	key, ok := r.Keys[r.Current]
	if !ok || len(key) != 32 {
		return nil, ErrInvalidKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	result := append([]byte{r.Current}, nonce...)
	return gcm.Seal(result, nonce, plaintext, context), nil
}
func (r KeyRing) Decrypt(data, context []byte) ([]byte, error) {
	if len(data) < 1 {
		return nil, ErrInvalidKey
	}
	key, ok := r.Keys[data[0]]
	if !ok || len(key) != 32 {
		return nil, ErrInvalidKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrInvalidKey
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrInvalidKey
	}
	if len(data) < 1+gcm.NonceSize()+gcm.Overhead() {
		return nil, ErrInvalidKey
	}
	plaintext, err := gcm.Open(nil, data[1:1+gcm.NonceSize()], data[1+gcm.NonceSize():], context)
	if err != nil {
		return nil, fmt.Errorf("%w", ErrInvalidKey)
	}
	return plaintext, nil
}

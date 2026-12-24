// Package challenge implements single-use verification proofs for the new auth
// system. Rate limiting and actual message delivery belong to its callers.
package challenge

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
)

var ErrInvalidProof = errors.New("invalid or expired verification proof")

type Service struct {
	App    core.App
	Secret []byte
	Now    func() time.Time
}

var (
	ErrExpired  = fmt.Errorf("expired: %w", ErrInvalidProof)
	ErrUsed     = fmt.Errorf("used: %w", ErrInvalidProof)
	ErrAttempts = fmt.Errorf("attempts: %w", ErrInvalidProof)
)

type Proof struct {
	ID        string
	Code      string
	ExpiresAt time.Time
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
func (s Service) digest(values ...string) []byte {
	h := hmac.New(sha256.New, s.Secret)
	for _, v := range values {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(len(v)))
		h.Write(b[:])
		h.Write([]byte(v))
	}
	return h.Sum(nil)
}

// Create requires a high entropy key stored separately from the database.
// Targets should be normalized by the caller before calling Create and Consume.
func (s Service) Create(purpose, channel, target string, policyVersion int, ttl time.Duration) (Proof, error) {
	if len(s.Secret) < 32 || purpose == "" || channel == "" || target == "" || ttl <= 0 || policyVersion < 1 {
		return Proof{}, ErrInvalidProof
	}
	idBytes := make([]byte, 24)
	if _, err := rand.Read(idBytes); err != nil {
		return Proof{}, err
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return Proof{}, err
	}
	id := base64.RawURLEncoding.EncodeToString(idBytes)
	code := fmt.Sprintf("%06d", n.Int64())
	now := s.now()
	expiry := now.Add(ttl)
	_, err = s.App.DB().NewQuery(`INSERT INTO _auth_challenges(id,purpose,channel,target_lookup_hash,proof_hash,policy_version,created_at,expires_at) VALUES ({:id},{:purpose},{:channel},{:target},{:proof},{:version},{:created},{:expires})`).Bind(dbx.Params{"id": id, "purpose": purpose, "channel": channel, "target": s.digest("target", channel, target), "proof": s.digest("proof", id, purpose, channel, target, code), "version": policyVersion, "created": now.Unix(), "expires": expiry.Unix()}).Execute()
	if err != nil {
		return Proof{}, err
	}
	return Proof{ID: id, Code: code, ExpiresAt: expiry}, nil
}

// Consume commits a successful single use and fn's account operation together.
// Failed attempts are committed independently from the account operation.
func (s Service) Consume(id, purpose, channel, target, code string, maxAttempts int, fn func(core.App) error) error {
	if len(s.Secret) < 32 || maxAttempts < 1 || fn == nil {
		return ErrInvalidProof
	}
	type row struct {
		Purpose  string `db:"purpose"`
		Channel  string `db:"channel"`
		Target   []byte `db:"target_lookup_hash"`
		Hash     []byte `db:"proof_hash"`
		Attempts int    `db:"attempts"`
		Expires  int64  `db:"expires_at"`
		Used     *int64 `db:"used_at"`
	}
	invalid := false
	err := s.App.RunInTransaction(func(tx core.App) error {
		var r row
		if err := tx.DB().NewQuery(`SELECT purpose,channel,target_lookup_hash,proof_hash,attempts,expires_at,used_at FROM _auth_challenges WHERE id={:id}`).Bind(dbx.Params{"id": id}).One(&r); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				invalid = true
				return nil
			}
			return err
		}
		now := s.now().Unix()
		if r.Purpose != purpose || r.Channel != channel || subtle.ConstantTimeCompare(r.Target, s.digest("target", channel, target)) != 1 {
			invalid = true
			return nil
		}
		switch {
		case r.Used != nil:
			return ErrUsed
		case r.Expires <= now:
			return ErrExpired
		case r.Attempts >= maxAttempts:
			return ErrAttempts
		}
		if subtle.ConstantTimeCompare(r.Hash, s.digest("proof", id, purpose, channel, target, code)) != 1 {
			_, err := tx.DB().NewQuery(`UPDATE _auth_challenges SET attempts=attempts+1 WHERE id={:id}`).Bind(dbx.Params{"id": id}).Execute()
			invalid = true
			return err
		}
		result, err := tx.DB().NewQuery(`UPDATE _auth_challenges SET used_at={:now} WHERE id={:id} AND used_at IS NULL`).Bind(dbx.Params{"now": now, "id": id}).Execute()
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			invalid = true
			return nil
		}
		return fn(tx)
	})
	if err != nil {
		return err
	}
	if invalid {
		return ErrInvalidProof
	}
	return nil
}

// TargetHash is the opaque lookup used for per-target rate limits.
func (s Service) TargetHash(channel, target string) []byte {
	return s.digest("target", channel, target)
}

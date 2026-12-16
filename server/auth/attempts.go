package auth

import (
	"database/sql"
	"errors"
	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
	"pebble/server/auth/challenge"
	"time"
)

var errAccountLocked = errors.New("密码或验证码尝试次数过多，账号暂时冻结")

func (s *Service) checkAttempts(app core.App, channel, target string, p Policy) error {
	var until int64
	err := app.DB().NewQuery(`SELECT locked_until FROM _auth_attempt_limits WHERE target_hash={:h}`).Bind(dbx.Params{"h": s.proofs(app).TargetHash(channel, target)}).Row(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if until > time.Now().Unix() {
		return errAccountLocked
	}
	return nil
}
func (s *Service) failedAttempt(app core.App, channel, target string, p Policy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return app.RunInTransaction(func(tx core.App) error {
		var row struct {
			Start    int64 `db:"window_start"`
			Failures int   `db:"failures"`
			Locked   int64 `db:"locked_until"`
		}
		h := s.proofs(app).TargetHash(channel, target)
		err := tx.DB().NewQuery(`SELECT window_start,failures,locked_until FROM _auth_attempt_limits WHERE target_hash={:h}`).Bind(dbx.Params{"h": h}).One(&row)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := time.Now().Unix()
		if row.Locked > now {
			return nil
		}
		if now-row.Start >= int64(p.AttemptWindow) || row.Locked != 0 {
			row.Start = now
			row.Failures = 0
			row.Locked = 0
		}
		row.Failures++
		if row.Failures >= p.MaxFailures {
			row.Locked = now + int64(p.LockSeconds)
		}
		_, err = tx.DB().NewQuery(`INSERT INTO _auth_attempt_limits(target_hash,window_start,failures,locked_until) VALUES({:h},{:s},{:f},{:l}) ON CONFLICT(target_hash) DO UPDATE SET window_start=excluded.window_start,failures=excluded.failures,locked_until=excluded.locked_until`).Bind(dbx.Params{"h": h, "s": row.Start, "f": row.Failures, "l": row.Locked}).Execute()
		return err
	})
}
func (s *Service) consumeProof(app core.App, id, purpose, channel, target, code string, max int, fn func(core.App) error) error {
	p, err := s.policy(app)
	if err != nil {
		return err
	}
	if err = s.checkAttempts(app, channel, target, p); err != nil {
		return err
	}
	err = s.proofs(app).Consume(id, purpose, channel, target, code, max, fn)
	if errors.Is(err, challenge.ErrInvalidProof) {
		if recordErr := s.failedAttempt(app, channel, target, p); recordErr != nil {
			return recordErr
		}
	}
	return err
}

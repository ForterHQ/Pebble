package challenge

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/pebble/pebble"
	"github.com/pebble/pebble/core"
	"pebble/server/auth/store"
	"pebble/server/storage/tursodb"
)

func TestChallengeConsumption(t *testing.T) {
	app := pebble.NewWithConfig(pebble.Config{DefaultDataDir: t.TempDir(), DBConnect: tursodb.Connect})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ResetBootstrapState()
	if err := store.Initialize(app); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	s := Service{App: app, Secret: bytes.Repeat([]byte{1}, 32), Now: func() time.Time { return now }}
	p, err := s.Create("login", "email", "a@example.com", 1, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fn := func(tx core.App) error {
		_, err := tx.DB().NewQuery(`INSERT INTO _auth_audit(id,event,result,actor_type,created_at) VALUES('a','test','ok','system',1)`).Execute()
		return err
	}
	if err := s.Consume(p.ID, "login", "email", "a@example.com", "bad", 5, fn); !errors.Is(err, ErrInvalidProof) {
		t.Fatalf("incorrect proof: %v", err)
	}
	var attempts int
	if err := app.DB().NewQuery(`SELECT attempts FROM _auth_challenges WHERE id='` + p.ID + `'`).Row(&attempts); err != nil || attempts != 1 {
		t.Fatalf("attempts %d: %v", attempts, err)
	}
	sentinel := errors.New("transaction rollback")
	if err := s.Consume(p.ID, "login", "email", "a@example.com", p.Code, 5, func(core.App) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("rollback: %v", err)
	}
	if err := s.Consume(p.ID, "login", "email", "a@example.com", p.Code, 5, fn); err != nil {
		t.Fatal(err)
	}
	if err := s.Consume(p.ID, "login", "email", "a@example.com", p.Code, 5, fn); !errors.Is(err, ErrInvalidProof) {
		t.Fatalf("replay: %v", err)
	}
}

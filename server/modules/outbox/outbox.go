// Package outbox persists after-lifecycle events in the same database
// transaction as the platform change that produced them.
package outbox

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pebble/pebble/core"
	"github.com/pocketbase/dbx"
	"pebble/server/modules"
)

func Initialize(app core.App) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS _pebble_event_outbox (id TEXT PRIMARY KEY,event_name TEXT NOT NULL,environment TEXT NOT NULL,user_id TEXT NOT NULL,payload TEXT NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,next_attempt_at INTEGER NOT NULL,created_at INTEGER NOT NULL,last_error TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS idx_pebble_event_outbox_due ON _pebble_event_outbox(next_attempt_at,created_at)`,
	}
	for _, statement := range statements {
		if _, err := app.DB().NewQuery(statement).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func Enqueue(app core.App, registry *modules.Platform, event modules.Event) error {
	if registry == nil || !registry.HasEvent(event.Name, modules.After) {
		return nil
	}
	if !json.Valid(event.Payload) {
		return errors.New("after event payload must be valid JSON")
	}
	if event.ID == "" {
		var raw [24]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return err
		}
		event.ID = base64.RawURLEncoding.EncodeToString(raw[:])
	}
	if event.User.Environment == "" || event.Name == "" {
		return errors.New("after event must include event name and environment")
	}
	_, err := app.DB().NewQuery(`INSERT INTO _pebble_event_outbox(id,event_name,environment,user_id,payload,next_attempt_at,created_at) VALUES({:id},{:name},{:environment},{:user},{:payload},{:now},{:now})`).Bind(dbx.Params{
		"id": event.ID, "name": event.Name, "environment": event.User.Environment,
		"user": event.User.ID, "payload": string(event.Payload), "now": time.Now().Unix(),
	}).Execute()
	return err
}

type queuedEvent struct {
	ID          string `db:"id"`
	Name        string `db:"event_name"`
	Environment string `db:"environment"`
	UserID      string `db:"user_id"`
	Payload     string `db:"payload"`
	Attempts    int    `db:"attempts"`
}

// Drain runs due events sequentially. A failed event remains durable and is
// retried with capped exponential backoff. Handlers must be idempotent because
// a process can stop after a handler succeeds but before its queue row is removed.
func Drain(app core.App, registry *modules.Platform, limit int) error {
	if registry == nil {
		return nil
	}
	if limit < 1 || limit > 500 {
		limit = 50
	}
	var events []queuedEvent
	if err := app.DB().NewQuery(`SELECT id,event_name,environment,user_id,payload,attempts FROM _pebble_event_outbox WHERE next_attempt_at <= {:now} ORDER BY created_at,id LIMIT {:limit}`).Bind(dbx.Params{"now": time.Now().Unix(), "limit": limit}).All(&events); err != nil {
		return err
	}
	var failures []error
	for _, queued := range events {
		event := modules.Event{
			ID: queued.ID, Name: queued.Name,
			User:    modules.User{ID: queued.UserID, Environment: queued.Environment},
			Payload: json.RawMessage(queued.Payload),
		}
		err := registry.Dispatch(context.Background(), event, modules.After)
		if err == nil {
			_, err = app.DB().NewQuery(`DELETE FROM _pebble_event_outbox WHERE id={:id}`).Bind(dbx.Params{"id": queued.ID}).Execute()
		}
		if err != nil {
			attempt := queued.Attempts + 1
			delay := time.Minute * time.Duration(1<<min(attempt, 6))
			if _, updateErr := app.DB().NewQuery(`UPDATE _pebble_event_outbox SET attempts={:attempts},next_attempt_at={:next},last_error={:error} WHERE id={:id}`).Bind(dbx.Params{
				"attempts": attempt, "next": time.Now().Add(delay).Unix(), "error": truncate(err.Error(), 1000), "id": queued.ID,
			}).Execute(); updateErr != nil {
				failures = append(failures, fmt.Errorf("retry event %s: %w (update: %v)", queued.ID, err, updateErr))
			} else {
				failures = append(failures, fmt.Errorf("retry event %s: %w", queued.ID, err))
			}
		}
	}
	return errors.Join(failures...)
}

func truncate(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max]
}

// Package modules provides Pebble's public business-extension registration API.
package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
)

type Phase string

const (
	Before Phase = "before"
	After  Phase = "after"
)

// EventType is a platform-owned lifecycle event. Business code registers with
// On and never needs to know internal route or hook names.
type EventType uint8

const (
	EventInvalid EventType = iota
	EventUserRegistering
	EventUserRegistered
	EventAnonymousUserCreating
	EventUserCreated
	EventUserLoggingOut
	EventUserLoggedOut
)

type eventSpec struct {
	name  string
	phase Phase
}

var eventSpecs = map[EventType]eventSpec{
	EventUserRegistering:       {"auth.user.registering", Before},
	EventUserRegistered:        {"auth.user.registered", After},
	EventAnonymousUserCreating: {"auth.user.anonymous_creating", Before},
	EventUserCreated:           {"auth.user.created", After},
	EventUserLoggingOut:        {"auth.user.logging_out", Before},
	EventUserLoggedOut:         {"auth.user.logged_out", After},
}

func (e EventType) String() string {
	if spec, ok := eventSpecs[e]; ok {
		return spec.name
	}
	return "invalid"
}

type User struct {
	ID          string `json:"id,omitempty"`
	Environment string `json:"environment"`
}
type EventHandler func(context.Context, Event) error

type Event struct {
	ID          string
	Name        string
	Environment string
	User        User
	Payload     json.RawMessage
}
type registeredEvent struct {
	phase   Phase
	handler EventHandler
}

// Platform is the simple surface exposed to application code. A caller creates
// one during startup and registers lifecycle handlers on it.
type Platform struct {
	mu     sync.RWMutex
	events map[string][]registeredEvent
}

func NewPlatform() *Platform {
	return &Platform{events: map[string][]registeredEvent{}}
}

// On registers a handler for a platform lifecycle event. Before-events run in
// the originating transaction and can reject it. After-events are persisted
// and retried by Pebble's event dispatcher.
func (p *Platform) On(event EventType, handler EventHandler) error {
	if p == nil {
		return errors.New("Pebble platform is nil")
	}
	spec, ok := eventSpecs[event]
	if !ok || handler == nil {
		return errors.New("invalid Pebble lifecycle event or handler")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events[spec.name] = append(p.events[spec.name], registeredEvent{phase: spec.phase, handler: handler})
	return nil
}

func (p *Platform) Dispatch(ctx context.Context, event Event, phase Phase) error {
	if p == nil {
		return nil
	}
	if phase != Before && phase != After {
		return fmt.Errorf("invalid event phase %q", phase)
	}
	if !json.Valid(event.Payload) {
		return errors.New("event payload must be valid JSON")
	}
	p.mu.RLock()
	bindings := append([]registeredEvent(nil), p.events[event.Name]...)
	p.mu.RUnlock()
	var failures []error
	for _, binding := range bindings {
		if binding.phase != phase {
			continue
		}
		if err := binding.handler(ctx, event); err != nil {
			if phase == Before {
				return err
			}
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
func (p *Platform) HasEvent(name string, phase Phase) bool {
	if p == nil {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, binding := range p.events[name] {
		if binding.phase == phase {
			return true
		}
	}
	return false
}

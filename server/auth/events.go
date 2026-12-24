package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pebble/pebble/core"
)

// Coalesce updates for slow clients. Each stream reloads the committed user after a wakeup.
type userEventSubscribers struct {
	mu     sync.Mutex
	byUser map[string]map[chan struct{}]struct{}
}

func (s *userEventSubscribers) subscribe(user string) (<-chan struct{}, func()) {
	return s.subscribeMany([]string{user})
}

func (s *userEventSubscribers) subscribeMany(users []string) (<-chan struct{}, func()) {
	changed := make(chan struct{}, 1)
	s.mu.Lock()
	if s.byUser == nil {
		s.byUser = make(map[string]map[chan struct{}]struct{})
	}
	for _, user := range users {
		if s.byUser[user] == nil {
			s.byUser[user] = make(map[chan struct{}]struct{})
		}
		s.byUser[user][changed] = struct{}{}
	}
	s.mu.Unlock()
	return changed, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, user := range users {
			delete(s.byUser[user], changed)
			if len(s.byUser[user]) == 0 {
				delete(s.byUser, user)
			}
		}
	}
}

func (s *userEventSubscribers) notify(user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for changed := range s.byUser[user] {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
}

func (s *Service) streamEvents(re *core.RequestEvent) error {
	userID := re.Auth.Id
	session := re.Get("authSession").(Session)
	token := strings.TrimPrefix(re.Request.Header.Get("Authorization"), "Bearer ")
	changed, unsubscribe := s.events.subscribe(userID)
	defer unsubscribe()

	// Subscribe before reading the snapshot so a concurrent commit cannot be missed.
	_, user, expires, code, err := s.authenticate(re.App, token, session.KeyID)
	if err != nil {
		return err
	}
	if code != "" {
		return fail(re, http.StatusUnauthorized, code, "用户凭证已过期或已撤销")
	}
	snapshot, err := json.Marshal(s.userView(re.App, session, user))
	if err != nil {
		return err
	}

	response := re.Response
	response.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	response.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(response)
	write := func(frame []byte) error {
		if err := controller.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		if _, err := response.Write(frame); err != nil {
			return err
		}
		return controller.Flush()
	}
	sendProfile := func(data []byte) error {
		frame := append([]byte("event: user.updated\ndata: "), data...)
		return write(append(frame, '\n', '\n'))
	}
	if err := sendProfile(snapshot); err != nil {
		return nil
	}

	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	expiry := time.NewTimer(time.Until(time.Unix(expires, 0)))
	defer expiry.Stop()
	for {
		select {
		case <-re.Request.Context().Done():
			return nil
		case <-expiry.C:
			return nil
		case <-changed:
		case <-heartbeat.C:
			// Revalidate even when there have been no profile changes.
		}

		_, user, _, code, err := s.authenticate(re.App, token, session.KeyID)
		if err != nil {
			re.App.Logger().Warn("Unable to revalidate user event stream", "error", err)
			return nil
		}
		switch code {
		case sessionNotFound, sessionRevoked, accountInactive:
			_ = write([]byte("event: session.ended\ndata: {\"code\":\"" + code + "\"}\n\n"))
			return nil
		case "":
		default:
			return nil
		}
		current, err := json.Marshal(s.userView(re.App, session, user))
		if err != nil {
			re.App.Logger().Warn("Unable to encode user event", "error", err)
			return nil
		}
		if bytes.Equal(snapshot, current) {
			err = write([]byte(": keepalive\n\n"))
		} else {
			err = sendProfile(current)
			snapshot = current
		}
		if err != nil {
			return nil
		}
	}
}

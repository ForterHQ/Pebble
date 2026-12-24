package auth

import (
	"bytes"
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pebble/pebble/core"
)

const avatarWindow = int64(120)

func (s *Service) avatarURL(session Session, target *core.Record) string {
	filename := target.GetString("avatar")
	if filename == "" || session.KeyID == "" {
		return ""
	}
	expires := (time.Now().Unix()/avatarWindow + 2) * avatarWindow
	version := profileDigest([]byte(filename))
	values := url.Values{"session": {session.KeyID}, "until": {strconv.FormatInt(expires, 10)}}
	values.Set("ticket", base64.RawURLEncoding.EncodeToString(s.avatarTicket(session.KeyID, target.Id, version, expires)))
	return "api/auth/v1/profile-image/" + target.Id + "/" + version + "?" + values.Encode()
}

func (s *Service) avatarTicket(keyID, targetID, version string, expires int64) []byte {
	return derive(s.proofKey, fmt.Sprintf("avatar-url\n%s\n%s\n%s\n%d", keyID, targetID, version, expires))
}

func (s *Service) serveProfileImage(e *core.RequestEvent) error {
	secure(e)
	missing := func() error { return fail(e, http.StatusNotFound, "AVATAR_NOT_FOUND", "头像不可用") }
	id, version := e.Request.PathValue("id"), e.Request.PathValue("version")
	q := e.Request.URL.Query()
	keyID := q.Get("session")
	expires, err := strconv.ParseInt(q.Get("until"), 10, 64)
	now := time.Now().Unix()
	if err != nil || expires <= now || expires > now+2*avatarWindow || len(keyID) > 128 ||
		!profileID.MatchString(id) || !profileVersion.MatchString(version) {
		return missing()
	}
	ticket, err := base64.RawURLEncoding.DecodeString(q.Get("ticket"))
	if err != nil || !hmac.Equal(ticket, s.avatarTicket(keyID, id, version, expires)) {
		return missing()
	}
	session, err := s.getSession(e.App, keyID)
	if err != nil {
		return missing()
	}
	actor, code, err := sessionUser(e.App, session)
	if err != nil || code != "" {
		return missing()
	}
	return s.serveDisplayAvatar(e, actor, id, version)
}

func (s *Service) streamProfiles(e *core.RequestEvent) error {
	ids := strings.Split(e.Request.URL.Query().Get("ids"), ",")
	if len(ids) > maxProfileLookup {
		return fail(e, http.StatusBadRequest, "INVALID_INPUT", "每次订阅最多 50 个用户")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !profileID.MatchString(id) || seen[id] {
			return fail(e, http.StatusBadRequest, "INVALID_INPUT", "用户 ID 无效或重复")
		}
		seen[id] = true
	}
	if !s.allowProfileRead(e) {
		return fail(e, http.StatusTooManyRequests, "RATE_LIMITED", "资料订阅过于频繁")
	}
	session := e.Get("authSession").(Session)
	token := strings.TrimPrefix(e.Request.Header.Get("Authorization"), "Bearer ")
	changed, unsubscribe := s.events.subscribeMany(append(append([]string{}, ids...), e.Auth.Id))
	defer unsubscribe()

	response := e.Response
	response.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	response.Header().Set("X-Accel-Buffering", "no")
	writer := http.NewResponseController(response)
	write := func(body []byte) error {
		if err := writer.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		if _, err := response.Write(body); err != nil {
			return err
		}
		return writer.Flush()
	}
	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	var previous []byte
	for {
		_, actor, _, code, err := s.authenticate(e.App, token, session.KeyID)
		if err != nil {
			if previous == nil {
				return err
			}
			return nil
		}
		if code != "" {
			if previous == nil {
				return fail(e, http.StatusUnauthorized, code, "用户凭证已过期或已撤销")
			}
			return nil
		}
		rows, err := e.App.FindRecordsByIds("users", ids)
		if err != nil {
			if previous == nil {
				return err
			}
			return nil
		}
		type summary struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			AvatarURL string `json:"avatar_url,omitempty"`
		}
		visible := make(map[string]summary, len(rows))
		for _, target := range rows {
			if canReadDisplayProfile(actor, target) {
				visible[target.Id] = summary{target.Id, target.GetString("name"), s.avatarURL(session, target)}
			}
		}
		data, err := json.Marshal(visible)
		if err != nil {
			return err
		}
		if bytes.Equal(previous, data) {
			err = write([]byte(": keepalive\n\n"))
		} else {
			body := append([]byte("event: profiles.snapshot\ndata: "), data...)
			err = write(append(body, '\n', '\n'))
			previous = data
		}
		if err != nil {
			return nil
		}
		select {
		case <-e.Request.Context().Done():
			return nil
		case <-changed:
		case <-heartbeat.C:
		}
	}
}

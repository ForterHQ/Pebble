package auth

import (
	"crypto/hmac"
	"encoding/base64"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/pebble/pebble/core"
)

// AssetQuery issues a short grant for one immutable object and one environment.
func (s *Service) AssetQuery(session Session, id string) string {
	until := strconv.FormatInt(time.Now().Unix()+avatarWindow, 10)
	values := url.Values{"session": {session.KeyID}, "until": {until}}
	values.Set("ticket", base64.RawURLEncoding.EncodeToString(s.assetTicket(session.KeyID, id, until)))
	return values.Encode()
}

func (s *Service) assetTicket(key, id, until string) []byte {
	return derive(s.proofKey, fmt.Sprintf("asset-url\n%s\n%s\n%s\n%s", s.Mode, key, id, until))
}

// AssetActor rechecks the session even when a client has cached its URL.
func (s *Service) AssetActor(e *core.RequestEvent, id string) *core.Record {
	q := e.Request.URL.Query()
	key, until := q.Get("session"), q.Get("until")
	expiry, err := strconv.ParseInt(until, 10, 64)
	if err != nil || expiry <= time.Now().Unix() || len(key) > 128 {
		return nil
	}
	ticket, err := base64.RawURLEncoding.DecodeString(q.Get("ticket"))
	if err != nil || !hmac.Equal(ticket, s.assetTicket(key, id, until)) {
		return nil
	}
	session, err := s.getSession(e.App, key)
	if err != nil {
		return nil
	}
	user, code, err := sessionUser(e.App, session)
	if err != nil || code != "" {
		return nil
	}
	return user
}

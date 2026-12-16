package auth

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pebble/pebble/core"
	"pebble/server/auth/signature"
)

func TestUserEventsDeliverCommittedProfilesToCurrentAccount(t *testing.T) {
	service, handler := testService(t)
	first := register(t, service, handler, "events@example.test")
	second := issued(t, call(t, handler, "/api/auth/v1/password/login", map[string]any{
		"channel": "email", "target": "events@example.test", "password": "A secure random password 3947!",
	}, nil))
	other := register(t, service, handler, "other-events@example.test")
	server := httptest.NewServer(handler)
	defer server.Close()
	const endpoint = "/api/auth/v1/events"

	open := func(ctx context.Context, credentials Credentials) (*bufio.Reader, func()) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+credentials.Access)
		key, err := base64.RawURLEncoding.DecodeString(credentials.SigningKey)
		if err != nil {
			t.Fatal(err)
		}
		if err := signature.Sign(request, credentials.KeyID, key, time.Now()); err != nil {
			t.Fatal(err)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") ||
			response.Header.Get("Cache-Control") != "no-store" {
			response.Body.Close()
			t.Fatalf("unexpected stream response: %d %v", response.StatusCode, response.Header)
		}
		return bufio.NewReader(response.Body), func() { response.Body.Close() }
	}

	readProfile := func(stream *bufio.Reader, id, expectedName string) {
		t.Helper()
		event, err := stream.ReadString('\n')
		if err != nil || event != "event: user.updated\n" {
			t.Fatalf("unexpected stream event: %q, %v", event, err)
		}
		line, err := stream.ReadString('\n')
		if err != nil || !strings.HasPrefix(line, "data: ") {
			t.Fatalf("missing profile data: %v", err)
		}
		var profile User
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &profile); err != nil {
			t.Fatal(err)
		}
		if profile.ID != id || profile.Name != expectedName || profile.Updated == "" {
			t.Fatalf("unexpected profile: %+v", profile)
		}
		if end, err := stream.ReadString('\n'); err != nil || end != "\n" {
			t.Fatalf("invalid frame terminator: %q %v", end, err)
		}
	}

	if response := call(t, handler, endpoint, nil, nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned stream got HTTP %d", response.Code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	streamA, closeA := open(ctx, first)
	defer closeA()
	streamB, closeB := open(ctx, second)
	defer closeB()
	readProfile(streamA, first.Record.ID, first.Record.Name)
	readProfile(streamB, first.Record.ID, first.Record.Name)
	otherCtx, cancelOther := context.WithCancel(ctx)
	defer cancelOther()
	streamOther, closeOther := open(otherCtx, other)
	defer closeOther()
	readProfile(streamOther, other.Record.ID, other.Record.Name)

	rolledBack := errors.New("roll back test write")
	err := service.App.RunInTransaction(func(tx core.App) error {
		record, err := tx.FindRecordById("users", first.Record.ID)
		if err != nil {
			return err
		}
		record.Set("name", "未提交")
		if err := tx.Save(record); err != nil {
			return err
		}
		return rolledBack
	})
	if !errors.Is(err, rolledBack) {
		t.Fatal(err)
	}

	update := func(name string) {
		t.Helper()
		response := call(t, handler, "/api/auth/v1/me/profile", map[string]string{"name": name}, &first)
		if response.Code != http.StatusOK {
			t.Fatalf("profile write got %d: %s", response.Code, response.Body)
		}
	}
	update("已提交")
	readProfile(streamA, first.Record.ID, "已提交")
	readProfile(streamB, first.Record.ID, "已提交")

	closeB()
	update("重连快照")
	streamB, closeReconnected := open(ctx, second)
	defer closeReconnected()
	readProfile(streamB, first.Record.ID, "重连快照")

	time.AfterFunc(150*time.Millisecond, cancelOther)
	if frame, err := streamOther.ReadString('\n'); !errors.Is(err, context.Canceled) {
		t.Fatalf("unrelated account received a frame: %q (%v)", frame, err)
	}
	cancelOther()

	if response := call(t, handler, "/api/auth/v1/me/sessions/revoke", map[string]string{"session_id": second.SessionID}, &first); response.Code != http.StatusOK {
		t.Fatalf("revoke returned %d: %s", response.Code, response.Body)
	}
	// A committed profile change wakes streams immediately for revalidation.
	update("撤销后仅当前设备可见")
	if frame, err := streamB.ReadString('\n'); err != nil || frame != "event: session.ended\n" {
		t.Fatalf("revoked connection got %q (%v)", frame, err)
	}
	if response := call(t, handler, endpoint, nil, &second); response.Code != http.StatusUnauthorized ||
		!strings.Contains(response.Body.String(), "SESSION_REVOKED") {
		t.Fatalf("revoked session reconnected: %d %s", response.Code, response.Body)
	}
}

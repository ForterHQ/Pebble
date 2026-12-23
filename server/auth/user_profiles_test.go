package auth

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"strings"
	"testing"

	"github.com/pebble/pebble/core"
)

func TestUserProfilesUseSignedDisplayProjectionAndVersions(t *testing.T) {
	s, h := testService(t)
	reader := register(t, s, h, "profile-reader@example.test")
	target := register(t, s, h, "profile-target@example.test")
	users, err := s.App.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.Fields.Add(&core.TextField{Name: "private_note"})
	if err := s.App.Save(users); err != nil {
		t.Fatal(err)
	}
	var avatar bytes.Buffer
	if err := jpeg.Encode(&avatar, image.NewRGBA(image.Rect(0, 0, 32, 32)), nil); err != nil {
		t.Fatal(err)
	}
	update := func(name string, picture []byte) {
		body := map[string]any{"name": name, "extra": map[string]any{"private_note": "secret"}}
		if picture != nil {
			body["avatar_jpeg"] = picture
		}
		if w := call(t, h, "/api/auth/v1/me/profile", body, &target); w.Code != http.StatusOK {
			t.Fatalf("save: %d %s", w.Code, w.Body)
		}
	}
	update("Original", avatar.Bytes())

	route := "/api/auth/v1/users/" + target.Record.ID
	if w := call(t, h, route, nil, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned lookup: %d", w.Code)
	}
	get := func(user *Credentials) *displayProfile {
		t.Helper()
		w := call(t, h, route, nil, user)
		var response struct{ Profile *displayProfile }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK {
			t.Fatalf("get: %d %s (%v)", w.Code, w.Body, err)
		}
		for _, private := range []string{"secret", "private_note", "account_type", "status", "email"} {
			if strings.Contains(w.Body.String(), private) {
				t.Fatalf("private field %q in %s", private, w.Body)
			}
		}
		return response.Profile
	}
	first := get(&reader)
	if first == nil || first.Name != "Original" || first.AvatarVersion == "" || first.Version == "" {
		t.Fatalf("first profile: %+v", first)
	}
	if w := call(t, h, "/"+first.AvatarPath, nil, &reader); w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("signed avatar: %d %s", w.Code, w.Body)
	}
	lookup := func(status string) {
		t.Helper()
		w := call(t, h, "/api/auth/v1/users/lookup", map[string]any{"users": []map[string]string{
			{"id": target.Record.ID, "version": first.Version},
			{"id": "zzzzzzzzzzzzzzz"},
		}}, &reader)
		var response struct {
			Users []struct {
				Status  string
				Profile *displayProfile
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK ||
			len(response.Users) != 2 || response.Users[0].Status != status || response.Users[1].Status != "unavailable" ||
			(response.Users[0].Profile != nil) != (status == "updated") {
			t.Fatalf("lookup %s: %d %s (%v)", status, w.Code, w.Body, err)
		}
	}
	lookup("unchanged")
	update("Renamed", nil)
	lookup("updated")
	next := get(&reader)
	if next == nil || next.Name != "Renamed" || next.AvatarVersion != first.AvatarVersion {
		t.Fatalf("updated profile: %+v", next)
	}

	row, err := s.App.FindRecordById("users", target.Record.ID)
	if err != nil {
		t.Fatal(err)
	}
	row.Set("account_type", "anonymous")
	if err := s.App.Save(row); err != nil {
		t.Fatal(err)
	}
	if get(&reader) != nil || get(&target) == nil {
		t.Fatal("anonymous profile must only be visible to its owner")
	}
	row.Set("status", "disabled")
	if err := s.App.Save(row); err != nil {
		t.Fatal(err)
	}
	lookup("unavailable")
	if get(&reader) != nil {
		t.Fatal("disabled profile was visible")
	}
	if w := call(t, h, "/"+first.AvatarPath, nil, &reader); w.Code != http.StatusNotFound {
		t.Fatalf("avatar remained accessible: %d", w.Code)
	}
}

package auth

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"testing"

	"github.com/pebble/pebble/core"
)

func TestSignedProfileSaveAndAvatarIsolation(t *testing.T) {
	s, h := testService(t)
	users, err := s.App.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.Fields.Add(&core.TextField{Name: "department"})
	if err := s.App.Save(users); err != nil {
		t.Fatal(err)
	}
	owner := register(t, s, h, "owner@example.test")
	other := register(t, s, h, "other@example.test")
	var picture bytes.Buffer
	if err := jpeg.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 128, 128)), nil); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"name": "新昵称", "avatar_jpeg": picture.Bytes(), "extra": map[string]any{"department": "设计"}}
	if w := call(t, h, "/api/auth/v1/me/profile", payload, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned profile save: %d", w.Code)
	}
	if w := call(t, h, "/api/auth/v1/me/profile", payload, &owner); w.Code != http.StatusOK {
		t.Fatalf("profile save: %d %s", w.Code, w.Body)
	}
	invalid := map[string]any{"name": "不能保存", "avatar_jpeg": []byte("not a jpeg")}
	if w := call(t, h, "/api/auth/v1/me/profile", invalid, &owner); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid image: %d %s", w.Code, w.Body)
	}
	w := call(t, h, "/api/auth/v1/me", nil, &owner)
	var saved User
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil || saved.Name != "新昵称" || saved.Avatar == "" || saved.Extra["department"] != "设计" {
		t.Fatalf("saved profile: %d %s (%v)", w.Code, w.Body, err)
	}
	w = call(t, h, "/api/auth/v1/me/avatar", nil, &owner)
	if _, err := jpeg.Decode(w.Body); err != nil || w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("avatar download: %d (%v)", w.Code, err)
	}
	if w := call(t, h, "/api/auth/v1/me/avatar", nil, &other); w.Code != http.StatusNotFound {
		t.Fatalf("other account received avatar: %d", w.Code)
	}
}

package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProductionAuthMethodsAllowPlainHTTP(t *testing.T) {
	s, handler := testService(t)
	s.Mode = "production"

	request := httptest.NewRequest(http.MethodGet, "http://sync.example/api/auth/v1/methods", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("expected HTTP production request to reach auth methods, got %d: %s", response.Code, response.Body)
	}
	var body struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Mode != "production" {
		t.Fatalf("expected production auth methods response, got %q", body.Mode)
	}
}

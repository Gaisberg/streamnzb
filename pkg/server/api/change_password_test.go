package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
)

func changePasswordServer(t *testing.T, mustChange bool) *Server {
	t.Helper()
	hash, err := auth.HashPassword("old-secret")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	return &Server{config: &config.Config{
		AdminUsername:           "admin",
		AdminPasswordHash:       hash,
		AdminMustChangePassword: mustChange,
		LoadedPath:              filepath.Join(t.TempDir(), "config.json"),
	}}
}

func postChangePassword(s *Server, body map[string]string) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	rr := httptest.NewRecorder()
	s.handleChangePassword(rr, adminStreamRequest(http.MethodPost, "/api/auth/change-password", raw))
	return rr
}

// The current password was only checked in the browser, so anything holding
// the admin session could replace the password outright. The server checks it
// now — except in the forced reset after a first login, where the admin has
// just proved it.
func TestChangePasswordRequiresTheCurrentPassword(t *testing.T) {
	s := changePasswordServer(t, false)
	for _, tc := range []struct {
		name string
		body map[string]string
		want int
	}{
		{"missing", map[string]string{"password": "new-secret"}, http.StatusForbidden},
		{"wrong", map[string]string{"password": "new-secret", "current_password": "guess"}, http.StatusForbidden},
		{"right", map[string]string{"password": "new-secret", "current_password": "old-secret"}, http.StatusOK},
	} {
		if rr := postChangePassword(s, tc.body); rr.Code != tc.want {
			t.Errorf("%s: status %d, want %d (%s)", tc.name, rr.Code, tc.want, rr.Body.String())
		}
	}
	if !auth.VerifyPassword("new-secret", s.adminPasswordHash()) {
		t.Fatal("the accepted change did not take effect")
	}
}

func TestForcedPasswordResetNeedsNoCurrentPassword(t *testing.T) {
	s := changePasswordServer(t, true)
	if rr := postChangePassword(s, map[string]string{"password": "new-secret"}); rr.Code != http.StatusOK {
		t.Fatalf("forced reset: status %d (%s)", rr.Code, rr.Body.String())
	}
}

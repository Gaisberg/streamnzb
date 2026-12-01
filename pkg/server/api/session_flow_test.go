package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"streamnzb/pkg/auth"
)

// The session cookie used to be the admin token itself, so logging out only
// forgot it in that browser and a copied cookie stayed valid forever. Login
// now issues a session of its own that logout and a password change end,
// while the admin token (API clients, Newznab download links) is untouched.
func TestLoginSessionsCanBeEnded(t *testing.T) {
	srv := newStreamsTestServer(t)
	hash, _ := auth.HashPassword("old-secret")
	srv.config.AdminPasswordHash = hash
	srv.sessions = auth.NewSessionStore()
	srv.streamManager.SetSessionStore(srv.sessions)
	t.Cleanup(func() { srv.streamManager.SetSessionStore(nil) })

	protected := auth.AuthMiddleware(srv.streamManager, srv.adminUsername, srv.adminToken)(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }),
	)
	withCookie := func(value string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: value})
		rr := httptest.NewRecorder()
		protected.ServeHTTP(rr, req)
		return rr
	}
	login := func() string {
		body, _ := json.Marshal(map[string]string{"username": "admin", "password": "old-secret"})
		rr := httptest.NewRecorder()
		srv.handleLogin(rr, httptest.NewRequest(http.MethodPost, "/api/login", bytes.NewReader(body)))
		if rr.Code != http.StatusOK {
			t.Fatalf("login: %d %s", rr.Code, rr.Body.String())
		}
		for _, c := range rr.Result().Cookies() {
			if c.Name == auth.SessionCookieName {
				return c.Value
			}
		}
		t.Fatal("login set no session cookie")
		return ""
	}

	first := login()
	if first == "admin-token" {
		t.Fatal("the cookie must not be the admin token")
	}
	if rr := withCookie(first); rr.Code != http.StatusNoContent {
		t.Fatalf("session cookie refused: %d", rr.Code)
	}

	// Logout ends the session server-side.
	req := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: first})
	srv.handleLogout(httptest.NewRecorder(), req)
	if rr := withCookie(first); rr.Code != http.StatusUnauthorized {
		t.Fatalf("a logged-out session still works: %d", rr.Code)
	}

	// A cookie from before sessions (the admin token) still works and is
	// swapped for a session cookie.
	rr := withCookie("admin-token")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("legacy cookie refused: %d", rr.Code)
	}
	upgraded := false
	for _, c := range rr.Result().Cookies() {
		if c.Name == auth.SessionCookieName && c.Value != "" && c.Value != "admin-token" {
			upgraded = true
		}
	}
	if !upgraded {
		t.Fatal("a legacy cookie was not swapped for a session")
	}

	// A password change ends the other browser's session, not the caller's.
	other, mine := login(), login()
	body, _ := json.Marshal(map[string]string{"password": "new-secret", "current_password": "old-secret"})
	change := adminStreamRequest(http.MethodPost, "/api/auth/change-password", body)
	change.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: mine})
	crr := httptest.NewRecorder()
	srv.handleChangePassword(crr, change)
	if crr.Code != http.StatusOK {
		t.Fatalf("change password: %d %s", crr.Code, crr.Body.String())
	}
	if rr := withCookie(other); rr.Code != http.StatusUnauthorized {
		t.Fatalf("another browser's session survived the password change: %d", rr.Code)
	}
	if rr := withCookie(mine); rr.Code != http.StatusNoContent {
		t.Fatalf("the changing browser was logged out: %d", rr.Code)
	}
}

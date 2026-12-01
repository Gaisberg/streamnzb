package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The admin cookie is SameSite=Strict, which keeps it off cross-SITE requests
// but not off a page on another port of the same host — the browser calls
// that same-site. Such a page could post to the API with the admin's cookie
// (change the password, rewrite config) or open the WebSocket and read the
// log history. Cookie-authenticated requests that change state are refused
// unless the browser says they came from this origin.
func TestAuthMiddlewareRefusesCookieRequestsFromAnotherOrigin(t *testing.T) {
	dm := newTestStreamManager(t)
	handler := AuthMiddleware(dm, func() string { return "admin" }, func() string { return "admin-token" })(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }),
	)
	send := func(method, site string, websocket bool) int {
		req := httptest.NewRequest(method, "/api/auth/change-password", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "admin-token"})
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		if websocket {
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Connection", "Upgrade")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	for _, tc := range []struct {
		name      string
		method    string
		site      string
		websocket bool
		want      int
	}{
		{"own page posts", http.MethodPost, "same-origin", false, http.StatusNoContent},
		{"script without fetch metadata", http.MethodPost, "", false, http.StatusNoContent},
		{"other port on the host posts", http.MethodPost, "same-site", false, http.StatusForbidden},
		{"other site posts", http.MethodPut, "cross-site", false, http.StatusForbidden},
		{"other port reads with GET", http.MethodGet, "same-site", false, http.StatusNoContent},
		{"other port opens the websocket", http.MethodGet, "same-site", true, http.StatusForbidden},
		{"own page opens the websocket", http.MethodGet, "same-origin", true, http.StatusNoContent},
	} {
		if got := send(tc.method, tc.site, tc.websocket); got != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, got, tc.want)
		}
	}

	// A bearer token is not attached by the browser, so it is not CSRF-able.
	req := httptest.NewRequest(http.MethodPost, "/api/config", nil)
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Errorf("bearer request: status %d, want %d", rec.Code, http.StatusNoContent)
	}
}

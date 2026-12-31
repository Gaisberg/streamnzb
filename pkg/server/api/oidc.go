package api

import (
	"net/http"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/logger"
)

// SetOIDC turns on the dashboard's OpenID Connect login. Call it before
// serving; it is not changed by a config reload.
func (s *Server) SetOIDC(o *auth.OIDC) { s.oidc = o }

// oidcHeaders gates both routes and keeps their URLs, which carry the state
// and the code, out of caches and Referer headers.
func (s *Server) oidcHeaders(w http.ResponseWriter, r *http.Request) bool {
	if s.oidc == nil {
		http.NotFound(w, r)
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	return requireMethod(w, r, http.MethodGet)
}

// oidcFailed sends the browser back to the login screen. The reason is only
// ever in the server log.
func (s *Server) oidcFailed(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, s.oidc.HomePath()+"?sso_error=1", http.StatusFound)
}

// warnOIDC logs a failure anyone can cause by starting logins: a Warn for the
// first of its kind in a minute, Debug for the repeats. reason must be one of
// auth's fixed texts, never something a request or the provider supplied.
func warnOIDC(msg, key, reason string) {
	if logger.Throttle("oidc:"+msg+":"+reason, time.Minute) {
		logger.Warn(msg, key, reason)
		return
	}
	logger.Debug(msg, key, reason)
}

func (s *Server) handleOIDCStart(w http.ResponseWriter, r *http.Request) {
	if !s.oidcHeaders(w, r) {
		return
	}
	authURL, cookie, err := s.oidc.Start()
	if err != nil {
		warnOIDC("OIDC login could not start", "err", err.Error())
		s.oidcFailed(w, r)
		return
	}
	http.SetCookie(w, cookie)
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if !s.oidcHeaders(w, r) {
		return
	}
	query := r.URL.Query()
	state := query.Get("state")
	flow, ok := s.oidc.OpenFlow(r, state)
	if !ok {
		// Debug: anyone can send this, as often as they like.
		logger.Debug("OIDC login refused: no matching login in progress (expired, already finished, or another browser)")
		s.oidcFailed(w, r)
		return
	}
	http.SetCookie(w, s.oidc.FlowCookie(state, "", -1))

	code := query.Get("code")
	if code == "" || query.Get("error") != "" {
		warnOIDC("OIDC login refused by the provider", "error", auth.OIDCErrorCode(query.Get("error")))
		s.oidcFailed(w, r)
		return
	}
	if _, err := s.oidc.Complete(r.Context(), flow, code); err != nil {
		warnOIDC("OIDC login failed", "err", err.Error())
		s.oidcFailed(w, r)
		return
	}

	// The same admin identity and session store a password login uses. Both
	// checks matter: without a store StartSession returns the admin token.
	adminToken, adminUsername := s.adminToken(), s.adminUsername()
	if adminToken == "" || s.sessions == nil {
		logger.Error("OIDC login failed: admin sessions are not available")
		s.oidcFailed(w, r)
		return
	}
	stream, err := s.streamManager.AuthenticateToken(adminToken, adminUsername, adminToken)
	if err != nil {
		logger.Error("OIDC login failed: no admin identity", "err", err)
		s.oidcFailed(w, r)
		return
	}
	session, err := s.streamManager.StartSession(stream, adminUsername)
	if err != nil {
		logger.Error("Failed to start a login session", "err", err)
		s.oidcFailed(w, r)
		return
	}
	cookie := auth.SessionCookie(r, session, auth.SessionCookieMaxAge)
	// The redirect URI is https, so say so even if the proxy does not.
	cookie.Secure = true
	http.SetCookie(w, cookie)
	logger.Debug("Signed in via OIDC")
	http.Redirect(w, r, s.oidc.HomePath(), http.StatusFound)
}

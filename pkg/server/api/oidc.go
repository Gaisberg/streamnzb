package api

import (
	"errors"
	"net/http"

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

func (s *Server) handleOIDCStart(w http.ResponseWriter, r *http.Request) {
	if !s.oidcHeaders(w, r) {
		return
	}
	authURL, cookie, err := s.oidc.Start()
	if errors.Is(err, auth.ErrOIDCBusy) {
		// Debug: anyone can cause this, as often as they like.
		logger.Debug("OIDC login refused", "err", err)
		s.oidcFailed(w, r)
		return
	}
	if err != nil {
		logger.Warn("OIDC login could not start", "err", err)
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
	binder := ""
	if cookie, err := r.Cookie(auth.OIDCFlowCookieName(state)); err == nil {
		binder = cookie.Value
	}
	flow, ok := s.oidc.Take(state, binder)
	if !ok {
		// Debug: anyone can send this, as often as they like.
		logger.Debug("OIDC login refused: no matching login in progress (expired, replayed, or another browser)")
		s.oidcFailed(w, r)
		return
	}
	http.SetCookie(w, s.oidc.FlowCookie(state, "", -1))

	code := query.Get("code")
	if code == "" || query.Get("error") != "" {
		logger.Warn("OIDC login refused by the provider", "error", auth.OIDCErrorCode(query.Get("error")))
		s.oidcFailed(w, r)
		return
	}
	if _, err := s.oidc.Complete(r.Context(), flow, code); err != nil {
		logger.Warn("OIDC login failed", "err", err)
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

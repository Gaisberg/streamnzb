package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"streamnzb/pkg/core/config"
	"strings"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/httpx"
	"streamnzb/pkg/core/logger"
)

type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type LoginResponse struct {
	Success            bool   `json:"success"`
	Token              string `json:"token,omitempty"`
	User               string `json:"user,omitempty"`
	MustChangePassword bool   `json:"must_change_password,omitempty"`
	Error              string `json:"error,omitempty"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	addr := httpx.ClientIP(r)
	wait := s.loginThrottle.begin(addr, time.Now())
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)))
		logger.Warn("Login attempt throttled", "remote", addr, "retry_after", wait)
		writeJSON(w, http.StatusTooManyRequests, LoginResponse{
			Success: false,
			Error:   "Too many failed login attempts. Try again later.",
		})
		return
	}
	defer s.loginThrottle.finish(addr)

	var req LoginRequest
	// Unauthenticated, so bounded: a username and password are a few bytes.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}

	// The username is deliberately not checked here first. Authenticate
	// compares it in constant time and verifies the password either way, so a
	// wrong username cannot be told from a wrong password by how fast the
	// rejection came back.
	adminUsername := s.adminUsername()
	stream, err := s.streamManager.Authenticate(req.Username, req.Password, adminUsername, s.adminPasswordHash(), s.adminToken())
	if err != nil {
		s.loginThrottle.recordFailure(addr, time.Now())
		writeJSON(w, http.StatusUnauthorized, LoginResponse{
			Success: false,
			Error:   "Invalid credentials",
		})
		return
	}
	s.loginThrottle.recordSuccess(addr)

	// The plaintext is only in hand here, so this is the one moment a hash
	// stored in an older format can be replaced without asking the admin to
	// retype anything.
	s.upgradeAdminPasswordHash(req.Password)

	// The cookie carries a session of its own, not the account token: logout
	// and a password change can end it without touching the admin token that
	// API clients and Newznab download links rely on. The response still
	// returns the token for API use (docs/home-assistant.md).
	sessionToken, err := s.streamManager.StartSession(stream, adminUsername)
	if err != nil {
		logger.Error("Failed to start a login session", "err", err)
		writeJSON(w, http.StatusInternalServerError, LoginResponse{Success: false, Error: "Could not start a session. Check the server log."})
		return
	}
	http.SetCookie(w, auth.SessionCookie(r, sessionToken, auth.SessionCookieMaxAge))

	var mustChangePassword bool
	if stream.Username == s.adminUsername() {
		mustChangePassword = s.adminMustChangePassword()
	}

	writeJSON(w, http.StatusOK, LoginResponse{
		Success:            true,
		Token:              stream.Token,
		User:               stream.Username,
		MustChangePassword: mustChangePassword,
	})
}

// upgradeAdminPasswordHash rewrites the stored admin password with the current
// hashing parameters when the stored one predates them — an unsalted SHA-256
// digest from before argon2id, or an argon2id hash written with weaker
// settings. It runs after a successful login because that is the only point
// where the plaintext is available; a failure to persist is logged rather than
// surfaced, since the login itself succeeded and the old hash still works.
func (s *Server) upgradeAdminPasswordHash(password string) {
	stored := s.adminPasswordHash()
	if !auth.PasswordNeedsRehash(stored) {
		return
	}

	newHash, err := auth.HashPassword(password)
	if err != nil {
		logger.Warn("Failed to rehash admin password", "err", err)
		return
	}

	// A change-password request may have landed while the hash was being
	// computed. Leave the newer value alone rather than overwriting it with a
	// hash of the older password.
	err = s.commitConfigChange(func(next *config.Config) {
		if next.AdminPasswordHash == stored {
			next.AdminPasswordHash = newHash
		}
	})
	if err != nil {
		logger.Warn("Failed to persist upgraded admin password hash", "err", err)
		return
	}
	logger.Info("Admin password hash upgraded to the current format")
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	version := "dev"
	if s.strmServer != nil {
		version = s.strmServer.Version()
	}
	out := map[string]string{"version": version}
	if s.oidc != nil {
		out["oidc_login_url"] = s.oidc.LoginURL()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAuthCheck(w http.ResponseWriter, r *http.Request) {
	// The answer names a person and can change the moment the proxy or the
	// cookie says so; a cached copy would outlive both.
	w.Header().Set("Cache-Control", "no-store")
	stream, ok := auth.StreamFromContext(r)
	cookiePresent := false
	bearerPresent := false
	authViaBearer := false
	if !ok {

		cookie, err := r.Cookie(auth.SessionCookieName)
		if err == nil && cookie != nil {
			cookiePresent = true
			stream, _, err = s.streamManager.AuthenticateCookie(cookie.Value, s.adminUsername(), s.adminToken())
			if err == nil {
				logger.Debug("Auth check authenticated", "via", "cookie")
				ok = true
			}
		}
	}

	if !ok {
		authHeader := r.Header.Get("Authorization")
		if authHeader != "" {
			bearerPresent = true
			parts := strings.SplitN(authHeader, " ", 2)
			if len(parts) == 2 && parts[0] == "Bearer" {
				var err error
				stream, err = s.streamManager.AuthenticateToken(parts[1], s.adminUsername(), s.adminToken())
				if err == nil {
					logger.Debug("Auth check authenticated", "via", "bearer")
					ok = true
					authViaBearer = true
				}
			}
		}
	}

	logger.Debug("Auth check evaluated", "ok", ok, "cookie_present", cookiePresent, "bearer_present", bearerPresent)

	if ok {
		var mustChangePassword bool
		if stream.Username == s.adminUsername() {
			mustChangePassword = s.adminMustChangePassword()
		}
		out := map[string]interface{}{
			"authenticated":        true,
			"username":             stream.Username,
			"must_change_password": mustChangePassword,
		}
		// The token is echoed only to a caller that already presented it as a
		// bearer. A request vouched for by a trusted proxy holds no token and
		// must not be handed the permanent admin one: that credential would
		// outlive the proxy's session and turn a proxy logout into nothing.
		if authViaBearer {
			out["token"] = stream.Token
		}
		if s.strmServer != nil {
			out["version"] = s.strmServer.Version()
		}
		writeJSON(w, http.StatusOK, out)
	} else {
		writeJSON(w, http.StatusUnauthorized, map[string]interface{}{
			"authenticated": false,
		})
	}
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	// End the session server-side too: clearing the cookie alone left a copy
	// of it working.
	if cookie, err := r.Cookie(auth.SessionCookieName); err == nil && cookie != nil && s.streamManager != nil {
		if err := s.streamManager.EndSession(cookie.Value); err != nil {
			logger.Warn("Failed to persist logout", "err", err)
		}
	}
	http.SetCookie(w, auth.ClearSessionCookie(r))
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r, "Forbidden", http.MethodPost) {
		return
	}
	var req struct {
		Username        string `json:"username"`
		Password        string `json:"password"`
		CurrentPassword string `json:"current_password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request"})
		return
	}
	adminUsername := s.adminUsername()
	if req.Username != "" && req.Username != adminUsername {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid username"})
		return
	}
	// The current password, checked here and not only in the browser: an
	// admin session alone must not be enough to take the account over. The
	// forced reset after a first login is the exception — the admin has just
	// proved the password by logging in, and the reset screen has no field
	// for it. A wrong guess counts against the login throttle like a login.
	if !s.adminMustChangePassword() {
		addr := httpx.ClientIP(r)
		if wait := s.loginThrottle.begin(addr, time.Now()); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)))
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many failed attempts. Try again later."})
			return
		}
		ok := auth.VerifyPassword(req.CurrentPassword, s.adminPasswordHash())
		if ok {
			s.loginThrottle.recordSuccess(addr)
		} else {
			s.loginThrottle.recordFailure(addr, time.Now())
		}
		s.loginThrottle.finish(addr)
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Current password is incorrect"})
			return
		}
	}
	if len(strings.TrimSpace(req.Password)) < 6 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Password must be at least 6 characters long"})
		return
	}
	newHash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to hash password"})
		return
	}
	// Copy, save, then swap, under the config write lock: changing the live
	// config in place before the save left the new password working until a
	// restart quietly brought the old one back when the save failed, and a
	// settings save running alongside carried the old hash forward.
	if err := s.commitConfigChange(func(next *config.Config) {
		next.AdminPasswordHash = newHash
		next.AdminMustChangePassword = false
	}); err != nil {
		logger.Error("Failed to save the new admin password", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "The new password could not be saved. Check the server log."})
		return
	}
	// A new password ends every other browser session: one opened with the
	// old password (or a stolen cookie) must not outlive it.
	keep := ""
	if cookie, err := r.Cookie(auth.SessionCookieName); err == nil && cookie != nil {
		keep = cookie.Value
	}
	if s.streamManager != nil {
		if err := s.streamManager.EndOtherAdminSessions(keep); err != nil {
			logger.Warn("Failed to persist ending other sessions", "err", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"message": "Password updated successfully",
	})
}

// commitConfigChange applies a small in-process change (not a client patch)
// to a copy of the config, saves the copy, and only then makes it live, all
// under the config write lock. The copy is shallow: change may set fields but
// must not mutate shared maps or slices.
func (s *Server) commitConfigChange(change func(next *config.Config)) error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.RLock()
	next := *s.config
	s.mu.RUnlock()
	change(&next)
	if err := next.Save(); err != nil {
		return err
	}
	s.mu.Lock()
	s.config = &next
	s.mu.Unlock()
	if s.streamManager != nil {
		s.streamManager.SetConfig(&next, nil)
	}
	return nil
}

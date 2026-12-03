package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"streamnzb/pkg/core/httpx"
)

type contextKey string

const userContextKey contextKey = "user"

// vouchedContextKey marks a stream that an outer layer — trusted-proxy auth —
// has already authenticated. AuthMiddleware skips its own checks only for
// that marker, never for any stream that merely happens to be in the
// context (the Stremio path-token router puts one there too, and that one
// must still pass the API's own credential checks as it always did).
const vouchedContextKey contextKey = "vouched"

func StreamFromContext(r *http.Request) (*Stream, bool) {
	stream, ok := r.Context().Value(userContextKey).(*Stream)
	return stream, ok
}

// ContextWithStream stores the authenticated stream in the context.
func ContextWithStream(ctx context.Context, stream *Stream) context.Context {
	return context.WithValue(ctx, userContextKey, stream)
}

// ContextWithVouchedStream stores a stream that an outer authentication
// layer has settled, and marks it so AuthMiddleware honours it.
func ContextWithVouchedStream(ctx context.Context, stream *Stream) context.Context {
	return context.WithValue(ContextWithStream(ctx, stream), vouchedContextKey, true)
}

// VouchedFromContext reports whether the stream in the context was placed
// there by ContextWithVouchedStream.
func VouchedFromContext(ctx context.Context) bool {
	v, _ := ctx.Value(vouchedContextKey).(bool)
	return v
}

func AuthMiddleware(streamManager *StreamManager, getAdminUsername, getAdminToken func() string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// An outer layer — trusted-proxy auth — may already have settled
			// who this is. Its word stands; the credential checks below are
			// for requests nobody has vouched for yet. Only the vouched
			// marker counts: a stream set by the path-token router is not a
			// credential for the API and goes through the checks as before.
			if _, ok := StreamFromContext(r); ok && VouchedFromContext(r.Context()) {
				next.ServeHTTP(w, r)
				return
			}
			adminUsername := ""
			if getAdminUsername != nil {
				adminUsername = getAdminUsername()
			}
			adminToken := ""
			if getAdminToken != nil {
				adminToken = getAdminToken()
			}
			var stream *Stream
			var err error

			cookie, err := r.Cookie(SessionCookieName)
			if err == nil && cookie != nil {
				var legacy bool
				stream, legacy, err = streamManager.AuthenticateCookie(cookie.Value, adminUsername, adminToken)
				if err == nil {
					if !cookieRequestFromOwnOrigin(r) {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusForbidden)
						json.NewEncoder(w).Encode(map[string]string{"error": "Cross-origin request refused"})
						return
					}
					// A cookie from before sessions carries the account token
					// itself; swap it for a session so the next logout ends it.
					if legacy {
						if token, startErr := streamManager.StartSession(stream, adminUsername); startErr == nil && token != cookie.Value {
							http.SetCookie(w, SessionCookie(r, token, SessionCookieMaxAge))
						}
					}
					ctx := context.WithValue(r.Context(), userContextKey, stream)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
				// Cookie present but invalid (e.g. after container restart with a new token).
				// Clear it so the browser doesn't keep sending a stale credential.
				http.SetCookie(w, ClearSessionCookie(r))
			}

			authHeader := r.Header.Get("Authorization")
			if authHeader != "" {
				parts := strings.SplitN(authHeader, " ", 2)
				if len(parts) == 2 && parts[0] == "Bearer" {
					token := parts[1]
					stream, err = streamManager.AuthenticateToken(token, adminUsername, adminToken)
					if err == nil {
						ctx := context.WithValue(r.Context(), userContextKey, stream)
						next.ServeHTTP(w, r.WithContext(ctx))
						return
					}
				}
			}

			token := r.URL.Query().Get("token")
			if token != "" {
				stream, err = streamManager.AuthenticateToken(token, adminUsername, adminToken)
				if err == nil {
					ctx := context.WithValue(r.Context(), userContextKey, stream)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{
				"error": "Unauthorized",
			})
		})
	}
}

// StreamAuthMiddleware authenticates stream requests using the shared stream manager.
func StreamAuthMiddleware(streamManager *StreamManager, getAdminUsername, getAdminToken func() string) func(http.Handler) http.Handler {
	return AuthMiddleware(streamManager, getAdminUsername, getAdminToken)
}

// cookieRequestFromOwnOrigin is the CSRF check for the session cookie. The
// cookie is SameSite=Strict, which keeps it off cross-site requests but not
// off a page on another port of the same host: the browser counts that as the
// same site and attaches the cookie. So a request that changes state, and the
// WebSocket handshake (its stream of stats and log history is readable by
// whichever page opened it), must also be one the browser itself marks
// same-origin or a direct navigation.
//
// Sec-Fetch-Site rather than an Origin/Host comparison: a reverse proxy that
// rewrites Host would make the dashboard's own requests look foreign, while
// the browser's same-origin verdict survives any proxy. A request without the
// header is not a modern browser's (they all send it) — a script — and is
// allowed, as the bearer and token paths are.
func cookieRequestFromOwnOrigin(r *http.Request) bool {
	if !httpx.IsWebSocketHandshake(r) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return true
		}
	}
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "", "same-origin", "none":
		return true
	default:
		return false
	}
}

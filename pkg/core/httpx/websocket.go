package httpx

import (
	"net/http"
	"strings"
)

// IsWebSocketHandshake reports whether the request asks to upgrade to a
// WebSocket, which is the one GET whose response a cross-origin page can read
// (WebSockets are not subject to CORS).
func IsWebSocketHandshake(r *http.Request) bool {
	return headerHasToken(r.Header.Get("Upgrade"), "websocket") && headerHasToken(r.Header.Get("Connection"), "upgrade")
}

// headerHasToken reports whether a comma-separated header value lists the
// token, case-insensitively. Both Upgrade and Connection are token lists
// ("websocket, h2c"; "keep-alive, Upgrade"), so neither side is compared as
// a whole string.
func headerHasToken(value, want string) bool {
	for _, token := range strings.Split(value, ",") {
		if strings.EqualFold(strings.TrimSpace(token), want) {
			return true
		}
	}
	return false
}

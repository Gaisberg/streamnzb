package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/httpx"
	"streamnzb/pkg/core/logger"
)

// Quick Connect, the admin half: the admin types the code a Jellyfin client is
// showing, sees what that client says it is, and approves it for one stream.
// The client's half is in pkg/server/jellyfin; auth.QuickConnect is the state
// between them.
//
// Both calls are POSTs with the code in the body. A GET would carry it in a
// URL, where it would reach access logs, and would skip the same-origin check
// the session cookie gets on state-changing requests.

// SetQuickConnect shares the pending-request store with the Jellyfin server.
func (s *Server) SetQuickConnect(q *auth.QuickConnect) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quickConnect = q
}

// quickConnectCode accepts what a client displays: six digits.
func quickConnectCode(raw string) (string, bool) {
	code := strings.TrimSpace(raw)
	if len(code) != 6 {
		return "", false
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return code, true
}

// quickConnectGate runs what both calls share: the admin gate, the throttle
// on failed codes, and the store. It returns the address to record the outcome
// against, and ok false once the response has been written. A stream's token
// or password gets no further than the admin gate.
func (s *Server) quickConnectGate(w http.ResponseWriter, r *http.Request) (store *auth.QuickConnect, addr string, ok bool) {
	// Whether a request is pending or approved changes by the second, and a
	// lookup names the device behind a code: none of it belongs in a cache.
	w.Header().Set("Cache-Control", "no-store")
	if !s.requireAdmin(w, r, "Only admin can authorize a Jellyfin sign-in", http.MethodPost) {
		return nil, "", false
	}
	s.mu.RLock()
	store = s.quickConnect
	s.mu.RUnlock()
	if store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "Quick Connect is not available")
		return nil, "", false
	}
	addr = httpx.ClientIP(r)
	if wait := s.quickConnectThrottle.begin(addr, time.Now()); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)))
		writeJSONError(w, http.StatusTooManyRequests, "Too many attempts. Try again shortly.")
		return nil, "", false
	}
	return store, addr, true
}

// handleQuickConnectLookup answers what the client behind a code reported
// about itself. That is whatever the client sent, not something checked, and
// the response says so by naming it "reported". It carries the request's id,
// which approval must send back, and neither the client's secret nor any
// token.
func (s *Server) handleQuickConnectLookup(w http.ResponseWriter, r *http.Request) {
	store, addr, ok := s.quickConnectGate(w, r)
	if !ok {
		return
	}
	defer s.quickConnectThrottle.finish(addr)
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	code, valid := quickConnectCode(req.Code)
	if !valid {
		writeJSONError(w, http.StatusBadRequest, "Enter the six-digit code shown on the device")
		return
	}
	pending, found := store.Pending(code)
	if !found {
		s.quickConnectThrottle.recordFailure(addr, time.Now())
		writeJSONError(w, http.StatusNotFound, "No pending request has that code. It may have expired; ask the device for a new one.")
		return
	}
	s.quickConnectThrottle.recordSuccess(addr)
	writeJSON(w, http.StatusOK, map[string]any{
		"request_id": pending.ID,
		"reported": map[string]string{
			"client":    pending.Device.Client,
			"device":    pending.Device.Device,
			"device_id": pending.Device.DeviceID,
			"version":   pending.Device.Version,
		},
	})
}

// handleQuickConnectApprove lets the request the admin looked at, and only
// that one, sign in as a stream. What it is given is the stream's token as it
// is now; the Jellyfin server checks it again when the client redeems.
func (s *Server) handleQuickConnectApprove(w http.ResponseWriter, r *http.Request) {
	store, addr, ok := s.quickConnectGate(w, r)
	if !ok {
		return
	}
	defer s.quickConnectThrottle.finish(addr)
	var req struct {
		Code      string `json:"code"`
		RequestID string `json:"request_id"`
		Stream    string `json:"stream"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request")
		return
	}
	code, valid := quickConnectCode(req.Code)
	if !valid || req.RequestID == "" {
		writeJSONError(w, http.StatusBadRequest, "Look the code up first")
		return
	}
	// The admin is an identity, not a stream: it has nothing to play, and
	// the Jellyfin side refuses it too. Said here so the admin is told.
	if admin := s.adminUsername(); strings.EqualFold(strings.TrimSpace(req.Stream), admin) {
		writeJSONError(w, http.StatusBadRequest, "The admin account cannot sign in to Jellyfin; choose a stream")
		return
	}
	// GetAllStreams copies each stream under the manager's lock, so the token
	// is read without racing a regeneration the way a pointer from GetStream
	// would be.
	var token string
	for _, st := range s.streamManager.GetAllStreams() {
		if st.Username == req.Stream {
			token = st.Token
			break
		}
	}
	if token == "" {
		writeJSONError(w, http.StatusNotFound, "Stream not found")
		return
	}
	approved, err := store.Approve(code, req.RequestID, token)
	if err != nil {
		// The one way approval fails: the request is gone, taken, or another
		// device's by now. A wrong guess counts like an unknown code.
		s.quickConnectThrottle.recordFailure(addr, time.Now())
		writeJSONError(w, http.StatusNotFound, "That request has expired or was already approved. Ask the device for a new code.")
		return
	}
	s.quickConnectThrottle.recordSuccess(addr)
	logger.Info("Jellyfin Quick Connect approved", "stream", req.Stream, "client", approved.Device.Client, "device", approved.Device.Device)
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

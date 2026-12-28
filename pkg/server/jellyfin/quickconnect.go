package jellyfin

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/httpx"
	"streamnzb/pkg/core/logger"
)

// Quick Connect, the client half. The client initiates, shows the code, and
// polls Connect with its secret until the dashboard admin approves the code
// for a stream; it then trades the secret for a sign-in. The admin half is in
// pkg/server/api, and the state they share is auth.QuickConnect.
//
// The poll carries the secret in the query, as Jellyfin's protocol has it, so
// it is redacted from this server's log (redactedQuery) but can show in a
// reverse proxy's access log. The secret is a temporary bearer credential:
// once the request is approved, whoever holds it can redeem it, once, within
// the request's ten minutes.

// quickConnectResult is Jellyfin's QuickConnectResult.
type quickConnectResult struct {
	Authenticated bool   `json:"Authenticated"`
	Secret        string `json:"Secret"`
	Code          string `json:"Code"`
	DeviceID      string `json:"DeviceId"`
	DeviceName    string `json:"DeviceName"`
	AppName       string `json:"AppName"`
	AppVersion    string `json:"AppVersion"`
	DateAdded     string `json:"DateAdded"`
}

func quickConnectResultOf(secret string, r auth.QuickConnectRequest) quickConnectResult {
	return quickConnectResult{
		Authenticated: r.Approved,
		Secret:        secret,
		Code:          r.Code,
		DeviceID:      r.Device.DeviceID,
		DeviceName:    r.Device.Device,
		AppName:       r.Device.Client,
		AppVersion:    r.Device.Version,
		DateAdded:     jellyfinTime(r.Added),
	}
}

// handleQuickConnectInitiate serves POST /QuickConnect/Initiate.
func (s *Server) handleQuickConnectInitiate(w http.ResponseWriter, rq *request) {
	w.Header().Set("Cache-Control", "no-store") // carries the secret
	if s.opts.QuickConnect == nil {
		http.Error(w, "Quick Connect is not active on this server.", http.StatusUnauthorized)
		return
	}
	client := clientOf(rq)
	secret, req, err := s.opts.QuickConnect.Initiate(
		auth.QuickConnectDevice{Client: client.Client, Device: client.Device, DeviceID: client.DeviceID, Version: client.Version},
		httpx.ClientIP(rq.Request))
	switch {
	case errors.Is(err, auth.ErrQuickConnectRate):
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Too many Quick Connect requests. Try again in a minute.", http.StatusTooManyRequests)
		return
	case err != nil:
		if !errors.Is(err, auth.ErrQuickConnectFull) {
			logger.Error("Jellyfin Quick Connect request failed", "err", err)
		}
		http.Error(w, "Quick Connect is busy. Try again shortly.", http.StatusServiceUnavailable)
		return
	}
	logger.Info("Jellyfin Quick Connect requested", "client", req.Device.Client, "device", req.Device.Device, "remote", rq.RemoteAddr)
	writeJSON(w, http.StatusOK, quickConnectResultOf(secret, req))
}

// handleQuickConnectConnect serves GET /QuickConnect/Connect, the client's poll.
func (s *Server) handleQuickConnectConnect(w http.ResponseWriter, rq *request) {
	w.Header().Set("Cache-Control", "no-store") // carries the secret, and flips on approval
	if s.opts.QuickConnect == nil {
		http.Error(w, "Quick Connect is not active on this server.", http.StatusUnauthorized)
		return
	}
	secret := rq.param("secret")
	req, ok := s.opts.QuickConnect.Status(secret)
	if !ok {
		http.Error(w, "Unknown secret", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, quickConnectResultOf(secret, req))
}

// handleAuthenticateWithQuickConnect serves POST /Users/AuthenticateWithQuickConnect.
//
// What the admin approved was a stream token. It is checked again here, as any
// token is, rather than trusted: a stream renamed since keeps its token and
// signs in, while one deleted, recreated or given a new token does not. The
// device id is not compared with the one that initiated — clients are free to
// use another for the sign-in.
func (s *Server) handleAuthenticateWithQuickConnect(w http.ResponseWriter, rq *request) {
	w.Header().Set("Cache-Control", "no-store") // carries the stream token
	if s.opts.QuickConnect == nil || s.opts.Streams == nil {
		http.Error(w, "Quick Connect is not active on this server.", http.StatusUnauthorized)
		return
	}
	var body struct {
		Secret string `json:"Secret"`
	}
	raw, err := io.ReadAll(io.LimitReader(rq.Body, 64<<10))
	if err != nil || json.Unmarshal(raw, &body) != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	token, ok := s.opts.QuickConnect.Redeem(strings.TrimSpace(body.Secret))
	if !ok {
		logger.Warn("Jellyfin Quick Connect sign-in rejected", "reason", "unknown, expired or unapproved request", "remote", rq.RemoteAddr)
		w.WriteHeader(http.StatusNotFound) // as Jellyfin; clients read 401 as Quick Connect being off
		return
	}
	adminUser, _, adminToken := s.admin()
	// AuthenticateToken settles whether the token is still good; what it
	// returns is the live stream, which a rename rewrites in place while the
	// user and session below are being built from it. They are built from a
	// locked copy instead, so both name the same stream. AuthenticateToken
	// answers as the admin for the admin's token, even when a hand-edited config
	// gives a regular stream the same one, and that stream's copy would then
	// carry it out: so the admin's token is refused outright.
	_, err = s.opts.Streams.AuthenticateToken(token, adminUser, adminToken)
	stream, found := s.streamCopy(token)
	if err != nil || !found ||
		(adminToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(adminToken)) == 1) ||
		(adminUser != "" && strings.EqualFold(stream.Username, adminUser)) {
		logger.Warn("Jellyfin Quick Connect sign-in rejected", "reason", "the approved stream credential is no longer valid", "remote", rq.RemoteAddr)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	client := clientOf(rq)
	logger.Info("Jellyfin Quick Connect sign-in", "stream", stream.Username, "client", client.Client, "device", client.Device)
	writeJSON(w, http.StatusOK, authenticationResult{
		User:        s.userDto(stream),
		SessionInfo: s.sessionInfo(rq, stream, client),
		AccessToken: stream.Token,
		ServerID:    s.serverID(),
	})
}

// streamCopy is the stream holding token, as a copy taken under the stream
// manager's lock. A token that no stream holds any longer — regenerated, or its
// stream deleted — finds none.
func (s *Server) streamCopy(token string) (*auth.Stream, bool) {
	for _, st := range s.opts.Streams.GetAllStreams() {
		if subtle.ConstantTimeCompare([]byte(st.Token), []byte(token)) == 1 {
			return &st, true
		}
	}
	return nil, false
}

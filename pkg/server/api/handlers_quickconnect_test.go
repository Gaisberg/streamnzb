package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"streamnzb/pkg/auth"
)

func quickConnectServer(t *testing.T) (*Server, *auth.QuickConnect) {
	t.Helper()
	srv := newStreamsTestServer(t)
	srv.quickConnect = &auth.QuickConnect{}
	return srv, srv.quickConnect
}

func initiateRequest(t *testing.T, qc *auth.QuickConnect, source string) (string, auth.QuickConnectRequest) {
	t.Helper()
	secret, req, err := qc.Initiate(auth.QuickConnectDevice{Client: "Findroid", Device: "Pixel 8", DeviceID: "px-1", Version: "0.15"}, source)
	if err != nil {
		t.Fatal(err)
	}
	return secret, req
}

func jsonBody(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func call(h http.HandlerFunc, req *http.Request) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h(rr, req)
	return rr
}

const (
	lookupPath  = "/api/jellyfin/quick-connect/lookup"
	approvePath = "/api/jellyfin/quick-connect/approve"
)

func TestQuickConnectLookupAndApprove(t *testing.T) {
	srv, qc := quickConnectServer(t)
	secret, req := initiateRequest(t, qc, "10.0.0.9")

	rr := call(srv.handleQuickConnectLookup, adminStreamRequest(http.MethodPost, lookupPath, jsonBody(t, map[string]any{"code": " " + req.Code + " "})))
	if rr.Code != http.StatusOK {
		t.Fatalf("lookup: %d %s", rr.Code, rr.Body.String())
	}
	var looked struct {
		RequestID string            `json:"request_id"`
		Reported  map[string]string `json:"reported"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &looked); err != nil {
		t.Fatal(err)
	}
	if looked.RequestID != req.ID || looked.Reported["client"] != "Findroid" || looked.Reported["device"] != "Pixel 8" ||
		looked.Reported["device_id"] != "px-1" || looked.Reported["version"] != "0.15" {
		t.Fatalf("lookup: %+v", looked)
	}
	// Only what the panel shows is sent: expiry is the server's business.
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(rr.Body.Bytes(), &fields)
	if len(fields) != 2 || fields["request_id"] == nil || fields["reported"] == nil {
		t.Fatalf("lookup fields: %s", rr.Body.String())
	}
	// What the admin's browser is shown is never what redeems the request.
	if strings.Contains(rr.Body.String(), secret) || strings.Contains(rr.Body.String(), "token-1") {
		t.Fatalf("lookup leaked a credential: %s", rr.Body.String())
	}
	if _, ok := qc.Pending(req.Code); !ok {
		t.Fatal("a lookup changed the request")
	}

	rr = call(srv.handleQuickConnectApprove, adminStreamRequest(http.MethodPost, approvePath,
		jsonBody(t, map[string]any{"code": req.Code, "request_id": looked.RequestID, "stream": "stream1"})))
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "token-1") {
		t.Fatalf("approve: %d %s", rr.Code, rr.Body.String())
	}
	// The client now trades its secret for the stream's token, once.
	if tok, ok := qc.Redeem(secret); !ok || tok != "token-1" {
		t.Fatalf("redeem = %q, %v", tok, ok)
	}
	if _, ok := qc.Redeem(secret); ok {
		t.Fatal("redeemed twice")
	}

	// An approved or spent request cannot be looked up or approved again.
	rr = call(srv.handleQuickConnectLookup, adminStreamRequest(http.MethodPost, lookupPath, jsonBody(t, map[string]any{"code": req.Code})))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("lookup of a spent request: %d", rr.Code)
	}
}

// The admin approves what the admin looked at. If that request is gone and its
// code belongs to another device, the id no longer matches and nothing is
// approved: the new device stays pending.
func TestQuickConnectApproveNamesTheRequestLookedAt(t *testing.T) {
	srv, qc := quickConnectServer(t)
	secret, req := initiateRequest(t, qc, "a")

	for name, id := range map[string]string{"another request's id": req.ID + "0", "no id": ""} {
		rr := call(srv.handleQuickConnectApprove, adminStreamRequest(http.MethodPost, approvePath,
			jsonBody(t, map[string]any{"code": req.Code, "request_id": id, "stream": "stream1"})))
		if rr.Code != http.StatusNotFound && rr.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", name, rr.Code)
		}
	}
	if _, ok := qc.Redeem(secret); ok {
		t.Fatal("a mismatched approval authorized the request")
	}
	if _, ok := qc.Pending(req.Code); !ok {
		t.Fatal("a mismatched approval consumed the request")
	}
}

func TestQuickConnectApproveRefusesWhatIsNotAStream(t *testing.T) {
	srv, qc := quickConnectServer(t)
	secret, req := initiateRequest(t, qc, "a")
	for name, stream := range map[string]string{"the admin": "admin", "the admin in another case": "ADMIN", "an unknown stream": "ghost", "no stream": ""} {
		rr := call(srv.handleQuickConnectApprove, adminStreamRequest(http.MethodPost, approvePath,
			jsonBody(t, map[string]any{"code": req.Code, "request_id": req.ID, "stream": stream})))
		if rr.Code != http.StatusBadRequest && rr.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", name, rr.Code, rr.Body.String())
		}
	}
	if _, ok := qc.Redeem(secret); ok {
		t.Fatal("a refused approval authorized the request")
	}
	if _, ok := qc.Pending(req.Code); !ok {
		t.Fatal("a refused approval spent the request")
	}
	// A stream deleted after the admin looked is not approvable either.
	if err := srv.streamManager.DeleteStream("stream1"); err != nil {
		t.Fatal(err)
	}
	rr := call(srv.handleQuickConnectApprove, adminStreamRequest(http.MethodPost, approvePath,
		jsonBody(t, map[string]any{"code": req.Code, "request_id": req.ID, "stream": "stream1"})))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("deleted stream: %d", rr.Code)
	}
}

// A stream's credential signs a media client in; it must never approve one.
// A stream's credential signs a media client in; it must never approve one.
func TestQuickConnectApprovalNeedsTheAdmin(t *testing.T) {
	srv, qc := quickConnectServer(t)
	secret, req := initiateRequest(t, qc, "a")
	body := jsonBody(t, map[string]any{"code": req.Code, "request_id": req.ID, "stream": "stream1"})
	post := func(path string) *http.Request {
		return httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	}
	asStream := func(path string) *http.Request {
		r := post(path)
		return r.WithContext(auth.ContextWithStream(r.Context(), &auth.Stream{Username: "phone", Token: "phone-token"}))
	}

	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		request *http.Request
	}{
		"lookup by a stream":  {srv.handleQuickConnectLookup, asStream(lookupPath)},
		"approve by a stream": {srv.handleQuickConnectApprove, asStream(approvePath)},
		"lookup, anonymous":   {srv.handleQuickConnectLookup, post(lookupPath)},
		"approve, anonymous":  {srv.handleQuickConnectApprove, post(approvePath)},
	} {
		if rr := call(tc.handler, tc.request); rr.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, rr.Code)
		}
	}
	if _, ok := qc.Redeem(secret); ok {
		t.Fatal("a non-admin authorized a request")
	}
	if _, ok := qc.Pending(req.Code); !ok {
		t.Fatal("a non-admin consumed the request")
	}
}

func TestQuickConnectRejectsMalformedRequests(t *testing.T) {
	srv, qc := quickConnectServer(t)
	_, req := initiateRequest(t, qc, "a")
	for _, code := range []string{"", "12345", "1234567", "12345a", "١٢٣٤٥٦", "12 456"} {
		rr := call(srv.handleQuickConnectLookup, adminStreamRequest(http.MethodPost, lookupPath, jsonBody(t, map[string]any{"code": code})))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("code %q: %d", code, rr.Code)
		}
	}
	if rr := call(srv.handleQuickConnectLookup, adminStreamRequest(http.MethodPost, lookupPath, []byte("{"))); rr.Code != http.StatusBadRequest {
		t.Errorf("bad json: %d", rr.Code)
	}
	if rr := call(srv.handleQuickConnectLookup, adminStreamRequest(http.MethodPost, lookupPath, bytes.Repeat([]byte(" "), 8<<10))); rr.Code != http.StatusBadRequest {
		t.Errorf("oversized body: %d", rr.Code)
	}
	for _, h := range []http.HandlerFunc{srv.handleQuickConnectLookup, srv.handleQuickConnectApprove} {
		if rr := call(h, adminStreamRequest(http.MethodGet, lookupPath+"?code="+req.Code, nil)); rr.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET: %d", rr.Code)
		}
	}
	// Malformed input is not a failed guess, so it never builds up a delay.
	for range 10 {
		call(srv.handleQuickConnectLookup, adminStreamRequest(http.MethodPost, lookupPath, jsonBody(t, map[string]any{"code": "abc"})))
	}
	if rr := call(srv.handleQuickConnectLookup, adminStreamRequest(http.MethodPost, lookupPath, jsonBody(t, map[string]any{"code": req.Code}))); rr.Code != http.StatusOK {
		t.Fatalf("lookup after malformed input: %d", rr.Code)
	}
	srv.quickConnect = nil
	if rr := call(srv.handleQuickConnectLookup, adminStreamRequest(http.MethodPost, lookupPath, jsonBody(t, map[string]any{"code": req.Code}))); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("no store: %d", rr.Code)
	}
}

// Codes that match nothing back off, so the code space cannot be walked. The
// backoff is its own, apart from the admin login's.
func TestQuickConnectBacksOffFailedCodes(t *testing.T) {
	srv, qc := quickConnectServer(t)
	_, req := initiateRequest(t, qc, "a")
	missing := "000000" // the only request is req, so any other code matches nothing
	if req.Code == missing {
		missing = "000001"
	}
	miss := func() *httptest.ResponseRecorder {
		return call(srv.handleQuickConnectLookup, adminStreamRequest(http.MethodPost, lookupPath, jsonBody(t, map[string]any{"code": missing})))
	}
	for i := range loginFreeAttempts {
		if rr := miss(); rr.Code != http.StatusNotFound {
			t.Fatalf("miss %d: %d", i, rr.Code)
		}
	}
	rr := miss()
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("after %d misses: %d %v", loginFreeAttempts, rr.Code, rr.Header())
	}
	// Even the right code waits, and so does an approval.
	if rr := call(srv.handleQuickConnectLookup, adminStreamRequest(http.MethodPost, lookupPath, jsonBody(t, map[string]any{"code": req.Code}))); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("lookup during backoff: %d", rr.Code)
	}
	if rr := call(srv.handleQuickConnectApprove, adminStreamRequest(http.MethodPost, approvePath,
		jsonBody(t, map[string]any{"code": req.Code, "request_id": req.ID, "stream": "stream1"}))); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("approve during backoff: %d", rr.Code)
	}
	if wait := srv.loginThrottle.retryAfter("192.0.2.1", time.Now()); wait != 0 {
		t.Fatalf("mistyped codes delayed the admin login by %v", wait)
	}
	if _, ok := qc.Pending(req.Code); !ok {
		t.Fatal("throttled calls changed the request")
	}
}

// Through the real routes and middleware: the session cookie is admin only on
// requests the browser marks same-origin, and a stream's token is no way in.
func TestQuickConnectRoutesAreAuthenticatedAndSameOrigin(t *testing.T) {
	srv, qc := quickConnectServer(t)
	hash, _ := auth.HashPassword("secret-pw")
	srv.config.AdminPasswordHash = hash
	srv.sessions = auth.NewSessionStore()
	srv.streamManager.SetSessionStore(srv.sessions)
	t.Cleanup(func() { srv.streamManager.SetSessionStore(nil) })

	login := httptest.NewRecorder()
	srv.handleLogin(login, httptest.NewRequest(http.MethodPost, "/api/login", bytes.NewReader(jsonBody(t, map[string]string{"username": "admin", "password": "secret-pw"}))))
	var cookie *http.Cookie
	for _, c := range login.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatalf("login set no session cookie: %d", login.Code)
	}

	_, req := initiateRequest(t, qc, "a")
	handler := srv.Handler()
	post := func(path string, mutate func(*http.Request)) int {
		r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(jsonBody(t, map[string]any{"code": req.Code, "request_id": req.ID, "stream": "stream1"})))
		mutate(r)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, r)
		return rr.Code
	}

	for _, path := range []string{lookupPath, approvePath} {
		for name, tc := range map[string]struct {
			mutate func(*http.Request)
			want   int
		}{
			"no credentials":             {func(*http.Request) {}, http.StatusUnauthorized},
			"stream token as bearer":     {func(r *http.Request) { r.Header.Set("Authorization", "Bearer token-1") }, http.StatusForbidden},
			"stream token as query":      {func(r *http.Request) { r.URL.RawQuery = "token=token-1" }, http.StatusForbidden},
			"session cookie, cross-site": {func(r *http.Request) { r.AddCookie(cookie); r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
			"session cookie, same-site":  {func(r *http.Request) { r.AddCookie(cookie); r.Header.Set("Sec-Fetch-Site", "same-site") }, http.StatusForbidden},
		} {
			if got := post(path, tc.mutate); got != tc.want {
				t.Errorf("%s, %s: %d, want %d", path, name, got, tc.want)
			}
		}
	}
	// Nothing above reached the store.
	if got, ok := qc.Pending(req.Code); !ok || got.Approved {
		t.Fatalf("a refused call changed the request: %+v", got)
	}

	if got := post(lookupPath, func(r *http.Request) { r.AddCookie(cookie); r.Header.Set("Sec-Fetch-Site", "same-origin") }); got != http.StatusOK {
		t.Fatalf("lookup from the dashboard: %d", got)
	}
	if got := post(approvePath, func(r *http.Request) { r.Header.Set("Authorization", "Bearer admin-token") }); got != http.StatusOK {
		t.Fatalf("approve with the admin token: %d", got)
	}
	if _, ok := qc.Pending(req.Code); ok {
		t.Fatal("the request is still waiting for approval")
	}
}

// The admin is an identity, not a stream. Should the configured admin name
// ever coincide with a stream's, approving it would sign a client in as the
// admin, so the name is refused whatever the stream manager would answer.
func TestQuickConnectNeverApprovesTheAdminIdentity(t *testing.T) {
	srv, qc := quickConnectServer(t)
	srv.config.AdminUsername = "stream1"
	secret, req := initiateRequest(t, qc, "a")

	r := httptest.NewRequest(http.MethodPost, approvePath, bytes.NewReader(jsonBody(t, map[string]any{"code": req.Code, "request_id": req.ID, "stream": "stream1"})))
	r = r.WithContext(auth.ContextWithStream(r.Context(), &auth.Stream{Username: "stream1", Token: "admin-token"}))
	if rr := call(srv.handleQuickConnectApprove, r); rr.Code != http.StatusBadRequest {
		t.Fatalf("approving the admin's name: %d %s", rr.Code, rr.Body.String())
	}
	if _, ok := qc.Redeem(secret); ok {
		t.Fatal("the admin identity was approved")
	}
}

// Lookup and approval answer with who is asking to sign in and whether they
// may, so no answer, refusals included, is left for a cache to keep.
func TestQuickConnectAnswersAreNotCached(t *testing.T) {
	srv, qc := quickConnectServer(t)
	_, req := initiateRequest(t, qc, "a")
	lookup := func(code string) *http.Request {
		return adminStreamRequest(http.MethodPost, lookupPath, jsonBody(t, map[string]any{"code": code}))
	}
	approve := func(id string) *http.Request {
		return adminStreamRequest(http.MethodPost, approvePath, jsonBody(t, map[string]any{"code": req.Code, "request_id": id, "stream": "stream1"}))
	}
	missing := "000000" // the only request is req, so any other code matches nothing
	if req.Code == missing {
		missing = "000001"
	}
	// In order: the approval at the end spends the request the lookup finds.
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		request *http.Request
		status  int
	}{
		{"lookup found", srv.handleQuickConnectLookup, lookup(req.Code), http.StatusOK},
		{"lookup malformed", srv.handleQuickConnectLookup, lookup("12"), http.StatusBadRequest},
		{"lookup not found", srv.handleQuickConnectLookup, lookup(missing), http.StatusNotFound},
		{"lookup, not admin", srv.handleQuickConnectLookup, deviceStreamRequest(http.MethodPost, lookupPath), http.StatusForbidden},
		{"approve refused", srv.handleQuickConnectApprove, approve("not-the-id"), http.StatusNotFound},
		{"approve", srv.handleQuickConnectApprove, approve(req.ID), http.StatusOK},
	} {
		rr := call(tc.handler, tc.request)
		if rr.Code != tc.status || rr.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d, Cache-Control %q", tc.name, rr.Code, rr.Header().Get("Cache-Control"))
		}
	}
}

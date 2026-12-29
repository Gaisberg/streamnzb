package api

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
	"golang.org/x/oauth2"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/env"
	"streamnzb/pkg/core/logger"
)

const oidcTestCallback = "https://nzb.example.com/api/auth/oidc/callback"

type oidcTest struct {
	t        *testing.T
	s        *Server
	provider *httptest.Server
	groups   []string
	subject  string
	nonce    string // of the last login begun

	codes      sync.Map // code -> the authorization request it answers
	tokenCalls atomic.Int32
	tokenFails atomic.Int32 // status to fail the token endpoint with
	issued     int
}

// newOIDCTest is a server with sessions and a password login, pointed at a
// mock provider. The protocol checks are covered in pkg/auth.
func newOIDCTest(t *testing.T) *oidcTest {
	t.Helper()
	s := newStreamsTestServer(t)
	hash, _ := auth.HashPassword("old-secret")
	s.config.AdminPasswordHash = hash
	s.sessions = auth.NewSessionStore()
	s.streamManager.SetSessionStore(s.sessions)
	t.Cleanup(func() { s.streamManager.SetSessionStore(nil) })

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	o := &oidcTest{t: t, s: s, groups: []string{"nzb-admins"}, subject: "subject-1"}
	keys := &oidctest.Server{PublicKeys: []oidctest.PublicKey{{PublicKey: key.Public(), KeyID: "k", Algorithm: oidc.RS256}}}
	o.provider = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := o.provider.URL
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": base, "authorization_endpoint": base + "/auth",
				"token_endpoint": base + "/token", "jwks_uri": base + "/keys",
			})
		case "/keys":
			keys.ServeHTTP(w, r)
		case "/token":
			o.tokenCalls.Add(1)
			if status := o.tokenFails.Load(); status != 0 {
				w.WriteHeader(int(status))
				return
			}
			// As a provider must: a code works once, and only with the
			// verifier of the login it was issued for.
			issued, ok := o.codes.LoadAndDelete(r.PostFormValue("code"))
			request, _ := issued.(url.Values)
			if !ok || oauth2.S256ChallengeFromVerifier(r.PostFormValue("code_verifier")) != request.Get("code_challenge") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			claims, _ := json.Marshal(map[string]any{
				"iss": base, "aud": "streamnzb", "sub": o.subject, "nonce": request.Get("nonce"),
				"exp": time.Now().Add(time.Hour).Unix(), "groups": o.groups,
			})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "provider-access-token", "refresh_token": "provider-refresh-token",
				"token_type": "Bearer", "id_token": oidctest.SignIDToken(key, "k", oidc.RS256, string(claims)),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(o.provider.Close)
	o.serveAt(oidcTestCallback)
	return o
}

func (o *oidcTest) serveAt(redirectURI string) {
	o.s.SetOIDC(auth.NewOIDC(env.OIDCSettings{
		Issuer: o.provider.URL, ClientID: "streamnzb", ClientSecret: "provider-client-secret",
		RedirectURI: redirectURI, AdminGroup: "nzb-admins",
	}, o.provider.Client().Transport))
}

// captureLog records what the handlers log, before the logger's own
// sanitising and apart from its bounded history.
func captureLog(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	previous := logger.Log
	logger.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { logger.Log = previous })
	return &buf
}

func (o *oidcTest) do(method, target, body string, shape ...func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(o.t.Context(), method, target, strings.NewReader(body))
	for _, f := range shape {
		f(req)
	}
	rec := httptest.NewRecorder()
	o.s.Handler().ServeHTTP(rec, req)
	return rec
}

func withCookies(cookies ...*http.Cookie) func(*http.Request) {
	return func(r *http.Request) {
		for _, c := range cookies {
			r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
}

func cookieNamed(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// begin runs /start and plays the provider, returning the callback URL and the
// browser's flow cookie.
func (o *oidcTest) begin() (callback string, flow *http.Cookie) {
	o.t.Helper()
	rec := o.do(http.MethodGet, "/api/auth/oidc/start", "")
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		o.t.Fatal(err)
	}
	flow = cookieNamed(rec, auth.OIDCFlowCookieName(u.Query().Get("state")))
	if rec.Code != http.StatusFound || flow == nil {
		o.t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	o.nonce = u.Query().Get("nonce")
	return o.answer(u.Query()), flow
}

// answer is the callback URL the provider sends a signed-in browser to, with a
// new code each time it is asked.
func (o *oidcTest) answer(request url.Values) string {
	o.issued++
	code := "authorization-code-" + strconv.Itoa(o.issued)
	o.codes.Store(code, request)
	return "/api/auth/oidc/callback?code=" + code + "&state=" + request.Get("state")
}

func (o *oidcTest) signIn() (*httptest.ResponseRecorder, *http.Cookie) {
	o.t.Helper()
	callback, flow := o.begin()
	rec := o.do(http.MethodGet, callback, "", withCookies(flow))
	return rec, cookieNamed(rec, auth.SessionCookieName)
}

func (o *oidcTest) session() *http.Cookie {
	o.t.Helper()
	rec, cookie := o.signIn()
	if cookie == nil || cookie.Value == "" {
		o.t.Fatalf("no session: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	return cookie
}

func (o *oidcTest) check(cookie *http.Cookie) (int, map[string]any) {
	rec := o.do(http.MethodGet, "/api/auth/check", "", withCookies(cookie))
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body
}

func TestOIDCLoginIssuesAnAdminSession(t *testing.T) {
	o := newOIDCTest(t)
	logged := captureLog(t)

	callback, flow := o.begin()
	rec := o.do(http.MethodGet, callback, "", withCookies(flow))
	cookie := cookieNamed(rec, auth.SessionCookieName)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" || cookie == nil {
		t.Fatalf("callback: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// Secure although the request reached the server over plain http.
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != auth.SessionCookieMaxAge {
		t.Errorf("session cookie: %+v", cookie)
	}
	if cleared := cookieNamed(rec, flow.Name); cleared == nil || cleared.MaxAge >= 0 {
		t.Error("the flow cookie was not cleared")
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Error("callback response may be cached or leak its URL")
	}
	response := rec.Body.String() + strings.Join(slices.Concat(rec.Header().Values("Set-Cookie"), rec.Header().Values("Location")), " ")
	for _, secret := range []string{"admin-token", "provider-"} {
		if strings.Contains(response, secret) {
			t.Errorf("response carries %q", secret)
		}
	}

	code, body := o.check(cookie)
	if code != http.StatusOK || body["username"] != "admin" || body["token"] != nil {
		t.Fatalf("auth check: %d %v", code, body)
	}
	if got := adminWrite(t, o.s, withCookies(cookie)); got != http.StatusBadRequest {
		t.Errorf("admin write = %d, want the gate passed", got)
	}
	// The same CSRF rule as for a password session.
	for _, target := range []string{"/api/config", "/api/ws"} {
		method := http.MethodPut
		if target == "/api/ws" {
			method = http.MethodGet
		}
		got := o.do(method, target, "{}", withCookies(cookie), func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			r.Header.Set("Connection", "Upgrade")
			r.Header.Set("Upgrade", "websocket")
		})
		if got.Code != http.StatusForbidden {
			t.Errorf("cross-site %s = %d", target, got.Code)
		}
	}

	// A replayed callback gets nothing, and each login is its own session.
	replay := o.do(http.MethodGet, callback, "", withCookies(flow))
	if cookieNamed(replay, auth.SessionCookieName) != nil || replay.Header().Get("Location") != "/?sso_error=1" {
		t.Error("replay was not refused")
	}
	if o.session().Value == cookie.Value {
		t.Error("session token reused")
	}

	logs := logged.String()
	if !strings.Contains(logs, "Signed in via OIDC") {
		t.Fatal("the log was not captured")
	}
	_, state, _ := strings.Cut(callback, "state=")
	for _, secret := range []string{"admin-token", "authorization-code", "provider-", state, flow.Value, o.nonce, cookie.Value} {
		if strings.Contains(logs, secret) {
			t.Errorf("log carries %q", secret)
		}
	}
}

func TestOIDCSessionsEndLikePasswordSessions(t *testing.T) {
	o := newOIDCTest(t)

	out := o.session()
	o.do(http.MethodPost, "/api/auth/logout", "", withCookies(out))
	if code, _ := o.check(out); code != http.StatusUnauthorized {
		t.Errorf("after logout: %d", code)
	}

	revoked := o.session()
	o.s.sessions.Revoke(revoked.Value)
	if code, _ := o.check(revoked); code != http.StatusUnauthorized {
		t.Errorf("after revocation: %d", code)
	}

	other, mine := o.session(), o.session()
	change := o.do(http.MethodPost, "/api/auth/change-password",
		`{"password":"new-secret","current_password":"old-secret"}`, withCookies(mine))
	if change.Code != http.StatusOK {
		t.Fatalf("change password: %d %s", change.Code, change.Body)
	}
	if code, _ := o.check(other); code != http.StatusUnauthorized {
		t.Errorf("other session survived a password change: %d", code)
	}
	if code, _ := o.check(mine); code != http.StatusOK {
		t.Errorf("own session ended: %d", code)
	}
}

// Two tabs share one cookie jar, and either may finish first.
func TestOIDCLoginsInTwoTabs(t *testing.T) {
	o := newOIDCTest(t)
	site, _ := url.Parse(oidcTestCallback)
	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		jar, _ := cookiejar.New(nil)
		var callbacks [2]string
		for i := range callbacks {
			callback, flow := o.begin()
			jar.SetCookies(site, []*http.Cookie{flow})
			callbacks[i] = callback
		}
		for _, tab := range order {
			rec := o.do(http.MethodGet, callbacks[tab], "", withCookies(jar.Cookies(site)...))
			if cookieNamed(rec, auth.SessionCookieName) == nil {
				t.Errorf("order %v: tab %d was refused: %q", order, tab, rec.Header().Get("Location"))
			}
			jar.SetCookies(site, rec.Result().Cookies())
		}
		if left := jar.Cookies(site); slices.ContainsFunc(left, func(c *http.Cookie) bool {
			return strings.HasPrefix(c.Name, auth.OIDCCookieName)
		}) {
			t.Errorf("order %v: flow cookies left behind: %v", order, left)
		}
	}
}

// A pending forced password change applies to an SSO login as to any other
// way in: the dashboard is told to show the screen, and the reset there asks
// for no current password.
func TestOIDCForcedPasswordChange(t *testing.T) {
	o := newOIDCTest(t)
	cookie := o.session()
	const change = `{"password":"new-secret"}`
	if got := o.do(http.MethodPost, "/api/auth/change-password", change, withCookies(cookie)).Code; got != http.StatusForbidden {
		t.Fatalf("changed without the current password: %d", got)
	}

	o.s.config.AdminMustChangePassword = true
	if _, body := o.check(cookie); body["must_change_password"] != true {
		t.Fatalf("auth check: %v", body)
	}
	rec := o.do(http.MethodPost, "/api/auth/change-password", change, withCookies(cookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("forced reset: %d %s", rec.Code, rec.Body)
	}
	if _, body := o.check(cookie); body["must_change_password"] != false {
		t.Fatalf("auth check after reset: %v", body)
	}
}

// The documented way back in without the password, a session or SSO: the
// pending change lets nobody in by itself, but takes the admin token.
func TestForcedPasswordChangeWithTheAdminToken(t *testing.T) {
	o := newOIDCTest(t)
	const change = `{"password":"new-secret"}`
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer admin-token") }
	if got := o.do(http.MethodPost, "/api/auth/change-password", change, bearer).Code; got != http.StatusForbidden {
		t.Errorf("token without a pending change: %d", got)
	}

	o.s.config.AdminMustChangePassword = true
	if got := o.do(http.MethodPost, "/api/auth/change-password", change).Code; got != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", got)
	}
	if got := o.do(http.MethodPost, "/api/login", `{"username":"admin","password":"forgotten"}`).Code; got != http.StatusUnauthorized {
		t.Errorf("wrong password: %d", got)
	}
	if rec := o.do(http.MethodPost, "/api/auth/change-password", change, bearer); rec.Code != http.StatusOK {
		t.Fatalf("admin token: %d %s", rec.Code, rec.Body)
	}
	if got := o.do(http.MethodPost, "/api/login", `{"username":"admin","password":"new-secret"}`).Code; got != http.StatusOK {
		t.Errorf("login with the new password: %d", got)
	}
}

// Starting logins costs the server nothing it could run out of, so nobody can
// keep others from signing in by doing it.
func TestOIDCManyStartsBlockNobody(t *testing.T) {
	o := newOIDCTest(t)
	callback, flow := o.begin()
	for i := range 3000 {
		rec := o.do(http.MethodGet, "/api/auth/oidc/start", "")
		if !strings.HasPrefix(rec.Header().Get("Location"), o.provider.URL) {
			t.Fatalf("start %d was refused: %q", i+2, rec.Header().Get("Location"))
		}
	}
	if rec := o.do(http.MethodGet, callback, "", withCookies(flow)); cookieNamed(rec, auth.SessionCookieName) == nil {
		t.Errorf("the first login was lost: %q", rec.Header().Get("Location"))
	}
	o.session()
	if got := o.do(http.MethodPost, "/api/login", `{"username":"admin","password":"old-secret"}`).Code; got != http.StatusOK {
		t.Errorf("password login: %d", got)
	}
}

// A callback without its login's cookie is turned away before the provider is
// asked, and does not touch the cookies the browser has.
func TestOIDCInvalidFlowCookies(t *testing.T) {
	o := newOIDCTest(t)
	callback, flow := o.begin()
	otherCallback, other := o.begin()
	_, state, _ := strings.Cut(callback, "state=")
	_, otherState, _ := strings.Cut(otherCallback, "state=")
	first := "A"
	if flow.Value[0] == 'A' {
		first = "B"
	}
	with := func(value string) *http.Cookie { return &http.Cookie{Name: flow.Name, Value: value} }
	refused := func(name, target string, cookies ...*http.Cookie) {
		t.Helper()
		rec := o.do(http.MethodGet, target, "", withCookies(cookies...))
		if rec.Header().Get("Location") != "/?sso_error=1" || len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s: %q %v", name, rec.Header().Get("Location"), rec.Result().Cookies())
		}
	}
	refused("missing", callback)
	refused("another login's", callback, other)
	refused("another login's under this name", callback, with(other.Value))
	refused("changed", callback, with(first+flow.Value[1:]))
	refused("cut short", callback, with(flow.Value[:len(flow.Value)-4]))
	refused("oversized", callback, with(strings.Repeat("A", 8<<10)))
	// Same cookie name, another state.
	refused("state with the same start", strings.Replace(callback, state, state[:16]+otherState[16:], 1), flow)
	if calls := o.tokenCalls.Load(); calls != 0 {
		t.Errorf("the provider was asked %d times", calls)
	}
	if rec := o.do(http.MethodGet, callback, "", withCookies(flow)); cookieNamed(rec, auth.SessionCookieName) == nil {
		t.Error("the real cookie no longer works")
	}

	callback, flow = o.begin()
	o.serveAt(oidcTestCallback)
	calls := o.tokenCalls.Load()
	refused("from before a restart", callback, flow)
	if o.tokenCalls.Load() != calls {
		t.Error("the provider was asked after a restart")
	}
}

// Once the browser's cookie is cleared, what stops a kept copy is that the
// provider takes each authorization code once.
func TestOIDCCallbackReplay(t *testing.T) {
	o := newOIDCTest(t)
	callback, flow := o.begin()
	signedIn := func(target string, cookie *http.Cookie) bool {
		return cookieNamed(o.do(http.MethodGet, target, "", withCookies(cookie)), auth.SessionCookieName) != nil
	}

	var wg sync.WaitGroup
	var sessions atomic.Int32
	for range 16 {
		wg.Go(func() {
			if signedIn(callback, flow) {
				sessions.Add(1)
			}
		})
	}
	wg.Wait()
	if got := sessions.Load(); got != 1 {
		t.Errorf("%d sessions from one authorization code", got)
	}
	if signedIn(callback, flow) {
		t.Error("the same code worked again")
	}

	// The accepted difference to a server-side store: a kept, unexpired cookie
	// works with a code the provider newly issued for that same login.
	start := o.do(http.MethodGet, "/api/auth/oidc/start", "")
	u, _ := url.Parse(start.Header().Get("Location"))
	flow = start.Result().Cookies()[0]
	if !signedIn(o.answer(u.Query()), flow) || !signedIn(o.answer(u.Query()), flow) {
		t.Error("a new code for the same login was refused")
	}

	// A code issued for one login is no use in another.
	foreign, _ := o.begin()
	mine, flow := o.begin()
	_, state, _ := strings.Cut(mine, "state=")
	code, _, _ := strings.Cut(foreign, "&state=")
	if signedIn(code+"&state="+state, flow) {
		t.Error("another login's code was accepted")
	}
}

// Anyone can cause these failures as often as they like: each kind is a Warn
// once, and the repeats stay out of the way at Debug.
func TestOIDCRepeatedFailuresWarnOnce(t *testing.T) {
	o := newOIDCTest(t)
	// The throttle outlives the test, so each run uses statuses of its own.
	first := 400 + 2*int(oidcWarnRuns.Add(1))%200
	levels := func(logs, line string) (warns, debugs int) {
		return strings.Count(logs, "level=WARN "+line), strings.Count(logs, "level=DEBUG "+line)
	}

	logged := captureLog(t)
	for _, status := range []int{first, first + 1} {
		o.tokenFails.Store(int32(status))
		var wg sync.WaitGroup
		for range 20 {
			callback, flow := o.begin()
			wg.Go(func() { o.do(http.MethodGet, callback, "", withCookies(flow)) })
		}
		wg.Wait()
		line := fmt.Sprintf(`msg="OIDC login failed" err="token exchange: provider refused: status %d`, status)
		if warns, debugs := levels(logged.String(), line); warns != 1 || debugs != 19 {
			t.Errorf("status %d: %d warnings, %d at Debug", status, warns, debugs)
		}
	}

	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "provider text", int(o.tokenFails.Load()))
	}))
	defer provider.Close()
	callback, flow := o.begin()
	settings := env.OIDCSettings{Issuer: provider.URL, ClientID: "streamnzb", RedirectURI: oidcTestCallback}
	for _, status := range []int{first, first + 1} {
		o.tokenFails.Store(int32(status))
		o.s.SetOIDC(auth.NewOIDC(settings, provider.Client().Transport))
		for range 20 {
			o.do(http.MethodGet, "/api/auth/oidc/start", "")
		}
		line := fmt.Sprintf(`msg="OIDC login could not start" err="provider discovery: provider answered with status %d"`, status)
		if warns, debugs := levels(logged.String(), line); warns != 1 || debugs != 19 {
			t.Errorf("discovery status %d: %d warnings, %d at Debug", status, warns, debugs)
		}
	}

	// What the caller of the callback sends is not what repeats are told apart by.
	o.serveAt(oidcTestCallback)
	for i := range 20 {
		callback, flow = o.begin()
		o.do(http.MethodGet, callback+"&error=made-up-"+strconv.Itoa(i), "", withCookies(flow))
	}
	warns, debugs := levels(logged.String(), `msg="OIDC login refused by the provider" error=unrecognized`)
	if warns > 1 || warns+debugs != 20 {
		t.Errorf("made-up error codes: %d warnings, %d at Debug", warns, debugs)
	}
	for _, secret := range []string{"made-up", "provider text", "authorization-code", flow.Value, o.nonce} {
		if strings.Contains(logged.String(), secret) {
			t.Errorf("log carries %q", secret)
		}
	}
}

var oidcWarnRuns atomic.Int32

// Redirects and cookies use the prefix as configured, escapes included.
func TestOIDCUnderAPathPrefix(t *testing.T) {
	o := newOIDCTest(t)
	for _, prefix := range []string{"", "/nzb", "/nzb%3Fteam", "/my%20nzb"} {
		o.serveAt("https://nzb.example.com" + prefix + env.OIDCCallbackPath)
		callback, flow := o.begin()
		rec := o.do(http.MethodGet, callback, "", withCookies(flow))
		if got := rec.Header().Get("Location"); got != prefix+"/" || cookieNamed(rec, auth.SessionCookieName) == nil {
			t.Errorf("%s: success went to %q", prefix, got)
		}
		cleared := cookieNamed(rec, flow.Name)
		if flow.Path != prefix+env.OIDCCallbackPath || cleared == nil || cleared.Path != flow.Path || cleared.MaxAge >= 0 {
			t.Errorf("%s: flow cookie at %q, cleared by %+v", prefix, flow.Path, cleared)
		}
		callback, flow = o.begin()
		rec = o.do(http.MethodGet, callback+"&error=access_denied", "", withCookies(flow))
		if got := rec.Header().Get("Location"); got != prefix+"/?sso_error=1" {
			t.Errorf("%s: failure went to %q", prefix, got)
		}
	}
}

// The subject is whatever the provider says, so it is not logged.
func TestOIDCSubjectIsNotLogged(t *testing.T) {
	o := newOIDCTest(t)
	for _, o.subject = range []string{
		"5549239a-df5d-4ae4-a253-b1eac21cdb55",
		"marker-secret",
		"marker\ntime=2026-01-01 level=ERROR msg=forged",
	} {
		for want, groups := range map[string][]string{
			"level=DEBUG msg=\"Signed in via OIDC\"\n":                            {"nzb-admins"},
			"msg=\"OIDC login failed\" err=\"not a member of the admin group\"\n": {"users"},
		} {
			o.groups = groups
			logged := captureLog(t)
			rec, cookie := o.signIn()
			if member := groups[0] == "nzb-admins"; (cookie != nil) != member || (rec.Header().Get("Location") == "/") != member {
				t.Errorf("%q in %v: session %v, sent to %q", o.subject, groups, cookie != nil, rec.Header().Get("Location"))
			}
			// The line ends where the fixed text does: nothing is appended.
			logs := logged.String()
			if !strings.Contains(logs, want) {
				t.Errorf("no %q in:\n%s", want, logs)
			}
			for _, part := range []string{"5549239a", "marker", "forged", "subject"} {
				if strings.Contains(logs, part) {
					t.Errorf("%q reached the log:\n%s", part, logs)
				}
			}
		}
	}
}

// Anyone can call the callback of a login they started, with any error.
func TestOIDCCallbackErrorIsNotQuoted(t *testing.T) {
	o := newOIDCTest(t)
	for sent, want := range map[string]string{
		"access_denied":                      "error=access_denied",
		"access_denied marker":               "error=unrecognized",
		"marker\nlevel=ERROR msg=\"forged\"": "error=unrecognized",
	} {
		logged := captureLog(t)
		callback, flow := o.begin()
		o.do(http.MethodGet, callback+"&error="+url.QueryEscape(sent), "", withCookies(flow))
		if logs := logged.String(); !strings.Contains(logs, want) || strings.Contains(logs, "marker") || strings.Contains(logs, "forged") {
			t.Errorf("%q logged as:\n%s", sent, logs)
		}
	}
}

func TestOIDCRefusalsGiveNoSession(t *testing.T) {
	o := newOIDCTest(t)
	refused := func(name string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Header().Get("Location") != "/?sso_error=1" || cookieNamed(rec, auth.SessionCookieName) != nil {
			t.Errorf("%s: %d %q", name, rec.Code, rec.Header().Get("Location"))
		}
	}

	callback, flow := o.begin()
	refused("no flow cookie", o.do(http.MethodGet, callback, ""))
	refused("no state", o.do(http.MethodGet, "/api/auth/oidc/callback?code=c", "", withCookies(flow)))
	refused("provider error", o.do(http.MethodGet, callback+"&error=access_denied", "", withCookies(flow)))

	// A request cannot choose where it is sent afterwards.
	callback, flow = o.begin()
	rec := o.do(http.MethodGet, callback+"&redirect=https://evil.example.com&next=//evil.example.com", "", withCookies(flow),
		func(r *http.Request) {
			r.Host = "evil.example.com"
			r.Header.Set("X-Forwarded-Host", "evil.example.com")
		})
	if rec.Header().Get("Location") != "/" {
		t.Errorf("redirected to %q", rec.Header().Get("Location"))
	}

	o.groups = []string{"users"}
	rec, _ = o.signIn()
	refused("not in the group", rec)
	o.groups = []string{"nzb-admins"}

	o.s.sessions = nil
	rec, _ = o.signIn()
	refused("no session store", rec)

	o.provider.Close()
	o.s.SetOIDC(auth.NewOIDC(env.OIDCSettings{Issuer: o.provider.URL, RedirectURI: oidcTestCallback}, nil))
	refused("provider down", o.do(http.MethodGet, "/api/auth/oidc/start", ""))

	if got := o.do(http.MethodPost, "/api/auth/oidc/start", "").Code; got != http.StatusMethodNotAllowed {
		t.Errorf("POST start = %d", got)
	}
}

// Other ways in are unchanged, and with OIDC off there is no trace of it.
func TestOIDCLeavesOtherAuthAlone(t *testing.T) {
	o := newOIDCTest(t)
	info := func() map[string]any {
		var body map[string]any
		_ = json.Unmarshal(o.do(http.MethodGet, "/api/info", "").Body.Bytes(), &body)
		return body
	}
	works := func() {
		t.Helper()
		rec := o.do(http.MethodPost, "/api/login", `{"username":"admin","password":"old-secret"}`)
		cookie := cookieNamed(rec, auth.SessionCookieName)
		if rec.Code != http.StatusOK || cookie == nil || cookie.Secure {
			t.Errorf("password login: %d %+v", rec.Code, cookie)
		}
		bearer := adminWrite(t, o.s, func(r *http.Request) { r.Header.Set("Authorization", "Bearer admin-token") })
		if bearer != http.StatusBadRequest {
			t.Errorf("bearer: %d", bearer)
		}
		stream := adminWrite(t, o.s, func(r *http.Request) { r.Header.Set("Authorization", "Bearer token-1") })
		if stream != http.StatusForbidden {
			t.Errorf("stream token: %d", stream)
		}
		o.s.config.TrustedProxyAuthHeader, o.s.config.TrustedProxies = "Remote-User", []string{"192.0.2.0/24"}
		proxied := o.do(http.MethodGet, "/api/auth/check", "", func(r *http.Request) { r.Header.Set("Remote-User", "admin") })
		if proxied.Code != http.StatusOK {
			t.Errorf("trusted proxy: %d", proxied.Code)
		}
		o.s.config.TrustedProxyAuthHeader, o.s.config.TrustedProxies = "", nil
	}

	if got := info()["oidc_login_url"]; got != "https://nzb.example.com/api/auth/oidc/start" {
		t.Errorf("login url = %v", got)
	}
	works()

	o.s.SetOIDC(nil)
	if got := info(); len(got) != 1 || got["version"] == nil {
		t.Errorf("info with OIDC off = %v", got)
	}
	for _, path := range []string{"/api/auth/oidc/start", "/api/auth/oidc/callback"} {
		if got := o.do(http.MethodGet, path, "").Code; got != http.StatusNotFound {
			t.Errorf("%s with OIDC off = %d", path, got)
		}
	}
	works()
}

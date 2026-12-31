package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
	"golang.org/x/oauth2"

	"streamnzb/pkg/core/env"
)

const (
	mockClientID = "streamnzb"
	mockSecret   = "mock-client-secret"
	mockRedirect = "https://nzb.example.com/api/auth/oidc/callback"
	mockGroup    = "nzb admins"
)

// mockProvider is a small OpenID provider over TLS. Its fields are the knobs a
// test turns before signing in.
type mockProvider struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	key      *rsa.PrivateKey
	kid      string
	claims   map[string]any // laid over the ID token; a nil value removes a claim
	signWith *rsa.PrivateKey
	userinfo map[string]any
	scopes   []string
	authWant string // "basic", "post", or "" for either
	down     bool
	// handlers replaces an endpoint outright.
	handlers map[string]http.HandlerFunc

	codes         map[string]url.Values // code -> the authorization request
	tokenCalls    int
	userinfoCalls int
}

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func newMockProvider(t *testing.T) *mockProvider {
	p := &mockProvider{
		t: t, key: newKey(t), kid: "k1",
		claims:   map[string]any{"groups": []string{"users", mockGroup}},
		userinfo: map[string]any{"sub": "user-1"},
		handlers: map[string]http.HandlerFunc{},
		codes:    map[string]url.Values{},
	}
	p.srv = httptest.NewTLSServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *mockProvider) client() *OIDC {
	return NewOIDC(env.OIDCSettings{
		Issuer: p.srv.URL, ClientID: mockClientID, ClientSecret: mockSecret,
		RedirectURI: mockRedirect, AdminGroup: mockGroup,
	}, p.srv.Client().Transport)
}

func (p *mockProvider) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	if h := p.handlers[r.URL.Path]; h != nil {
		h(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 p.srv.URL,
			"authorization_endpoint": p.srv.URL + "/auth",
			"token_endpoint":         p.srv.URL + "/token",
			"userinfo_endpoint":      p.srv.URL + "/userinfo",
			"jwks_uri":               p.srv.URL + "/keys",
			"scopes_supported":       p.scopes,
		})
	case "/keys":
		keys := &oidctest.Server{PublicKeys: []oidctest.PublicKey{{PublicKey: p.key.Public(), KeyID: p.kid, Algorithm: oidc.RS256}}}
		keys.ServeHTTP(w, r)
	case "/token":
		p.token(w, r)
	case "/userinfo":
		p.userinfoCalls++
		if r.Header.Get("Authorization") != "Bearer mock-access-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(p.userinfo)
	default:
		http.NotFound(w, r)
	}
}

func (p *mockProvider) token(w http.ResponseWriter, r *http.Request) {
	p.tokenCalls++
	_ = r.ParseForm()
	id, secret, basic := r.BasicAuth()
	method := "basic"
	if !basic {
		method, id, secret = "post", r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	refuse := func(code string) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": "echo " + r.PostForm.Encode() + secret})
	}
	if id != mockClientID || secret != mockSecret || (p.authWant != "" && p.authWant != method) {
		refuse("invalid_client")
		return
	}
	req, ok := p.codes[r.PostForm.Get("code")]
	delete(p.codes, r.PostForm.Get("code"))
	if !ok || r.PostForm.Get("redirect_uri") != req.Get("redirect_uri") ||
		oauth2.S256ChallengeFromVerifier(r.PostForm.Get("code_verifier")) != req.Get("code_challenge") {
		refuse("invalid_grant")
		return
	}
	claims := map[string]any{
		"iss": p.srv.URL, "aud": mockClientID, "sub": "user-1", "nonce": req.Get("nonce"),
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
	}
	maps.Copy(claims, p.claims)
	maps.DeleteFunc(claims, func(_ string, v any) bool { return v == nil })
	raw, _ := json.Marshal(claims)
	key := p.key
	if p.signWith != nil {
		key = p.signWith
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "mock-access-token", "token_type": "Bearer",
		"id_token": oidctest.SignIDToken(key, p.kid, oidc.RS256, string(raw)),
	})
}

// authorize plays the user signing in at the provider.
func (p *mockProvider) authorize(authURL string) (code, state string) {
	p.t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		p.t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	code = "code-" + strconv.Itoa(len(p.codes)) + "-" + u.Query().Get("state")
	p.codes[code] = u.Query()
	return code, u.Query().Get("state")
}

// openFlow is OpenFlow for a browser holding value as the cookie of state.
func openFlow(o *OIDC, state, value string) (OIDCFlow, bool) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Cookie", OIDCFlowCookieName(state)+"="+value)
	return o.OpenFlow(r, state)
}

func (p *mockProvider) signIn(o *OIDC) (string, error) {
	p.t.Helper()
	authURL, cookie, err := o.Start()
	if err != nil {
		return "", err
	}
	code, state := p.authorize(authURL)
	flow, ok := openFlow(o, state, cookie.Value)
	if !ok {
		p.t.Fatal("the flow just started was not found")
	}
	return o.Complete(context.Background(), flow, code)
}

func TestOIDCSignIn(t *testing.T) {
	p := newMockProvider(t)
	o := p.client()
	authURL, cookie, err := o.Start()
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.Parse(authURL)
	got := q.Query()
	for key, want := range map[string]string{
		"response_type": "code", "client_id": mockClientID, "redirect_uri": mockRedirect,
		"code_challenge_method": "S256", "scope": "openid profile",
	} {
		if got.Get(key) != want {
			t.Errorf("%s = %q, want %q", key, got.Get(key), want)
		}
	}
	code, state := p.authorize(authURL)
	flow, ok := openFlow(o, state, cookie.Value)
	if !ok {
		t.Fatal("flow not found")
	}
	// Every secret is its own 256-bit value, and the verifier never leaves.
	values := map[string]bool{state: true, cookie.Value: true, flow.nonce: true, flow.verifier: true}
	if len(values) != 4 || len(state) < 43 || strings.Contains(authURL, flow.verifier) || strings.Contains(authURL, cookie.Value) {
		t.Fatalf("weak or exposed flow values: %q", authURL)
	}
	// The mock refuses a verifier that does not match the challenge.
	sub, err := o.Complete(t.Context(), flow, code)
	if err != nil || sub != "user-1" {
		t.Fatalf("sign-in: %q %v", sub, err)
	}
	if p.userinfoCalls != 0 {
		t.Error("userinfo was called although the ID token had the groups")
	}
	// The provider refuses a code twice.
	if _, err := o.Complete(t.Context(), flow, code); err == nil {
		t.Error("a reused code was accepted")
	}
}

func TestOIDCScopesFollowTheProvider(t *testing.T) {
	// No list at all is covered by TestOIDCSignIn.
	for want, listed := range map[string][]string{
		"openid groups":  {"openid", "profile", "groups"},
		"openid profile": {"openid", "profile"},
		"openid":         {"openid"},
	} {
		p := newMockProvider(t)
		p.scopes = listed
		authURL, _, err := p.client().Start()
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(authURL)
		if got := u.Query().Get("scope"); got != want {
			t.Errorf("listed %v: scope = %q, want %q", listed, got, want)
		}
	}
}

func TestOIDCGroups(t *testing.T) {
	// idToken nil means the claim is absent from the ID token.
	for name, c := range map[string]struct {
		idToken, userinfo, sub any
		ok                     bool
		userinfoCalls          int
	}{
		"member":                     {idToken: []string{mockGroup}, ok: true},
		"not a member":               {idToken: []string{"users"}},
		"case differs":               {idToken: []string{"NZB Admins"}},
		"space is not a separator":   {idToken: []string{"nzb", "admins"}},
		"substring":                  {idToken: []string{mockGroup + " x"}},
		"empty":                      {idToken: []string{}},
		"string":                     {idToken: mockGroup},
		"mixed types":                {idToken: []any{mockGroup, 1}},
		"null element":               {idToken: []any{mockGroup, nil}},
		"object":                     {idToken: map[string]any{mockGroup: true}},
		"bad token not overridden":   {idToken: "admins", userinfo: []string{mockGroup}},
		"nonmember not overridden":   {idToken: []string{"users"}, userinfo: []string{mockGroup}},
		"userinfo member":            {userinfo: []string{mockGroup}, ok: true, userinfoCalls: 1},
		"userinfo nonmember":         {userinfo: []string{"users"}, userinfoCalls: 1},
		"userinfo string":            {userinfo: mockGroup, userinfoCalls: 1},
		"absent everywhere":          {userinfoCalls: 1},
		"userinfo other subject":     {userinfo: []string{mockGroup}, sub: "someone-else", userinfoCalls: 1},
		"userinfo no subject at all": {userinfo: []string{mockGroup}, sub: "", userinfoCalls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			p := newMockProvider(t)
			p.claims["groups"] = c.idToken
			if c.userinfo != nil {
				p.userinfo["groups"] = c.userinfo
			}
			if c.sub != nil {
				p.userinfo["sub"] = c.sub
			}
			_, err := p.signIn(p.client())
			if (err == nil) != c.ok {
				t.Fatalf("err = %v, want success %v", err, c.ok)
			}
			if p.userinfoCalls != c.userinfoCalls {
				t.Errorf("userinfo calls = %d, want %d", p.userinfoCalls, c.userinfoCalls)
			}
		})
	}
}

func TestOIDCRejectsBadIDTokens(t *testing.T) {
	stranger := newKey(t)
	for name, break_ := range map[string]func(*mockProvider){
		"nonce":          func(p *mockProvider) { p.claims["nonce"] = "other" },
		"no nonce":       func(p *mockProvider) { p.claims["nonce"] = nil },
		"issuer":         func(p *mockProvider) { p.claims["iss"] = "https://evil.example.com" },
		"audience":       func(p *mockProvider) { p.claims["aud"] = "other" },
		"extra audience": func(p *mockProvider) { p.claims["aud"] = []string{mockClientID, "other"} },
		"azp":            func(p *mockProvider) { p.claims["azp"] = "other" },
		"azp type":       func(p *mockProvider) { p.claims["azp"] = 7 },
		"expired":        func(p *mockProvider) { p.claims["exp"] = time.Now().Add(-time.Minute).Unix() },
		"no expiry":      func(p *mockProvider) { p.claims["exp"] = nil },
		"no subject":     func(p *mockProvider) { p.claims["sub"] = nil },
		"signature":      func(p *mockProvider) { p.signWith = stranger },
		"no id token": func(p *mockProvider) {
			p.handlers["/token"] = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"a","token_type":"Bearer"}`))
			}
		},
		"unsigned": func(p *mockProvider) {
			p.handlers["/token"] = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"a","token_type":"Bearer","id_token":"eyJhbGciOiJub25lIn0.eyJzdWIiOiJ4In0."}`))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newMockProvider(t)
			break_(p)
			if sub, err := p.signIn(p.client()); err == nil {
				t.Fatalf("accepted, subject %q", sub)
			}
		})
	}
	p := newMockProvider(t)
	p.claims["azp"] = mockClientID
	if _, err := p.signIn(p.client()); err != nil {
		t.Fatalf("a matching azp was refused: %v", err)
	}
}

func TestOIDCFlowCookie(t *testing.T) {
	p := newMockProvider(t)
	o := p.client()
	now := time.Now()
	o.now = func() time.Time { return now }
	start := func() (state, value string, want OIDCFlow) {
		t.Helper()
		state = oauth2.GenerateVerifier()
		want = OIDCFlow{nonce: oauth2.GenerateVerifier(), verifier: oauth2.GenerateVerifier()}
		value, err := o.sealFlow(state, want)
		if err != nil {
			t.Fatal(err)
		}
		return state, value, want
	}
	state, value, want := start()
	if got, ok := openFlow(o, state, value); !ok || got != want {
		t.Fatalf("opened as %+v, %v", got, ok)
	}

	refused := func(name, state, value string) {
		t.Helper()
		if flow, ok := openFlow(o, state, value); ok || flow != (OIDCFlow{}) {
			t.Errorf("%s: accepted", name)
		}
	}
	sealed, err := oidcEncoding.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	// Every byte: the encryption nonce, the ciphertext and the tag.
	for i := range sealed {
		changed := bytes.Clone(sealed)
		changed[i] ^= 1
		refused("byte "+strconv.Itoa(i)+" changed", state, oidcEncoding.EncodeToString(changed))
		refused("cut to "+strconv.Itoa(i), state, oidcEncoding.EncodeToString(sealed[:i]))
	}
	otherState, otherValue, _ := start()
	refused("empty", state, "")
	refused("not base64url", state, strings.Repeat("+", len(value)))
	refused("padded", state, value+"=")
	refused("one byte longer", state, oidcEncoding.EncodeToString(append(bytes.Clone(sealed), 0)))
	refused("oversized", state, strings.Repeat("A", 1<<20))
	refused("another login's cookie", state, otherValue)
	refused("another login's state", otherState, value)
	refused("no state", "", value)
	refused("short state", state[:16], value)
	refused("long state", state+"A", value)
	refused("state that is not base64url", state[:42]+"!", value)
	// The cookie name has only the start of the state; all of it is checked.
	refused("state with the same start", state[:16]+otherState[16:], value)
	if _, ok := o.OpenFlow(httptest.NewRequest(http.MethodGet, "/", nil), state); ok {
		t.Error("no cookie: accepted")
	}

	restarted := p.client()
	restarted.now = o.now
	if _, ok := openFlow(restarted, state, value); ok {
		t.Error("accepted by a process with another key")
	}

	// The sealed expiry decides, whatever the browser does with Max-Age.
	now = now.Add(OIDCFlowTTL - time.Second)
	if _, ok := openFlow(o, state, value); !ok {
		t.Error("refused before it expired")
	}
	now = now.Add(time.Second)
	refused("expired", state, value)
}

// AES-GCM allows a key 2^32 messages. Each login has a key of its own, so
// there is no number of starts, or moment between them, at which one runs out.
func TestOIDCFlowKeysAreUsedOnce(t *testing.T) {
	o := newMockProvider(t).client()
	first, cookie, err := o.Start()
	if err != nil {
		t.Fatal(err)
	}
	firstURL, _ := url.Parse(first)
	firstState := firstURL.Query().Get("state")

	// More than the 1024 logins that used to be the limit, side by side.
	type login struct{ state, value string }
	const workers, each = 16, 256
	logins := make(chan login, workers*each)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range each {
				authURL, cookie, err := o.Start()
				if err != nil {
					t.Errorf("start refused: %v", err)
					return
				}
				u, _ := url.Parse(authURL)
				logins <- login{u.Query().Get("state"), cookie.Value}
			}
		})
	}
	wg.Wait()
	close(logins)

	previous := login{firstState, cookie.Value}
	states := map[string]bool{firstState: true}
	for l := range logins {
		if states[l.state] {
			t.Fatal("a state, and so a key, was used twice")
		}
		states[l.state] = true
		if _, ok := openFlow(o, l.state, l.value); !ok {
			t.Fatal("a started login was refused")
		}
		// The keys differ, not only the state authenticated with them.
		aead, err := o.flowCipher(l.state)
		if err != nil {
			t.Fatal(err)
		}
		sealed, _ := oidcEncoding.DecodeString(previous.value)
		if _, err := aead.Open(nil, nil, sealed, []byte(previous.state)); err == nil {
			t.Fatal("two logins share a key")
		}
		previous = l
	}
	if len(states) != workers*each+1 {
		t.Fatalf("%d logins started", len(states))
	}
	if _, ok := openFlow(o, firstState, cookie.Value); !ok {
		t.Fatal("the first login was lost")
	}
}

func TestOIDCClientAuthentication(t *testing.T) {
	for _, method := range []string{"basic", "post"} {
		p := newMockProvider(t)
		p.authWant = method
		o := p.client()
		if _, err := p.signIn(o); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		p.tokenCalls = 0
		if _, err := p.signIn(o); err != nil || p.tokenCalls != 1 {
			t.Fatalf("%s: the accepted method was not remembered: %d calls, %v", method, p.tokenCalls, err)
		}
	}
}

func TestOIDCProviderFailures(t *testing.T) {
	t.Run("recovers after discovery failure", func(t *testing.T) {
		p := newMockProvider(t)
		o := p.client()
		p.down = true
		if _, _, err := o.Start(); err == nil {
			t.Fatal("started with the provider down")
		}
		p.down = false
		if _, err := p.signIn(o); err != nil {
			t.Fatalf("did not recover: %v", err)
		}
	})

	t.Run("signing key rotation", func(t *testing.T) {
		p := newMockProvider(t)
		o := p.client()
		if _, err := p.signIn(o); err != nil {
			t.Fatal(err)
		}
		p.key, p.kid = newKey(t), "k2"
		if _, err := p.signIn(o); err != nil {
			t.Fatalf("rotated key refused: %v", err)
		}
	})

	t.Run("errors carry no credentials", func(t *testing.T) {
		answer := func(path string, status int, body string) func(*mockProvider) {
			return func(p *mockProvider) {
				p.handlers[path] = func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, _ = w.Write([]byte(body))
				}
			}
		}
		// Each provider echoes the client secret or the access token.
		for name, c := range map[string]struct {
			break_ func(*mockProvider)
			want   string
		}{
			"refused grant": {func(p *mockProvider) { p.authWant = "neither" }, `token exchange: provider refused: status 400, error "invalid_client"`},
			"token body without error code": {func(p *mockProvider) {
				p.handlers["/token"] = func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_ = r.ParseForm()
					_, _ = w.Write([]byte("boom " + r.PostForm.Encode() + mockSecret))
				}
			}, `token exchange: provider refused: status 500, error ""`},
			"known code with a tail": {answer("/token", 400, `{"error":"invalid_grant `+mockSecret+`"}`), `token exchange: provider refused: status 400, error "unrecognized"`},
			"code with a line break": {answer("/token", 400, `{"error":"invalid_grant\nlevel=ERROR"}`), `token exchange: provider refused: status 400, error "unrecognized"`},
			"unusable redirect": {func(p *mockProvider) {
				p.handlers["/token"] = func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Location", "https://example.com/%zz"+mockSecret)
					w.WriteHeader(http.StatusTemporaryRedirect)
				}
			}, "token exchange: request failed"},
			"not HTTP": {func(p *mockProvider) {
				p.handlers["/token"] = func(w http.ResponseWriter, _ *http.Request) {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_, _ = conn.Write([]byte(mockSecret + "\r\n\r\n"))
					conn.Close()
				}
			}, "token exchange: request failed"},
			"malformed token": {answer("/token", 200, `{"access_token":"a","token_type":"Bearer","id_token":"`+mockSecret+`"}`), "ID token: unusable response"},
			"issuer":          {func(p *mockProvider) { p.claims["iss"] = mockSecret }, "ID token: issued by a different provider"},
			"audience":        {func(p *mockProvider) { p.claims["aud"] = mockSecret }, "ID token: issued for another client"},
			"expired":         {func(p *mockProvider) { p.claims["exp"] = 1 }, "ID token: expired"},
			"signature":       {func(p *mockProvider) { p.signWith = newKey(p.t) }, "ID token: signature not verified"},
			"signing keys":    {answer("/keys", 503, mockSecret), "ID token: could not fetch the signing keys"},
			"not a member":    {func(p *mockProvider) { p.claims["sub"], p.claims["groups"] = mockSecret+"\n", []string{"users"} }, "not a member of the admin group"},
			"userinfo echoes the token": {func(p *mockProvider) {
				p.claims["groups"] = nil
				p.handlers["/userinfo"] = func(w http.ResponseWriter, r *http.Request) {
					http.Error(w, r.Header.Get("Authorization"), http.StatusInternalServerError)
				}
			}, "userinfo: provider answered with status 500"},
		} {
			p := newMockProvider(t)
			c.break_(p)
			o := p.client()
			authURL, cookie, err := o.Start()
			if err != nil {
				t.Fatal(err)
			}
			code, state := p.authorize(authURL)
			flow, _ := openFlow(o, state, cookie.Value)
			_, err = o.Complete(t.Context(), flow, code)
			if err == nil {
				t.Fatalf("%s: succeeded", name)
			}
			if err.Error() != c.want {
				t.Errorf("%s: %q, want %q", name, err, c.want)
			}
			for _, secret := range []string{mockSecret, code, flow.verifier, "mock-access-token"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("%s: error leaks %q: %v", name, secret, err)
				}
			}
		}
	})

	t.Run("discovery errors are fixed text", func(t *testing.T) {
		const path = "/.well-known/openid-configuration"
		for name, c := range map[string]struct {
			break_ func(*mockProvider, *OIDC) *OIDC
			want   string
		}{
			"status": {func(p *mockProvider, o *OIDC) *OIDC {
				p.handlers[path] = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x\nlevel=ERROR", 404) }
				return o
			}, "provider answered with status 404"},
			"issuer": {func(p *mockProvider, o *OIDC) *OIDC {
				p.handlers[path] = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"issuer":"marker"}`)) }
				return o
			}, "the provider publishes a different issuer than OIDC_ISSUER"},
			"certificate": {func(_ *mockProvider, o *OIDC) *OIDC { return NewOIDC(o.settings, nil) }, "certificate not trusted, or for another host"},
			"unreachable": {func(p *mockProvider, o *OIDC) *OIDC { p.srv.Close(); return o }, "connection failed: "},
		} {
			p := newMockProvider(t)
			_, _, err := c.break_(p, p.client()).Start()
			if err == nil || !strings.HasPrefix(err.Error(), "provider discovery: "+c.want) || strings.ContainsAny(err.Error(), "\r\n") {
				t.Errorf("%s: %v", name, err)
			}
		}
	})

	t.Run("error codes", func(t *testing.T) {
		for code, want := range map[string]string{
			"": "", "access_denied": "access_denied", "login_required": "login_required",
			"Access_Denied": "unrecognized", "access_denied ": "unrecognized", "access_denied\nlevel=ERROR": "unrecognized",
		} {
			if got := OIDCErrorCode(code); got != want {
				t.Errorf("%q logged as %q, want %q", code, got, want)
			}
		}
	})

	t.Run("refused endpoints", func(t *testing.T) {
		discovery := func(p *mockProvider, change map[string]any) {
			p.handlers["/.well-known/openid-configuration"] = func(w http.ResponseWriter, _ *http.Request) {
				doc := map[string]any{
					"issuer": p.srv.URL, "authorization_endpoint": p.srv.URL + "/auth",
					"token_endpoint": p.srv.URL + "/token", "jwks_uri": p.srv.URL + "/keys",
				}
				maps.Copy(doc, change)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(doc)
			}
		}
		plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("a request went over plain http")
		}))
		defer plain.Close()
		for name, break_ := range map[string]func(*mockProvider){
			"issuer mismatch":    func(p *mockProvider) { discovery(p, map[string]any{"issuer": p.srv.URL + "/"}) },
			"http authorization": func(p *mockProvider) { discovery(p, map[string]any{"authorization_endpoint": plain.URL}) },
			"http token":         func(p *mockProvider) { discovery(p, map[string]any{"token_endpoint": plain.URL}) },
			"http keys":          func(p *mockProvider) { discovery(p, map[string]any{"jwks_uri": plain.URL}) },
			"redirect": func(p *mockProvider) {
				p.handlers["/token"] = func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
				}
				p.handlers["/elsewhere"] = func(http.ResponseWriter, *http.Request) { t.Error("followed a redirect") }
			},
			"oversized": func(p *mockProvider) {
				discovery(p, map[string]any{"padding": strings.Repeat("x", oidcMaxResponse)})
			},
			"untrusted certificate": func(p *mockProvider) {},
		} {
			p := newMockProvider(t)
			break_(p)
			o := p.client()
			if name == "untrusted certificate" {
				o = NewOIDC(o.settings, nil)
			}
			if _, err := p.signIn(o); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
	})
}

func TestOIDCBrowserFacingValues(t *testing.T) {
	for name, value := range map[string]string{
		env.OIDCEnabledEnv: "true", env.OIDCIssuerEnv: "https://auth.example.com", env.OIDCClientIDEnv: mockClientID,
		env.OIDCClientSecretEnv: mockSecret, env.OIDCAdminGroupEnv: mockGroup,
	} {
		t.Setenv(name, value)
	}
	// The browser gets each prefix exactly as configured, escapes included.
	for _, prefix := range []string{"", "/nzb", "/nzb%3Fteam", "/my%20nzb", "/a%23b", "/%5Cevil.example.com", "/caf%C3%A9"} {
		t.Setenv(env.OIDCRedirectURIEnv, "https://example.com"+prefix+env.OIDCCallbackPath)
		settings, err := env.OIDC()
		if err != nil {
			t.Fatalf("%s: %v", prefix, err)
		}
		o := NewOIDC(*settings, nil)
		if o.LoginURL() != "https://example.com"+prefix+"/api/auth/oidc/start" || o.HomePath() != prefix+"/" {
			t.Errorf("%s: login %q home %q", prefix, o.LoginURL(), o.HomePath())
		}
		// As sent, not as Go's cookie jar reads it: browsers do not unescape.
		header := o.FlowCookie("state", "b", 600).String()
		if want := "oidc_flow_state=b; Path=" + prefix + env.OIDCCallbackPath + "; Max-Age=600; HttpOnly; Secure; SameSite=Lax"; header != want {
			t.Errorf("flow cookie %q, want %q", header, want)
		}
	}
}

package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"

	"streamnzb/pkg/core/env"
)

const (
	// OIDCCookieName binds a login in progress to the browser that began it.
	OIDCCookieName = "oidc_flow"
	// OIDCFlowTTL is how long a user has to finish signing in at the provider.
	OIDCFlowTTL = 10 * time.Minute

	oidcHTTPTimeout = 10 * time.Second
	oidcMaxResponse = 1 << 20

	// oidcSecretLen is the length of a state, nonce or verifier: 32 random
	// bytes in base64url.
	oidcSecretLen = 43
	// oidcFlowLen is a flow before sealing: expiry, nonce, verifier.
	oidcFlowLen = 8 + 2*oidcSecretLen
	// oidcSealOverhead is the encryption nonce and tag Seal adds.
	oidcSealOverhead = 28
)

// Strict, so that a flow cookie has one spelling only.
var oidcEncoding = base64.RawURLEncoding.Strict()

var errOIDCNotHTTPS = errors.New("refusing a provider endpoint that is not https")

// OIDC logs the dashboard admin in through an OpenID Connect provider with the
// Authorization Code flow and PKCE. It only establishes that the person is in
// the admin group; the session that follows is the ordinary admin session.
type OIDC struct {
	settings  env.OIDCSettings
	client    *http.Client
	now       func() time.Time
	discovery singleflight.Group
	flowKey   [32]byte // new in every process, and never leaves it

	mu       sync.Mutex
	provider *oidcProvider
}

type oidcProvider struct {
	provider *oidc.Provider
	// Kept, not rebuilt per login: it remembers which client authentication
	// method (basic or post) the provider accepted.
	oauth    *oauth2.Config
	verifier *oidc.IDTokenVerifier
}

// OIDCFlow is one login in progress. Nothing about it stays on the server: the
// browser that began it holds it, sealed, in its flow cookie.
type OIDCFlow struct {
	nonce, verifier string
}

// NewOIDC builds the login for validated settings. transport is nil outside
// tests. Private-network providers are deliberately reachable: the issuer is
// the operator's own setting, not user input.
func NewOIDC(settings env.OIDCSettings, transport http.RoundTripper) *OIDC {
	if transport == nil {
		transport = http.DefaultTransport
	}
	o := &OIDC{
		settings: settings,
		client: &http.Client{
			Timeout:   oidcHTTPTimeout,
			Transport: oidcTransport{transport},
			// A redirect could carry the client secret somewhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now: time.Now,
	}
	_, _ = rand.Read(o.flowKey[:]) // never fails: it ends the process instead
	return o
}

// oidcTransport holds every provider request, including to endpoints the
// discovery document names, to HTTPS and a bounded response.
type oidcTransport struct{ next http.RoundTripper }

func (t oidcTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, errOIDCNotHTTPS
	}
	res, err := t.next.RoundTrip(r)
	if err == nil {
		res.Body = http.MaxBytesReader(nil, res.Body, oidcMaxResponse)
	}
	return res, err
}

// discover returns the provider, fetching its metadata on first use. Only
// success is kept, so a provider that was down is retried by the next login.
func (o *OIDC) discover() (*oidcProvider, error) {
	cached := func() *oidcProvider {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.provider
	}
	if p := cached(); p != nil {
		return p, nil
	}
	v, err, _ := o.discovery.Do("", func() (any, error) {
		if p := cached(); p != nil {
			return p, nil
		}
		// Not the request's context: the key set keeps it for later fetches.
		provider, err := oidc.NewProvider(oidc.ClientContext(context.Background(), o.client), o.settings.Issuer)
		if err != nil {
			return nil, fmt.Errorf("provider discovery: %s", oidcErrorSummary(err))
		}
		if u, err := url.Parse(provider.Endpoint().AuthURL); err != nil || u.Scheme != "https" {
			return nil, errors.New("provider discovery: the authorization endpoint is not https")
		}
		var meta struct {
			Scopes []string `json:"scopes_supported"`
		}
		if err := provider.Claims(&meta); err != nil {
			return nil, errors.New("provider discovery: unreadable metadata")
		}
		// Authelia releases groups for the "groups" scope; Keycloak rejects a
		// scope it does not know, and Authentik carries groups in "profile".
		// A provider that lists no scopes at all is asked for "profile".
		scopes := []string{oidc.ScopeOpenID}
		switch {
		case slices.Contains(meta.Scopes, "groups"):
			scopes = append(scopes, "groups")
		case len(meta.Scopes) == 0 || slices.Contains(meta.Scopes, "profile"):
			scopes = append(scopes, "profile")
		}
		p := &oidcProvider{
			provider: provider,
			oauth: &oauth2.Config{
				ClientID:     o.settings.ClientID,
				ClientSecret: o.settings.ClientSecret,
				Endpoint:     provider.Endpoint(),
				RedirectURL:  o.settings.RedirectURI,
				Scopes:       scopes,
			},
			verifier: provider.Verifier(&oidc.Config{ClientID: o.settings.ClientID}),
		}
		o.mu.Lock()
		o.provider = p
		o.mu.Unlock()
		return p, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*oidcProvider), nil
}

// Start begins a login: it returns the provider URL to send the browser to and
// its flow cookie.
func (o *OIDC) Start() (authURL string, cookie *http.Cookie, err error) {
	p, err := o.discover()
	if err != nil {
		return "", nil, err
	}
	// GenerateVerifier is 32 random bytes, base64url: right for all three.
	state := oauth2.GenerateVerifier()
	flow := OIDCFlow{nonce: oauth2.GenerateVerifier(), verifier: oauth2.GenerateVerifier()}
	sealed, err := o.sealFlow(state, flow)
	if err != nil {
		return "", nil, errors.New("could not encrypt the flow cookie")
	}
	return p.oauth.AuthCodeURL(state, oidc.Nonce(flow.nonce), oauth2.S256ChallengeOption(flow.verifier)),
		o.FlowCookie(state, sealed, int(OIDCFlowTTL.Seconds())), nil
}

// flowCipher derives the key for one login from its state. A state is random
// and sealed once, so no key comes near the 2^32 messages AES-GCM allows it,
// however many logins are started, and there is no key to count or rotate.
func (o *OIDC) flowCipher(state string) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, o.flowKey[:], nil, "streamnzb oidc flow "+state, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (o *OIDC) sealFlow(state string, flow OIDCFlow) (string, error) {
	aead, err := o.flowCipher(state)
	if err != nil {
		return "", err
	}
	plain := binary.BigEndian.AppendUint64(nil, uint64(o.now().Add(OIDCFlowTTL).Unix()))
	plain = append(plain, flow.nonce+flow.verifier...)
	return oidcEncoding.EncodeToString(aead.Seal(nil, nil, plain, []byte(state))), nil
}

// OpenFlow returns the login that began with state, if this browser holds its
// cookie and it has not expired. It does not use the login up: the caller
// clears the cookie, and the provider accepts each authorization code once.
func (o *OIDC) OpenFlow(r *http.Request, state string) (OIDCFlow, bool) {
	// Length first: the caller chooses the state, and decoding allocates for all of it.
	if len(state) != oidcSecretLen {
		return OIDCFlow{}, false
	}
	if raw, err := oidcEncoding.DecodeString(state); err != nil || len(raw) != 32 {
		return OIDCFlow{}, false
	}
	cookie, err := r.Cookie(OIDCFlowCookieName(state))
	if err != nil || len(cookie.Value) != oidcEncoding.EncodedLen(oidcFlowLen+oidcSealOverhead) {
		return OIDCFlow{}, false
	}
	sealed, err := oidcEncoding.DecodeString(cookie.Value)
	if err != nil {
		return OIDCFlow{}, false
	}
	aead, err := o.flowCipher(state)
	if err != nil {
		return OIDCFlow{}, false
	}
	plain, err := aead.Open(nil, nil, sealed, []byte(state))
	if err != nil || len(plain) != oidcFlowLen {
		return OIDCFlow{}, false
	}
	if o.now().Unix() >= int64(binary.BigEndian.Uint64(plain)) {
		return OIDCFlow{}, false
	}
	secrets := string(plain[8:])
	return OIDCFlow{nonce: secrets[:oidcSecretLen], verifier: secrets[oidcSecretLen:]}, true
}

// Complete exchanges the code and returns the subject of an admin-group
// member. Errors are safe to log: they carry no code, token or secret, and
// quote nothing the provider sent.
func (o *OIDC) Complete(ctx context.Context, flow OIDCFlow, code string) (string, error) {
	p, err := o.discover()
	if err != nil {
		return "", err
	}
	ctx = oidc.ClientContext(ctx, o.client)
	token, err := p.oauth.Exchange(ctx, code, oauth2.VerifierOption(flow.verifier))
	if err != nil {
		return "", fmt.Errorf("token exchange: %s", oidcErrorSummary(err))
	}
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		return "", errors.New("token exchange: no ID token")
	}
	// Signature, issuer, audience and expiry.
	id, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		return "", fmt.Errorf("ID token: %s", oidcErrorSummary(err))
	}

	// The rest is left to the caller by the library.
	if subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(flow.nonce)) != 1 {
		return "", errors.New("ID token: wrong nonce")
	}
	if id.Subject == "" {
		return "", errors.New("ID token: no subject")
	}
	if len(id.Audience) != 1 {
		return "", errors.New("ID token: has audiences besides this client")
	}
	var claims map[string]json.RawMessage
	if err := id.Claims(&claims); err != nil {
		return "", errors.New("ID token: unreadable claims")
	}
	if azp, present := claims["azp"]; present {
		var party string
		if json.Unmarshal(azp, &party) != nil || party != o.settings.ClientID {
			return "", errors.New("ID token: issued to another party")
		}
	}

	// UserInfo only when the claim is absent; a present one is final.
	groups, present := claims["groups"]
	if !present {
		info, err := p.provider.UserInfo(ctx, oauth2.StaticTokenSource(token))
		if err != nil {
			return "", fmt.Errorf("userinfo: %s", oidcErrorSummary(err))
		}
		if info.Subject != id.Subject {
			return "", errors.New("userinfo: subject does not match the ID token")
		}
		var extra map[string]json.RawMessage
		if err := info.Claims(&extra); err != nil {
			return "", errors.New("userinfo: unreadable claims")
		}
		groups = extra["groups"]
	}
	if err := requireGroup(groups, o.settings.AdminGroup); err != nil {
		return "", err
	}
	return id.Subject, nil
}

// requireGroup accepts only an array of strings containing want exactly.
func requireGroup(raw json.RawMessage, want string) error {
	if raw == nil {
		return errors.New("no groups claim")
	}
	var list []any
	if err := json.Unmarshal(raw, &list); err != nil {
		return errors.New("the groups claim is not an array")
	}
	member := false
	for _, v := range list {
		group, ok := v.(string)
		if !ok {
			return errors.New("the groups claim holds something other than strings")
		}
		member = member || group == want
	}
	if !member {
		return errors.New("not a member of the admin group")
	}
	return nil
}

// oidcErrorSummary says what went wrong in fixed words. The libraries quote
// what the provider sent, which can echo credentials or break a log line.
func oidcErrorSummary(err error) string {
	var (
		refused     *oauth2.RetrieveError
		issuer      *oidc.IssuerMismatchError
		expired     *oidc.TokenExpiredError
		certificate *tls.CertificateVerificationError
		lookup      *net.DNSError
		system      syscall.Errno
		network     *url.Error
	)
	// The untyped ones are told apart by how the library's own text begins.
	text := err.Error()
	switch {
	case errors.As(err, &refused):
		return fmt.Sprintf("provider refused: status %d, error %q", refused.Response.StatusCode, OIDCErrorCode(refused.ErrorCode))
	case errors.As(err, &issuer):
		return "the provider publishes a different issuer than OIDC_ISSUER"
	case errors.As(err, &expired):
		return "expired"
	case errors.Is(err, errOIDCNotHTTPS):
		return errOIDCNotHTTPS.Error()
	case errors.As(err, &certificate):
		return "certificate not trusted, or for another host"
	case errors.As(err, &lookup):
		return "host name lookup failed"
	case errors.As(err, &network) && network.Timeout():
		return "timed out"
	case errors.As(err, &system):
		return "connection failed: " + system.Error()
	case network != nil:
		return "request failed"
	case strings.HasPrefix(text, "oidc: id token issued by a different provider"):
		return "issued by a different provider"
	case strings.HasPrefix(text, "oidc: expected audience"):
		return "issued for another client"
	case strings.HasPrefix(text, "failed to verify signature: fetching keys"):
		return "could not fetch the signing keys"
	case strings.HasPrefix(text, "failed to verify signature"):
		return "signature not verified"
	}
	var status int
	if n, _ := fmt.Sscanf(text, "%3d ", &status); n == 1 {
		return fmt.Sprintf("provider answered with status %d", status)
	}
	return "unusable response"
}

// oidcErrorCodes are those of RFC 6749 (4.1.2.1, 5.2) and OpenID Connect Core
// (3.1.2.6).
var oidcErrorCodes = []string{
	"access_denied", "invalid_client", "invalid_grant", "invalid_request", "invalid_scope",
	"server_error", "temporarily_unavailable", "unauthorized_client",
	"unsupported_grant_type", "unsupported_response_type",
	"account_selection_required", "consent_required", "interaction_required",
	"invalid_request_object", "invalid_request_uri", "login_required",
	"registration_not_supported", "request_not_supported", "request_uri_not_supported",
}

// OIDCErrorCode makes an error code safe to log: a standard one, or none, is
// kept as it is, and anything else is replaced.
func OIDCErrorCode(code string) string {
	if code == "" || slices.Contains(oidcErrorCodes, code) {
		return code
	}
	return "unrecognized"
}

// OIDCFlowCookieName gives each login its own cookie, so that one started in a
// second tab does not overwrite the first.
func OIDCFlowCookieName(state string) string {
	return OIDCCookieName + "_" + state[:min(len(state), 16)]
}

// FlowCookie carries the sealed flow. It is Lax because the provider's redirect
// back is a cross-site navigation, which would not carry a Strict cookie.
func (o *OIDC) FlowCookie(state, sealed string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     OIDCFlowCookieName(state),
		Value:    sealed,
		Path:     o.redirect().EscapedPath(),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}

// LoginURL is where the dashboard's SSO button goes. It is built from the
// redirect URI, so the flow cookie is set on the host the provider returns to.
func (o *OIDC) LoginURL() string {
	u := o.redirect()
	u.Path = strings.TrimSuffix(u.Path, "callback") + "start"
	return u.String()
}

// HomePath is the dashboard root, the only place a login ever lands.
func (o *OIDC) HomePath() string {
	return strings.TrimSuffix(o.redirect().EscapedPath(), strings.TrimPrefix(env.OIDCCallbackPath, "/"))
}

// redirect parses the redirect URI, which env.OIDC has validated.
func (o *OIDC) redirect() *url.URL {
	u, err := url.Parse(o.settings.RedirectURI)
	if err != nil {
		return &url.URL{}
	}
	return u
}

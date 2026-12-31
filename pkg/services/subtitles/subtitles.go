// Package subtitles looks up external subtitles from operator-configured
// Stremio-compatible subtitle add-ons.
//
// It is on-demand only: nothing here runs until a client asks for subtitles, and
// nothing a provider answers is kept: every lookup asks the manifest and the
// subtitles endpoint afresh. The one thing remembered is a short pause per
// provider, after a rate limit or a network failure.
//
// A provider is chosen and trusted by the administrator. Its manifest URL may
// embed a credential, so no URL, and no error that embeds one, is ever logged or
// returned. Subtitle files are delivered as direct provider URLs and are not
// checked for credentials: a provider that puts its own into them exposes them
// to the player, which is part of what trusting a provider means.
package subtitles

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/httpx"
	"streamnzb/pkg/core/logger"
)

const (
	// MaxProviders bounds the configured list, and with it the fan-out of one lookup.
	MaxProviders = 5

	maxURLLen      = 2048
	maxHostLen     = 253
	maxNameLen     = 40
	maxBody        = 2 << 20   // largest subtitles response accepted
	maxManifest    = 512 << 10 // largest manifest accepted
	maxPerProvider = 200       // subtitles kept from one provider
	maxScanned     = 1000      // entries examined per provider, valid or not
	maxIDLen       = 256
	maxLangLen     = 32
	maxFilename    = 255
	maxRedirects   = 3

	// Manifest bounds, applied while decoding: resource entries examined,
	// subtitles declarations kept, strings per list and bytes per string. A
	// manifest beyond them is rejected, not truncated.
	maxResources = 64
	maxDecls     = 16
	maxDeclItems = 32
	maxDeclLen   = 64

	providerTimeout = 8 * time.Second
	gracePeriod     = 2 * time.Second // left to the others once a provider has answered with tracks
	maxInFlight     = 8               // outbound requests across all concurrent lookups
	maxActive       = 8               // lookups admitted at once (see Admit)
	maxWaiting      = 16              // lookups queued for admission

	backoffMax   = 15 * time.Minute
	backoffFloor = time.Minute
	backoffSlots = 4 * MaxProviders
	failurePause = 30 * time.Second // after a timeout or connection failure
	maxQueued    = time.Second      // slot waiting beyond which a spent budget is not the provider's fault
)

// ErrBusy is returned by Admit when the lookup queue is full.
var ErrBusy = errors.New("subtitle lookups are busy")

var (
	typeRe     = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	idRe       = regexp.MustCompile(`^[A-Za-z0-9:._-]{1,64}$`)
	videoHashR = regexp.MustCompile(`^[0-9a-fA-F]{16}$`)
)

// now is replaceable in tests.
var now = time.Now

// Subtitle is what is passed on to the client: a locally generated id, the
// direct file URL and the language. Nothing else the provider sent is kept.
type Subtitle struct {
	ID   string `json:"id"`
	URL  string `json:"url"`
	Lang string `json:"lang"`
}

// Request is what the client asked for. Every field is validated before use;
// Extras the protocol does not define never reach this struct.
type Request struct {
	Type      string
	ID        string // video id: tt…, tt…:S:E, kitsu:N:E, …
	VideoHash string
	VideoSize string
	Filename  string
}

// Service is safe for concurrent use; its zero value is ready.
type Service struct {
	// HTTPClient, when set, replaces the guarded client. For tests that need to
	// trust a local TLS stub; the guard itself is covered by the httpx tests.
	HTTPClient func() *http.Client

	sem       chan struct{}
	semOnce   sync.Once
	admit     chan struct{}
	admitOnce sync.Once
	waiting   atomic.Int32

	mu      sync.Mutex
	backoff map[string]time.Time // provider key → no requests before
}

// Admit reserves capacity for one lookup. Call it before any work done on
// behalf of the request (including resolving its certification) and call the
// returned function when finished. At most maxActive lookups run and maxWaiting
// more wait; beyond that it returns ErrBusy at once. A canceled ctx never gets
// capacity and stops the wait.
func (s *Service) Admit(ctx context.Context) (func(), error) {
	s.admitOnce.Do(func() { s.admit = make(chan struct{}, maxActive) })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release := func() { <-s.admit }
	select {
	case s.admit <- struct{}{}:
	default:
		if s.waiting.Add(1) > maxWaiting {
			s.waiting.Add(-1)
			return nil, ErrBusy
		}
		select {
		case s.admit <- struct{}{}:
			s.waiting.Add(-1)
		case <-ctx.Done():
			s.waiting.Add(-1)
			return nil, ctx.Err()
		}
	}
	// A request canceled as it was admitted gives the slot straight back.
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// ValidateProviders checks a configured list without touching the network.
// Keys follow the "section.<index>.field" format the settings UI maps back to
// inputs. Messages never echo the URL.
func ValidateProviders(providers []config.SubtitleProvider) map[string]string {
	errs := make(map[string]string)
	if len(providers) > MaxProviders {
		errs["subtitle_providers"] = fmt.Sprintf("At most %d providers", MaxProviders)
	}
	names := make(map[string]bool)
	urls := make(map[string]bool)
	for i, p := range providers {
		field := func(f string) string { return fmt.Sprintf("subtitle_providers.%d.%s", i, f) }
		name := strings.TrimSpace(p.Name)
		switch {
		case name == "":
			errs[field("name")] = "Name is required"
		case utf8.RuneCountInString(name) > maxNameLen || !cleanText(name): // characters, as the form counts them (it counts UTF-16 units, never more than these)
			errs[field("name")] = fmt.Sprintf("Name must be plain text, up to %d characters", maxNameLen)
		case names[strings.ToLower(name)]:
			errs[field("name")] = "Name is already used by another provider"
		}
		names[strings.ToLower(name)] = true

		u, err := parseManifestURL(p.URL)
		if err != nil {
			errs[field("url")] = err.Error()
			continue
		}
		if key := u.String(); urls[key] {
			errs[field("url")] = "This provider is already configured"
		} else {
			urls[key] = true
		}
	}
	return errs
}

// parseManifestURL returns only fixed messages: url.Parse's own errors quote
// the input, which may contain a credential. What lies between the host and
// /manifest.json is the provider's own configuration and is not interpreted.
func parseManifestURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("URL is required")
	}
	if len(raw) > maxURLLen {
		return nil, errors.New("URL is too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || len(u.Hostname()) > maxHostLen || u.Fragment != "" {
		return nil, errors.New("Must be an https:// manifest URL")
	}
	if u.User != nil {
		return nil, errors.New("Must not contain a username or password")
	}
	// The escaped path, so validation and URL construction see the same suffix.
	if !strings.HasSuffix(u.EscapedPath(), "/manifest.json") {
		return nil, errors.New("Must end with /manifest.json")
	}
	if !validPort(u) {
		return nil, errors.New("Port must be between 1 and 65535")
	}
	return u, nil
}

// validPort accepts a URL without an explicit port or with one in 1-65535.
// url.Parse checks only that a port is numeric, and accepts "host:".
func validPort(u *url.URL) bool {
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	p := u.Port()
	if p == "" {
		return true
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

func cleanText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// provider is one validated configuration entry.
type provider struct {
	name         string
	manifest     *url.URL
	allowPrivate []*net.IPNet   // networks the operator allows for self-hosted providers (catalog_source_networks), read per lookup
	key          string         // sha256 of the manifest URL: identifies the config for backoff without exposing it
	queued       *time.Duration // how long this lookup has waited for outbound slots
}

func newProvider(p config.SubtitleProvider) (provider, bool) {
	u, err := parseManifestURL(p.URL)
	if err != nil {
		return provider{}, false
	}
	return provider{name: strings.TrimSpace(p.Name), manifest: u, key: hashKey(u.String()), queued: new(time.Duration)}, true
}

// resourceURL builds {manifest base}/subtitles/{type}/{id}[/{extras}].json,
// keeping the manifest's own path configuration and query string, which is
// where add-ons keep their language and API-key settings.
func (p provider) resourceURL(req Request, extras string) string {
	base := strings.TrimSuffix(p.manifest.EscapedPath(), "manifest.json")
	var b strings.Builder
	b.WriteString("https://")
	b.WriteString(p.manifest.Host)
	b.WriteString(base)
	b.WriteString("subtitles/")
	b.WriteString(url.PathEscape(req.Type))
	b.WriteString("/")
	b.WriteString(url.PathEscape(req.ID))
	if extras != "" {
		b.WriteString("/")
		b.WriteString(extras)
	}
	b.WriteString(".json")
	if p.manifest.RawQuery != "" {
		b.WriteString("?")
		b.WriteString(p.manifest.RawQuery)
	}
	return b.String()
}

// encodeExtras renders the three extras the protocol defines, each validated
// and dropped when it is not usable. Values are percent-encoded so "&", "=" and
// "/" in a filename cannot change the path structure.
func encodeExtras(req Request) string {
	esc := func(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "+", "%20") }
	var parts []string
	if videoHashR.MatchString(req.VideoHash) {
		parts = append(parts, "videoHash="+strings.ToLower(req.VideoHash))
	}
	if n, err := strconv.ParseInt(req.VideoSize, 10, 64); err == nil && n > 0 {
		parts = append(parts, "videoSize="+strconv.FormatInt(n, 10))
	}
	if f := req.Filename; f != "" && len(f) <= maxFilename && cleanText(f) {
		parts = append(parts, "filename="+esc(f))
	}
	return strings.Join(parts, "&")
}

// graceWindow is one lookup's cutoff, set once by the first usable result.
type graceWindow struct {
	mu     sync.Mutex
	cutoff time.Time
	timer  *time.Timer
	end    context.CancelFunc // cancels the providers still working
}

// accept publishes a usable result and reports whether it is in time. A result
// is ready here: its time is read under the lock, so the order of those times is
// the order in which results set and meet the cutoff. The comparison, not the
// timer, decides: a late timer extends nothing.
func (w *graceWindow) accept() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	ready := now()
	if w.cutoff.IsZero() {
		w.cutoff = ready.Add(gracePeriod)
		w.timer = time.AfterFunc(gracePeriod, w.end)
		return true
	}
	return ready.Before(w.cutoff)
}

// Lookup asks every configured provider that declares the subtitles resource
// for this type and id, in parallel, and returns what they gave. A provider
// that fails, times out or answers badly contributes nothing and never affects
// the others; the result is never nil. The caller must have authorized the
// request before calling: nothing here consults a parental cap. allowPrivate is
// the operator's catalog_source_networks, read by the caller for this request:
// the networks a provider may be reached on besides public addresses.
//
// The first provider to answer with a usable track starts gracePeriod; a result
// ready after that is dropped, and whoever is still working then is canceled,
// which pauses no one.
func (s *Service) Lookup(ctx context.Context, configured []config.SubtitleProvider, allowPrivate []*net.IPNet, req Request) []Subtitle {
	out := []Subtitle{}
	if ctx.Err() != nil || !typeRe.MatchString(req.Type) || !idRe.MatchString(req.ID) {
		return out
	}
	var providers []provider
	for _, c := range configured {
		if len(providers) == MaxProviders {
			break
		}
		if p, ok := newProvider(c); ok {
			p.allowPrivate = allowPrivate
			providers = append(providers, p)
		} else {
			logger.Debug("Subtitle provider skipped: its URL is invalid", "provider", c.Name)
		}
	}
	extras := encodeExtras(req)

	perProvider := make([][]Subtitle, len(providers))
	lctx, cutOff := context.WithCancelCause(ctx)
	defer cutOff(nil)
	grace := graceWindow{end: func() { cutOff(errGraceOver) }}
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Go(func() {
			pctx, cancel := context.WithTimeout(lctx, providerTimeout)
			defer cancel()
			subs, err := s.lookupOne(pctx, p, req, extras)
			if err != nil {
				// Not when the request itself was canceled or ran out of time.
				var down unreachableError
				if errors.As(err, &down) && ctx.Err() == nil {
					s.pause(p.key, failurePause)
				}
				// Being cut off by the grace period is expected, and logging is
				// synchronous: it would hold up the answer. The cause is that of
				// whichever cancellation came first, whatever ends afterwards.
				if !errors.Is(err, errCanceled) || !errors.Is(context.Cause(pctx), errGraceOver) {
					logger.Debug("Subtitle provider failed", "provider", p.name, "reason", err)
				}
				return
			}
			if len(subs) > 0 && grace.accept() {
				perProvider[i] = subs
			}
		})
	}
	wg.Wait() // canceled workers return promptly, giving their slots back
	if grace.timer != nil {
		grace.timer.Stop()
	}

	seen := make(map[string]bool)
	for _, subs := range perProvider {
		for _, sub := range subs {
			if !seen[sub.URL] { // ids are derived from the URL, so they are unique too
				seen[sub.URL] = true
				out = append(out, sub)
			}
		}
	}
	return out
}

// lookupOne reads the manifest, checks that it covers the request, then asks
// the subtitles endpoint. Both are fetched on every call.
func (s *Service) lookupOne(ctx context.Context, p provider, req Request, extras string) ([]Subtitle, error) {
	if s.blocked(p.key) {
		return nil, errBackingOff
	}
	var m *manifest
	if err := s.get(ctx, p, p.manifest.String(), maxManifest, func(r io.Reader) (err error) {
		m, err = parseManifest(r)
		return err
	}); err != nil {
		return nil, err
	}
	if !m.supports(req.Type, req.ID) {
		return nil, nil
	}
	var subs []Subtitle
	err := s.get(ctx, p, p.resourceURL(req, extras), maxBody, func(r io.Reader) (err error) {
		subs, err = parseSubtitles(r)
		return err
	})
	return subs, err
}

func hashKey(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// localID is the id a client sees: 128 bits of the URL's hash, so it depends on
// the file alone, not on the provider, its own ids or the order of the list.
func localID(subtitleURL string) string {
	sum := sha256.Sum256([]byte(subtitleURL))
	return hex.EncodeToString(sum[:16])
}

var (
	errBadResponse = errors.New("response is not valid")
	errTooLarge    = errors.New("response is too large")
	errRedirect    = errors.New("redirect not allowed")
	errBackingOff  = errors.New("backing off")
	errCanceled    = errors.New("canceled")
	errGraceOver   = errors.New("grace period over") // why Lookup cancels the providers still working
)

// bounded reads at most limit bytes and fails with errTooLarge, for good, once
// the body has more, so a cut-off tail is never mistaken for the end of the input.
type bounded struct {
	r    io.Reader
	left int64 // bytes still allowed; negative once the limit was crossed
	err  error // what the underlying read failed with, which a decoder may hide

	ctxErr func() error // the request context's error
	done   error        // what ctxErr said when err was observed
}

func (b *bounded) Read(p []byte) (int, error) {
	if b.left < 0 {
		return 0, errTooLarge
	}
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF && b.err == nil {
		b.err, b.done = err, b.ctxErr()
	}
	if int64(n) > b.left {
		n, b.left = int(b.left), -1
		return n, errTooLarge
	}
	b.left -= int64(n)
	return n, err
}

// The JSON helpers below read one top-level object with a json.Decoder and no
// intermediate collections; any structural problem is errBadResponse.

func delim(dec *json.Decoder, want json.Delim) bool {
	t, err := dec.Token()
	return err == nil && t == want
}

func key(dec *json.Decoder) (string, bool) {
	t, err := dec.Token()
	k, ok := t.(string)
	return k, err == nil && ok
}

func skip(dec *json.Decoder) error {
	var raw json.RawMessage
	return dec.Decode(&raw)
}

// finish checks the closing brace and that nothing but whitespace follows it.
func finish(dec *json.Decoder) error {
	if !delim(dec, '}') {
		return errBadResponse
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if errors.Is(err, errTooLarge) {
			return err
		}
		return errBadResponse
	}
	return nil
}

// parseSubtitles requires one complete top-level object with a "subtitles"
// array (a missing or null list, an error object or any other shape is an
// error; an explicit empty array is a valid answer) and keeps only well-formed
// entries and only the fields it needs. Unknown fields are ignored and one
// malformed entry cannot discard the list. At most maxScanned entries are
// examined (the rest are read past) and maxPerProvider kept, see selectTracks.
func parseSubtitles(r io.Reader) ([]Subtitle, error) {
	subs := []Subtitle{}
	seen := make(map[string]bool) // copies of one link do not use up maxPerProvider
	dec := json.NewDecoder(r)
	if !delim(dec, '{') {
		return nil, errBadResponse
	}
	found := false
	for dec.More() {
		k, ok := key(dec)
		if !ok {
			return nil, errBadResponse
		}
		if k != "subtitles" {
			if err := skip(dec); err != nil {
				return nil, errBadResponse
			}
			continue
		}
		// A second list would start its own count of entries examined.
		if found || !delim(dec, '[') {
			return nil, errBadResponse
		}
		found = true
		scanned := 0
		for dec.More() {
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return nil, errBadResponse
			}
			if scanned++; scanned > maxScanned {
				continue
			}
			if sub, ok := parseEntry(raw); ok && !seen[sub.URL] {
				seen[sub.URL] = true
				subs = append(subs, sub)
			}
		}
		if !delim(dec, ']') {
			return nil, errBadResponse
		}
	}
	if err := finish(dec); err != nil || !found {
		return nil, errors.Join(err, errBadResponse)
	}
	return selectTracks(subs), nil
}

// selectTracks cuts a provider's tracks to maxPerProvider without letting common
// languages crowd out the others: each language's first track is taken, then
// the earliest of the rest, and the provider's order is kept.
func selectTracks(subs []Subtitle) []Subtitle {
	if len(subs) <= maxPerProvider {
		return subs
	}
	take := make([]bool, len(subs))
	room := maxPerProvider
	seen := make(map[string]bool)
	for i, s := range subs {
		if room > 0 && !seen[s.Lang] {
			seen[s.Lang], take[i] = true, true
			room--
		}
	}
	out := make([]Subtitle, 0, maxPerProvider)
	for i, s := range subs {
		if !take[i] {
			if room == 0 {
				continue
			}
			room--
		}
		out = append(out, s)
	}
	return out
}

// parseEntry validates one subtitle object. The provider's id is checked for
// presence (the protocol requires it) but not kept: the id sent to clients is
// derived from the URL.
func parseEntry(raw json.RawMessage) (Subtitle, bool) {
	var e struct {
		ID   string `json:"id"`
		URL  string `json:"url"`
		Lang string `json:"lang"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return Subtitle{}, false
	}
	if e.ID == "" || len(e.ID) > maxIDLen || !cleanText(e.ID) ||
		e.Lang == "" || len(e.Lang) > maxLangLen || !cleanText(e.Lang) ||
		!safeSubtitleURL(e.URL) {
		return Subtitle{}, false
	}
	return Subtitle{ID: localID(e.URL), URL: e.URL, Lang: e.Lang}, true
}

// safeSubtitleURL accepts only well-formed https URLs a client may fetch directly.
// The host is not restricted: a self-hosted provider may return a file on its own
// network, and StreamNZB never fetches it. Where the host resolves is for the
// player's own network to decide, so that remains a trust boundary (see
// docs/integrations.md).
func safeSubtitleURL(raw string) bool {
	if raw == "" || len(raw) > maxURLLen || !cleanText(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	// url.Parse checks the escapes of everything but the query.
	_, err = url.QueryUnescape(u.RawQuery)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Hostname() != "" && len(u.Hostname()) <= maxHostLen && validPort(u)
}

// confine copies a client and limits its redirects: bounded hops, https only,
// no userinfo, and never off the origin that was asked (a manifest or lookup URL
// can carry the operator's credential, and Go would otherwise send it onward as a
// Referer or follow it to another host). The shared client is not modified.
func confine(c *http.Client) *http.Client {
	cc := *c
	base := c.CheckRedirect
	cc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if base != nil {
			if err := base(req, via); err != nil {
				return err
			}
		}
		req.Header.Del("Referer")
		if len(via) > maxRedirects || req.URL.Scheme != "https" || req.URL.User != nil || !sameOrigin(req.URL, via[0].URL) {
			return errRedirect
		}
		return nil
	}
	return &cc
}

// sameOrigin compares hostname (case-insensitively) and effective port, so an
// implicit https port, an explicit :443 and ":0443" are one origin. Both URLs
// are https.
func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) int {
		if n, err := strconv.Atoi(u.Port()); err == nil {
			return n
		}
		return 443 // url.Parse guarantees a numeric port, so this is the absent one
	}
	return strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// get performs one guarded GET and hands the body, bounded to limit bytes, to
// decode. It sends nothing from the inbound request: no token, cookie,
// authorization header or client address. A backoff is re-checked once the
// outbound slot is won, since a pause may have started while this request queued,
// and a canceled request never starts one.
func (s *Service) get(ctx context.Context, p provider, rawURL string, limit int64, decode func(io.Reader) error) error {
	s.semOnce.Do(func() { s.sem = make(chan struct{}, maxInFlight) })
	select {
	case s.sem <- struct{}{}:
	default:
		start := time.Now()
		select {
		case s.sem <- struct{}{}:
			*p.queued += time.Since(start)
		case <-ctx.Done():
			return sanitize(ctx.Err())
		}
	}
	defer func() { <-s.sem }()
	if err := ctx.Err(); err != nil {
		return sanitize(err)
	}
	if s.blocked(p.key) {
		return errBackingOff
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return errors.New("invalid request")
	}
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", "StreamNZB")
	var client *http.Client
	if s.HTTPClient != nil {
		client = s.HTTPClient()
	} else {
		client = httpx.GuardedClient(providerTimeout, p.allowPrivate)
	}
	resp, err := confine(client).Do(httpReq)
	if err != nil {
		return failure(ctx.Err(), p, err) // observed here
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		s.backOff(p.key, resp.Header.Get("Retry-After"))
		return errors.New("rate limited")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	body := &bounded{r: resp.Body, left: limit, ctxErr: ctx.Err}
	if err := decode(body); err != nil {
		if body.err != nil {
			return failure(body.done, p, body.err)
		}
		return sanitize(err)
	}
	return nil
}

// unreachableError marks a sanitized failure that is the provider's to pause for.
type unreachableError struct{ error }

// failure sanitizes a transport error, marking a timeout or connection failure
// that can be attributed to the provider. Certificate, redirect and
// address-guard refusals are not marked.
//
// done is the request context's error at the moment err was observed, not now:
// a request already canceled then blames no one, whatever err looks like;
// otherwise err itself decides. Which of a transport failure and a cancellation
// that land together came first cannot be told.
//
// shortcut: a lookup that waited more than maxQueued in total for outbound slots
// blames a spent budget on local contention; a later, less delayed one catches a
// provider that really is down.
func failure(done error, p provider, err error) error {
	if errors.Is(done, context.Canceled) {
		return errCanceled
	}
	var (
		netErr net.Error
		dnsErr *net.DNSError
		opErr  *net.OpError
	)
	network := errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) ||
		errors.As(err, &dnsErr) || errors.As(err, &opErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	if !network || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), nonPublic) ||
		(done != nil && *p.queued > maxQueued) {
		return sanitize(err)
	}
	return unreachableError{sanitize(err)}
}

// nonPublic is what the dial guard's refusal says.
const nonPublic = "non-public address"

// sanitize reduces any error from a provider exchange to a fixed category. What
// the standard library reports carries the request URL, the host name looked up or
// text a provider chose, and any of those can be, or hold, a credential: the name
// of a provider's host is as much part of its configuration as its path. Nothing
// of the original is kept.
func sanitize(err error) error {
	var (
		netErr  net.Error
		dnsErr  *net.DNSError
		opErr   *net.OpError
		verify  *tls.CertificateVerificationError
		record  tls.RecordHeaderError
		unknown x509.UnknownAuthorityError
		host    x509.HostnameError
		invalid x509.CertificateInvalidError
	)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return errCanceled
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return errors.New("timed out")
	case errors.Is(err, errTooLarge):
		return errTooLarge
	case errors.Is(err, errBadResponse):
		return errBadResponse
	case errors.Is(err, errRedirect):
		return errRedirect
	case errors.As(err, &dnsErr):
		return errors.New("DNS lookup failed")
	case errors.As(err, &verify), errors.As(err, &record), errors.As(err, &unknown), errors.As(err, &host), errors.As(err, &invalid):
		return errors.New("TLS failure")
	// The dial guard's own refusal; its text is StreamNZB's, and names an address, not a URL.
	case strings.Contains(err.Error(), nonPublic):
		return errors.New("refused: not a public address")
	case errors.As(err, &opErr):
		return errors.New("connection failed")
	}
	return errors.New("request failed")
}

func (s *Service) blocked(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.backoff[key]
	if ok && !now().Before(until) {
		delete(s.backoff, key)
		return false
	}
	return ok
}

// retryAfter reads Retry-After as delta-seconds or an HTTP date, clamped to
// backoffMax before any Duration arithmetic. A valid value that is zero or in
// the past still waits a second; a missing or invalid one, a negative number
// included, waits backoffFloor.
func retryAfter(v string, at time.Time) time.Duration {
	v = strings.TrimSpace(v)
	d := backoffFloor
	n, err := strconv.ParseInt(v, 10, 64)
	switch {
	case err == nil && n >= 0:
		d = time.Duration(min(n, int64(backoffMax/time.Second))) * time.Second
	// ParseInt reports a range error before it reaches trailing junk.
	case errors.Is(err, strconv.ErrRange) && strings.Trim(strings.TrimPrefix(v, "+"), "0123456789") == "":
		d = backoffMax
	case err != nil:
		if t, err := http.ParseTime(v); err == nil {
			d = min(t.Sub(at), backoffMax)
		}
	}
	return max(d, time.Second)
}

// backOff pauses a provider after a 429.
func (s *Service) backOff(key, header string) {
	s.pause(key, retryAfter(header, now()))
}

// pause stops requests to a provider for d; it never shortens a pause that is
// still running. State is bounded: expired entries are dropped first, and when
// still full the entry closest to expiry goes, so one provider's active backoff
// is not discarded for another's.
func (s *Service) pause(key string, d time.Duration) {
	at := now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.backoff == nil {
		s.backoff = make(map[string]time.Time)
	}
	for k, until := range s.backoff {
		if !at.Before(until) {
			delete(s.backoff, k)
		}
	}
	until := at.Add(d)
	if cur, exists := s.backoff[key]; exists {
		if cur.After(until) {
			until = cur
		}
	} else if len(s.backoff) >= backoffSlots {
		var oldest string
		for k, u := range s.backoff {
			if oldest == "" || u.Before(s.backoff[oldest]) {
				oldest = k
			}
		}
		delete(s.backoff, oldest)
	}
	s.backoff[key] = until
}

// manifest is the part of a provider's manifest used to decide whether to ask it.
type manifest struct {
	types, idPrefixes []string // the manifest's own, which a bare "subtitles" resource inherits
	resources         []resource
}

type resource struct {
	inherit           bool // declared as the bare string "subtitles"
	types, idPrefixes []string
}

// parseManifest follows the Stremio manifest rules: a bare "subtitles" resource
// is scoped by the manifest's types and idPrefixes; an object resource by its own
// types and idPrefixes only, an omitted idPrefixes meaning every id. The
// document is read as a stream and the bounds above apply as it is read.
func parseManifest(r io.Reader) (*manifest, error) {
	dec := json.NewDecoder(r)
	if !delim(dec, '{') {
		return nil, errBadResponse
	}
	m := &manifest{}
	found := false
	for dec.More() {
		k, ok := key(dec)
		if !ok {
			return nil, errBadResponse
		}
		var err error
		switch k {
		case "resources":
			// A second list would start its own count of entries.
			if found {
				return nil, errBadResponse
			}
			found = true
			err = m.readResources(dec)
		case "types":
			m.types, err = readStrings(dec)
		case "idPrefixes":
			m.idPrefixes, err = readStrings(dec)
		default:
			err = skip(dec)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := finish(dec); err != nil || !found {
		return nil, errors.Join(err, errBadResponse)
	}
	return m, nil
}

func (m *manifest) readResources(dec *json.Decoder) error {
	if !delim(dec, '[') {
		return errBadResponse
	}
	for n := 0; dec.More(); n++ {
		if n >= maxResources {
			return errTooLarge
		}
		t, err := dec.Token()
		if err != nil {
			return errBadResponse
		}
		var res resource
		switch v := t.(type) {
		case string:
			if v != "subtitles" {
				continue
			}
			res.inherit = true
		case json.Delim:
			if v != '{' {
				return errBadResponse
			}
			isSubtitles := false
			for dec.More() {
				k, ok := key(dec)
				if !ok {
					return errBadResponse
				}
				switch k {
				case "name":
					var name string
					if dec.Decode(&name) != nil {
						return errBadResponse
					}
					isSubtitles = name == "subtitles"
				case "types":
					res.types, err = readStrings(dec)
				case "idPrefixes":
					res.idPrefixes, err = readStrings(dec)
				default:
					err = skip(dec)
				}
				if err != nil {
					return err
				}
			}
			if !delim(dec, '}') {
				return errBadResponse
			}
			if !isSubtitles {
				continue
			}
		default:
			return errBadResponse
		}
		if len(m.resources) >= maxDecls {
			return errTooLarge
		}
		m.resources = append(m.resources, res)
	}
	if !delim(dec, ']') {
		return errBadResponse
	}
	return nil
}

// readStrings reads an array of short strings, at most maxDeclItems of them, or
// null. A longer list or string is an error: it is checked as each element is
// read, before a large list can be built.
func readStrings(dec *json.Decoder) ([]string, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, errBadResponse
	}
	if t == nil {
		return nil, nil
	}
	if t != json.Delim('[') {
		return nil, errBadResponse
	}
	var out []string
	for dec.More() {
		var v any
		if dec.Decode(&v) != nil {
			return nil, errBadResponse
		}
		s, ok := v.(string) // a null or other non-string element is malformed, not an empty prefix that matches every id
		if !ok {
			return nil, errBadResponse
		}
		if len(out) >= maxDeclItems || len(s) > maxDeclLen {
			return nil, errTooLarge
		}
		out = append(out, s)
	}
	if !delim(dec, ']') {
		return nil, errBadResponse
	}
	return out, nil
}

// supports reports whether some subtitles declaration covers the type and id.
// A declaration with no types covers nothing; one with no idPrefixes covers every id.
func (m *manifest) supports(typ, id string) bool {
	for _, r := range m.resources {
		types, prefixes := r.types, r.idPrefixes
		if r.inherit {
			types, prefixes = m.types, m.idPrefixes
		}
		if !slices.Contains(types, typ) {
			continue
		}
		if len(prefixes) == 0 {
			return true
		}
		for _, prefix := range prefixes {
			if strings.HasPrefix(id, prefix) {
				return true
			}
		}
	}
	return false
}

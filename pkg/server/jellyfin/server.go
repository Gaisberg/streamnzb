// Package jellyfin serves a stream's catalogs, metadata and playback as a
// Jellyfin server, so Jellyfin clients — Swiftfin, Infuse, Findroid, the
// Android TV app — can use StreamNZB without a Stremio client in between.
//
// It is a translation layer, not a second server: every listing, detail page
// and play request maps onto what the Stremio addon already answers, through
// the facade in pkg/server/stremio. What Jellyfin calls a library is a
// catalog, a media source is a ranked release candidate, and the stream URL
// is the addon's /play/ slot with a different door. The layer keeps one thing
// of its own — playback progress — because Stremio clients keep theirs
// locally while Jellyfin clients expect the server to.
package jellyfin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/server/stremio"
)

// Mount is the path prefix the server is served under. A Jellyfin client is
// pointed at the StreamNZB URL plus this prefix, e.g. https://host/jellyfin.
const Mount = "/jellyfin/"

const (
	// reportedVersion is the Jellyfin release the layer answers as. Clients
	// gate on it hard: the Kotlin SDK every Android client is built on refuses
	// a server below its minimumVersion, which is 12.0.0 since Jellyfin 12
	// shipped, and the check is a plain "version < minimum". Reporting less
	// means a client never gets past the handshake to find out what is
	// actually implemented here.
	//
	// Answering as 12.0 does not mean emulating it: what 12.0 removed — the
	// /emby route prefix, the legacy token headers — is still accepted here,
	// which only makes the layer more permissive than the version it claims.
	// A client that calls a 12.0 route this layer lacks gets a 404, logged as
	// an unhandled route.
	reportedVersion = "12.0.0"
	serverName      = "StreamNZB"
	jsonMediaType   = "application/json; charset=utf-8"
)

// Streams authenticates logins. *auth.StreamManager satisfies it.
type Streams interface {
	AuthenticateStream(username, password string) (*auth.Stream, error)
	AuthenticateToken(token, adminUsername, adminToken string) (*auth.Stream, error)
}

// Catalog is the slice of the Stremio addon the layer is built on.
// *stremio.Server satisfies it.
type Catalog interface {
	EnabledCatalogs(stream *auth.Stream) ([]stremio.CatalogDef, error)
	SearchCatalogs(stream *auth.Stream) []stremio.CatalogDef
	Genres(stream *auth.Stream, contentType string) ([]stremio.Genre, error)
	// VerifiedGenres is Genres for a listing that names its rows with them
	// (a person's filmography): a damaged list is an error, and the read ends
	// with ctx.
	VerifiedGenres(ctx context.Context, stream *auth.Stream, contentType string) ([]stremio.Genre, error)
	Catalog(ctx context.Context, stream *auth.Stream, catalogID, contentType, search string, skip int) ([]stremio.MetaPreview, error)
	Meta(ctx context.Context, stream *auth.Stream, contentType, id string) (*stremio.MetaObject, error)
	// Person reads a TMDB person; stremio.ErrPersonNotFound when there is none.
	Person(stream *auth.Stream, tmdbID int) (*stremio.PersonDetails, error)
	// Filmography lists a TMDB person's credits of the asked content types as
	// catalog rows; stremio.ErrPersonNotFound when there is no such person.
	Filmography(ctx context.Context, stream *auth.Stream, tmdbID int, movies, series bool) ([]stremio.MetaPreview, error)
	Playlist(ctx context.Context, stream *auth.Stream, contentType, id string) (*stremio.PlaylistView, error)
	PlaylistCached(stream *auth.Stream, contentType, id string) (*stremio.PlaylistView, bool)
	ServePlay(w http.ResponseWriter, r *http.Request, stream *auth.Stream, slotPath string, opts stremio.PlayServeOptions)
	// ReportClientPlayback hands a client's own playback report to the
	// stream's watch-tracking targets. It must not block.
	ReportClientPlayback(stream *auth.Stream, report stremio.ClientPlayback)
}

// Playstate persists playback progress and favourites.
// *persistence.JellyfinPlaystateStore satisfies it; a nil store is tolerated
// and simply remembers nothing.
type Playstate interface {
	Upsert(state persistence.JellyfinPlaystate) error
	Get(streamName, itemID string) (persistence.JellyfinPlaystate, bool)
	GetWithError(streamName, itemID string) (persistence.JellyfinPlaystate, bool, error)
	ListResume(streamName string, limit int) []persistence.JellyfinPlaystate
	ListForStream(streamName string) []persistence.JellyfinPlaystate
	SetPlayed(streamName, itemID, contentType, contentID string, played bool) error
	MarkPlayedMany(streamName string, items []persistence.JellyfinPlaystate) error
	ListPrefix(streamName, prefix string) ([]persistence.JellyfinPlaystate, error)
	ClearPlayedPrefix(streamName, prefix string) (int64, error)
	SetFavorite(streamName, itemID, contentType, contentID string, favorite bool) error
	SetLikes(streamName, itemID, contentType, contentID string, likes *bool) error
	ListFavorites(streamName string) []persistence.JellyfinPlaystate
}

// UserConfig persists the user-configuration fields a client may change.
// *persistence.JellyfinPlaystateStore satisfies it; a nil store is tolerated
// and every stream is served the defaults.
type UserConfig interface {
	GetUserConfig(streamName string) (persistence.JellyfinUserConfig, error)
	UpdateUserConfig(streamName string, update func(current persistence.JellyfinUserConfig) persistence.JellyfinUserConfig) error
}

// Options wires the server to the live process state. Config-derived fields
// are functions so a config reload reaches them without a rebind.
type Options struct {
	// ServerID is the stable id clients key their saved servers on.
	ServerID func() string
	// BaseURL is the externally reachable address of this StreamNZB, used to
	// build the absolute stream URL a media source carries. Read per request
	// so a reconfigured base URL reaches it without a restart.
	BaseURL func() string
	// Admin returns the dashboard login: username, password hash and token.
	// The admin signs in with the dashboard credentials and is served as the
	// admin stream, the same as in the Stremio addon.
	Admin func() (username, passwordHash, token string)
	// MaxPlaybackSources caps how many ranked candidates a media-source list
	// carries; read per request. A nil or non-positive value falls back to
	// defaultMaxPlaybackSources.
	MaxPlaybackSources func() int
	// ResolveOnOpen runs the search when a title page is opened, instead of
	// waiting for PlaybackInfo; read per request. A nil value means off.
	ResolveOnOpen func() bool

	Streams   Streams
	Catalog   Catalog
	Playstate Playstate
	// UserConfig keeps each stream's language and subtitle preferences.
	UserConfig UserConfig
	// Version is the StreamNZB version, reported alongside the Jellyfin one.
	Version string
}

// Server is the Jellyfin-compatible HTTP surface.
type Server struct {
	opts     Options
	images   *imageTags
	progress *progressDebounce
}

func New(opts Options) *Server {
	return &Server{opts: opts, images: newImageTags(), progress: newProgressDebounce()}
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serve)
}

// baseURL is the externally reachable address, without a trailing slash.
func (s *Server) baseURL() string {
	if s.opts.BaseURL == nil {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSpace(s.opts.BaseURL()), "/")
}

// defaultMaxPlaybackSources is applied when the operator has not set a
// limit, or has set one out of range.
const defaultMaxPlaybackSources = 20

// maxSources reads the configured cap, clamped to a sane range so a bad
// config value cannot empty the list or make it unbounded again.
func (s *Server) maxSources() int {
	n := defaultMaxPlaybackSources
	if s.opts.MaxPlaybackSources != nil {
		if v := s.opts.MaxPlaybackSources(); v > 0 {
			n = v
		}
	}
	switch {
	case n < 1:
		return 1
	case n > 200:
		return 200
	default:
		return n
	}
}

func (s *Server) serverID() string {
	if s.opts.ServerID != nil {
		if id := strings.TrimSpace(s.opts.ServerID()); id != "" {
			return id
		}
	}
	return "streamnzb"
}

// request is one parsed request. Jellyfin paths and query names are
// case-insensitive, and clients use every casing there is, so segments and
// query keys are lower-cased once here.
type request struct {
	*http.Request
	segs   []string
	query  map[string]string
	stream *auth.Stream
	// namesIdentity is true when any occurrence of a person or studio filter
	// (identityFilterKeys, any casing) holds more than whitespace.
	namesIdentity bool
	// namesOtherIdentity is true when a filter other than PersonIds (Person,
	// Studios, StudioIds) is named too.
	namesOtherIdentity bool
	// values is every occurrence of every query parameter, as sent; query
	// keeps one per key. malformed is true when the raw query did not parse,
	// so some pair was dropped from both.
	values    url.Values
	malformed bool
	// genres memoizes the genre lists by content type for this request.
	// verifiedGenres is true for a listing that cannot do without the names
	// (a filmography): its lists are read verified, and genreErr is the first
	// failure to read one, which it turns into an error. Any other listing
	// reads them as it always did, and a failure leaves the rows unnamed.
	genres         map[string][]stremio.Genre
	verifiedGenres bool
	genreErr       error
	// prefixed holds the stored rows this request has read by item id prefix
	// (prefixStates), by prefix.
	prefixed map[string]map[string]persistence.JellyfinPlaystate
}

func parseRequest(r *http.Request) *request {
	path := strings.TrimPrefix(r.URL.Path, Mount)
	var segs []string
	for _, seg := range strings.Split(path, "/") {
		if seg != "" {
			segs = append(segs, strings.ToLower(seg))
		}
	}
	// Emby clients, and some Jellyfin ones on older code paths, prefix every
	// route with /emby.
	if len(segs) > 0 && segs[0] == "emby" {
		segs = segs[1:]
	}
	q := make(map[string]string)
	// url.Values.Query would drop a malformed pair without a word, and with it
	// maybe a filter; parse it here to know that happened.
	values, err := url.ParseQuery(r.URL.RawQuery)
	rq := &request{Request: r, segs: segs, query: q, values: values, malformed: err != nil}
	if err != nil && rawNamesIdentity(r.URL.RawQuery) {
		rq.namesIdentity, rq.namesOtherIdentity = true, true
	}
	for key, values := range values {
		kind := classifyIdentityKey(key)
		key = strings.ToLower(key)
		if len(values) > 0 {
			q[key] = values[0]
		}
		// q keeps one value per key, so a blank first value or a blank
		// spelling could hide a named filter. Look at every occurrence.
		if kind == notIdentity || !slices.ContainsFunc(values, func(v string) bool { return strings.TrimSpace(v) != "" }) {
			continue
		}
		rq.namesIdentity = true
		if kind != personIDsKey {
			rq.namesOtherIdentity = true
		}
	}
	return rq
}

// rawNamesIdentity reports whether a pair of an unparseable raw query could be
// a person or studio filter, so that the request is answered as naming one
// rather than as the unfiltered listing the parser's surviving pairs ask for.
// Only a pair's key says what it is, so only the key is read:
//
//   - a key that decodes (strictly, as the parser would have) is a filter
//     when it is one, and is not otherwise, however malformed the value after
//     it is: Fields=productionstudio%zz is a Fields parameter;
//   - a key that cannot be decoded cannot be told from a filter, so it counts
//     as one, conservatively: Pers%zzonIds.
//
// A pair the parser refused is read the way a lenient parser might, split at
// the semicolons Go rejects (ASP.NET, which Jellyfin clients are written
// against, does not split at them, and a proxy might), each piece's key read
// in the same way. Pairs that parse are not looked at again. One pass; each
// pair is scanned a constant number of times.
func rawNamesIdentity(raw string) bool {
	for raw != "" {
		var pair string
		pair, raw, _ = strings.Cut(raw, "&")
		if _, err := url.ParseQuery(pair); err == nil {
			continue
		}
		for pair != "" {
			var piece string
			piece, pair, _ = strings.Cut(pair, ";")
			key, _, _ := strings.Cut(piece, "=")
			decoded, err := url.QueryUnescape(key)
			if err != nil || classifyIdentityKey(decoded) != notIdentity {
				return true
			}
		}
	}
	return false
}

// identityFilterKeys are the person and studio filters of a listing, which
// the server has no data to honour (see handleItems), lower-cased.
var identityFilterKeys = []string{"personids", "person", "studios", "studioids"}

// identityKey is what a query parameter's name says about person and studio
// filters.
type identityKey int

const (
	notIdentity identityKey = iota
	// personIDsKey is PersonIds, in any ASCII casing.
	personIDsKey
	// otherIdentityKey is Person, Studios or StudioIds, in any ASCII casing.
	otherIdentityKey
	// aliasIdentityKey is a name that is not one of those in ASCII but that
	// case-folds to one, as PerſonIds (long s) does. Nothing here binds it as
	// the filter, but a lenient reader might, so it counts as naming a filter
	// that this server cannot honour.
	aliasIdentityKey
)

// classifyIdentityKey is the one place a parameter name is read for a person or
// studio filter, for the dispatch to a listing and for the filmography's own
// parsing alike, so the two cannot disagree. Names are ASCII; a name outside
// ASCII is never taken for a filter, and is told apart from an unrelated one
// only when case folding would make it one. Linear in the name.
func classifyIdentityKey(key string) identityKey {
	key = strings.TrimSpace(key)
	switch asciiLower(key) {
	case "personids":
		return personIDsKey
	case "person", "studios", "studioids":
		return otherIdentityKey
	}
	if isASCII(key) {
		return notIdentity
	}
	folded := strings.Map(func(r rune) rune { return unicode.ToLower(unicode.ToUpper(r)) }, key)
	if slices.Contains(identityFilterKeys, folded) {
		return aliasIdentityKey
	}
	return notIdentity
}

// asciiLower lower-cases the ASCII letters of s and nothing else: Jellyfin's
// parameter names are ASCII, and Unicode case mapping would equate some
// non-ASCII letters with them (the long s with s, the Kelvin sign with k).
func asciiLower(s string) string {
	upper := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			upper = true
			break
		}
	}
	if !upper {
		return s
	}
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func (rq *request) param(name string) string {
	return strings.TrimSpace(rq.query[strings.ToLower(name)])
}

func (rq *request) intParam(name string, def int) int {
	v := rq.param(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func (rq *request) boolParam(name string) bool {
	return strings.EqualFold(rq.param(name), "true")
}

// listParam reads a comma-separated parameter as lower-cased values.
func (rq *request) listParam(name string) []string {
	v := rq.param(name)
	if v == "" {
		return nil
	}
	var out []string
	for _, item := range strings.Split(v, ",") {
		if item = strings.ToLower(strings.TrimSpace(item)); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// setParam writes a query parameter, dropping any parameter the client
// already sent under a different casing. Jellyfin query names are
// case-insensitive, so leaving both behind would make which one wins a
// matter of map order on the next request.
func setParam(q url.Values, name, value string) {
	for key := range q {
		if key != name && strings.EqualFold(key, name) {
			delete(q, key)
		}
	}
	q.Set(name, value)
}

func (rq *request) streamName() string {
	if rq.stream == nil {
		return ""
	}
	return rq.stream.Username
}

// match tests the path against a pattern where "*" captures one segment and
// returns the captures.
func (rq *request) match(pattern ...string) ([]string, bool) {
	if len(rq.segs) != len(pattern) {
		return nil, false
	}
	var captures []string
	for i, want := range pattern {
		switch {
		case want == "*":
			captures = append(captures, rq.segs[i])
		case want != rq.segs[i]:
			return nil, false
		}
	}
	return captures, true
}

// is tests the request method, answering HEAD wherever GET is served: a
// client checking a URL is reachable often asks for the headers alone, and
// net/http drops the body for us. Anything routed by GET is therefore
// routed by HEAD too.
func (rq *request) is(method string) bool {
	if method == http.MethodGet && rq.Method == http.MethodHead {
		return true
	}
	return rq.Method == method
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	rq := parseRequest(r)
	// Every request is logged while the layer is young: a client that cannot
	// connect is otherwise indistinguishable from one that never called, and
	// only the failures used to say anything at all. The query and the answer
	// are logged too: a client that gets a well-formed but useless answer
	// (no libraries, an empty folder) is only told apart by what it asked.
	if logger.DebugEnabled() {
		logger.Debug("Jellyfin request", "method", r.Method, "path", r.URL.Path, "query", redactedQuery(r.URL.Query()), "agent", r.UserAgent(), "remote", r.RemoteAddr)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		started := time.Now()
		defer func() {
			logger.Debug("Jellyfin response", "method", r.Method, "path", r.URL.Path, "status", rec.status, "bytes", rec.bytes, "ms", time.Since(started).Milliseconds())
		}()
		w = rec
	}
	if serveCORS(w, r) {
		return
	}
	if s.servePublic(w, rq) {
		return
	}
	// The login is resolved before routing but required only after it: images
	// are anonymous on a real Jellyfin server, and clients load them with a
	// plain image loader that carries no token at all. Answering those 401
	// breaks every poster, and risks a client reading it as a dead session.
	if stream, ok := s.authenticate(rq); ok {
		rq.stream = stream
		rq.Request = r.WithContext(auth.ContextWithStream(r.Context(), stream))
	}
	if s.serveImages(w, rq) {
		return
	}
	// The video player signs in the same way: not at all. It is handed a URL
	// and fetches it bare. The URL the media source carries authenticates
	// itself with api_key, which the pass above already accepts; a client
	// that built its own URL instead has only the tag it copied off the
	// media source, so the stream route reads the token back out of that.
	if rq.stream == nil {
		if stream, ok := s.streamFromTag(rq); ok {
			rq.stream = stream
			rq.Request = r.WithContext(auth.ContextWithStream(r.Context(), stream))
		}
	}
	if rq.stream == nil {
		logger.Debug("Jellyfin request rejected", "reason", "no valid credentials",
			"method", r.Method, "path", r.URL.Path, "client", clientOf(rq).Client,
			"agent", r.UserAgent(), "remote", r.RemoteAddr)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if s.serveItems(w, rq) || s.serveShows(w, rq) || s.servePlayback(w, rq) || s.serveUser(w, rq) || s.serveStubs(w, rq) {
		return
	}
	logger.Debug("Jellyfin route not handled", "method", r.Method, "path", r.URL.Path, "agent", r.UserAgent())
	http.NotFound(w, r)
}

// serveCORS lets a browser-hosted client talk to the layer. Credentials travel
// in headers and the query, never in cookies, so any origin may be allowed
// without opening anything a token does not already open. The origin header
// goes on every response — errors included, or a browser reports a 401 as a
// network failure — and a preflight, which carries no credentials by design,
// is answered here before authentication. It reports whether it did.
func serveCORS(w http.ResponseWriter, r *http.Request) bool {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	if r.Method != http.MethodOptions {
		return false
	}
	// What an OPTIONS answer is depends on these request headers.
	h.Add("Vary", "Origin, Access-Control-Request-Method, Access-Control-Request-Headers")
	if r.Header.Get("Origin") == "" || r.Header.Get("Access-Control-Request-Method") == "" {
		return false
	}
	h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, DELETE, OPTIONS")
	// Reflected, because the wildcard does not cover Authorization.
	if requested := strings.Join(r.Header.Values("Access-Control-Request-Headers"), ", "); requested != "" {
		h.Set("Access-Control-Allow-Headers", requested)
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

// redactedQuery renders a query for the log with its credentials masked:
// api_key and apikey, the stream token a media source carries as tag, and
// any parameter a client names after a token.
func redactedQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	out := make(url.Values, len(q))
	for key, values := range q {
		lower := strings.ToLower(key)
		if lower == "api_key" || lower == "apikey" || lower == "tag" || strings.Contains(lower, "token") {
			values = []string{"REDACTED"}
		}
		out[key] = values
	}
	return out.Encode()
}

// statusRecorder notes the status and size of a response for the log. It
// passes Flush, ReadFrom and Unwrap through, so streaming a video through it
// flushes, sends and takes deadlines as it would without it.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(status int) {
	if !r.wroteHeader {
		r.status, r.wroteHeader = status, true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	r.wroteHeader = true
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

func (r *statusRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.wroteHeader = true
	var n int64
	var err error
	if rf, ok := r.ResponseWriter.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(src)
	} else {
		n, err = io.Copy(r.ResponseWriter, src)
	}
	r.bytes += n
	return n, err
}

func (r *statusRecorder) Flush() {
	_ = http.NewResponseController(r.ResponseWriter).Flush()
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func writeJSON(w http.ResponseWriter, status int, doc any) {
	w.Header().Set("Content-Type", jsonMediaType)
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(doc); err != nil {
		logger.Debug("Jellyfin response write failed", "err", err)
	}
}

// writeEmpty answers the routes a client calls and never reads: capability
// reports, pings, logout.
func writeEmpty(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

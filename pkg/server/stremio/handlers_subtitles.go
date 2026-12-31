package stremio

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/services/subtitles"
)

// subtitlesRequestTimeout covers admission, the certification lookup and one
// provider round (the service bounds each provider on its own).
const subtitlesRequestTimeout = 12 * time.Second

// maxExtrasLen bounds the escaped extras segment before it is split or decoded.
// The protocol's three extras need far less (16-hex hash, a size, a 255-byte
// filename that percent-encodes to at most 3x).
const maxExtrasLen = 1024

var (
	imdbIDRe  = regexp.MustCompile(`^tt\d{1,10}$`)
	numberRe  = regexp.MustCompile(`^\d{1,9}$`)
	episodeRe = regexp.MustCompile(`^\d{1,4}$`)
)

// handleSubtitles serves /subtitles/{type}/{id}[/{extras}].json from the
// configured external providers. Without providers the resource does not
// exist (404), matching a manifest that never declared it. A blocked or
// invalid title 404s the same way. Provider failures are not errors: the
// client gets whatever the others returned, possibly nothing.
//
// Every response, success or error, is "no-store": it was authorized for this
// profile and must not be replayed from a client or proxy cache.
func (s *Server) handleSubtitles(w http.ResponseWriter, r *http.Request, stream *auth.Stream, token string) {
	w.Header().Set("Cache-Control", "no-store")
	rt := s.runtime() // one configuration view for providers, profile and metadata clients
	if len(rt.config.SubtitleProviders) == 0 {
		http.NotFound(w, r)
		return
	}
	if stream == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	req, ok := parseSubtitlesRequest(r)
	if !ok {
		http.NotFound(w, r)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), subtitlesRequestTimeout)
	defer cancel()

	// Capacity before any work: certification resolution and provider workers both
	// cost something, and a stalled upstream must not be able to pile them up.
	release, err := s.subtitles.Admit(ctx)
	if err != nil {
		w.Header().Set("Retry-After", "5")
		http.Error(w, "Busy", http.StatusServiceUnavailable)
		return
	}
	defer release()

	// Authorization before any provider: a denied request reaches none.
	if !s.subtitlesAllowed(ctx, rt, stream, token, req) {
		http.NotFound(w, r)
		return
	}
	subs := s.subtitles.Lookup(ctx, rt.config.SubtitleProviders, rt.config.CatalogSourceAllowedNetworks(), req)
	writeJSON(w, http.StatusOK, struct {
		Subtitles []subtitles.Subtitle `json:"subtitles"`
	}{subs})
}

// subtitlesAllowed applies the playback rating gate to a subtitle request, so the
// two cannot drift apart: the stream's metadata profile resolves as it does for
// playback (metadata off, or a binding to a profile that no longer exists, means
// no cap), and a capped profile is judged by the certification playback itself
// would resolve for the title (buildSearchParamsBase, resolveSearchCertification,
// cap.Allows), including its handling of unknown titles.
//
// The stream's name and binding are read under the stream manager's lock, by
// the token the request authenticated with (an admin may be renaming, rebinding
// or rotating it in place, and a config reload may have replaced its record). The
// record's own Token is never reread: it may already be a replacement. No lock is held
// for the lookups. A token the manager no longer holds is denied, except the admin token, which has no record. The
// metadata clients take no context, so a started lookup runs to its own timeout;
// nothing new starts once ctx is done, and the caller keeps its admission slot
// until this returns.
func (s *Server) subtitlesAllowed(ctx context.Context, rt serverRuntime, stream *auth.Stream, token string, req subtitles.Request) bool {
	bound := stream
	isAdmin := rt.config.AdminToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(rt.config.AdminToken)) == 1
	if rt.streamManager != nil && !isAdmin {
		username, profileName, ok := rt.streamManager.StreamBinding(token)
		if !ok {
			logger.Debug("Subtitle request denied: the stream is no longer configured")
			return false
		}
		bound = &auth.Stream{Username: username, MetadataProfileName: profileName}
	}
	cap, capped := capForProfile(s.metadataProfileFor(bound))
	if !capped {
		return true
	}
	if ctx.Err() != nil {
		return false
	}
	params, err := s.buildSearchParamsBaseCtx(ctx, req.Type, req.ID, nil)
	if err != nil || ctx.Err() != nil {
		return false
	}
	age, known := s.resolveSearchCertification(req.Type, params)
	allowed := ctx.Err() == nil && cap.Allows(age, known)
	if !allowed {
		logger.Debug("Subtitle request denied by the certification cap", "type", req.Type)
	}
	return allowed
}

// parseSubtitlesRequest reads {type}/{id}[/{extras}].json from the escaped path
// (an encoded "/" or "&" inside a filename must stay distinguishable) and
// validates the type and typed video id before anything else sees them. Only the
// three extras the protocol defines are read; the service validates them.
func parseSubtitlesRequest(r *http.Request) (subtitles.Request, bool) {
	rest, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.EscapedPath(), "/subtitles/"), ".json")
	if !ok {
		return subtitles.Request{}, false
	}
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 2 || len(parts[0]) > 32 || len(parts[1]) > 128 || len(rest) > 32+128+maxExtrasLen+2 {
		return subtitles.Request{}, false
	}
	typ, err1 := url.PathUnescape(parts[0])
	rawID, err2 := url.PathUnescape(parts[1])
	if err1 != nil || err2 != nil {
		return subtitles.Request{}, false
	}
	id, ok := canonicalVideoID(typ, rawID)
	if !ok {
		return subtitles.Request{}, false
	}
	req := subtitles.Request{Type: typ, ID: id}
	if len(parts) == 3 {
		if len(parts[2]) > maxExtrasLen {
			return subtitles.Request{}, false
		}
		for pair := range strings.SplitSeq(parts[2], "&") {
			key, raw, _ := strings.Cut(pair, "=")
			value, err := url.PathUnescape(raw)
			if err != nil {
				continue
			}
			switch key {
			case "videoHash":
				req.VideoHash = value
			case "videoSize":
				req.VideoSize = value
			case "filename":
				req.Filename = value
			}
		}
	}
	return req, true
}

// canonicalVideoID checks a video id against the grammar of its media type and
// returns it rebuilt from its validated parts, which is what the providers are
// asked for and what authorization resolved. Movies take a title id only
// (tt…, tmdb:N); every other type is episodic and takes a title or an episode of
// one (tt…[:S:E], tmdb:N[:S:E], tvdb:N[:S:E], kitsu:N[:E]). A TVDB id is never a
// movie id. Leading zeros of numeric parts are dropped; an IMDb id is kept as is.
func canonicalVideoID(contentType, id string) (string, bool) {
	movie := contentType == "movie"
	switch contentType {
	case "movie", "series", "anime", "other", "documentary", "tv":
	default:
		return "", false
	}
	number := func(s string, re *regexp.Regexp, allowZero bool) (string, bool) {
		n, err := strconv.Atoi(s)
		if !re.MatchString(s) || err != nil || n == 0 && !allowZero {
			return "", false
		}
		return strconv.Itoa(n), true
	}
	parts := strings.Split(id, ":")
	var title string
	var episodeParts int // how many ":" parts may follow the title id
	switch {
	case imdbIDRe.MatchString(parts[0]):
		title, parts, episodeParts = parts[0], parts[1:], 2
	case parts[0] == "tmdb" || parts[0] == "tvdb" && !movie || parts[0] == "kitsu" && !movie:
		if len(parts) < 2 {
			return "", false
		}
		n, ok := number(parts[1], numberRe, false)
		if !ok {
			return "", false
		}
		episodeParts = 2
		if parts[0] == "kitsu" {
			episodeParts = 1 // kitsu:N:E has no season
		}
		title, parts = parts[0]+":"+n, parts[2:]
	default:
		return "", false
	}
	if len(parts) == 0 {
		return title, true
	}
	if movie || len(parts) != episodeParts {
		return "", false
	}
	out := title
	for _, p := range parts {
		n, ok := number(p, episodeRe, true)
		if !ok {
			return "", false
		}
		out += ":" + n
	}
	return out, true
}

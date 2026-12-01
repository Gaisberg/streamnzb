package stremio

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/httpx"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/media/nzb"
)

// MaxDirectPlayNZBSize bounds any NZB accepted for direct play — uploaded,
// fetched from a URL, or handed over by the API layer. An NZB's XML grows with
// the post's article count, roughly 0.3–0.5 MB per GiB posted, so a tight cap
// refuses exactly the largest releases; 512 MiB clears a multi-TiB post while
// still bounding what one request can make the server buffer.
const MaxDirectPlayNZBSize = 512 << 20

// Direct Play errors the API layer answers with something other than 400:
// ErrDirectPlayUnavailable is the server's own failure (500, details logged),
// ErrDirectPlayDownload a failed fetch of the caller's URL (502).
var (
	ErrDirectPlayUnavailable = errors.New("direct play is unavailable")
	ErrDirectPlayDownload    = errors.New("the NZB could not be downloaded")
)

func (s *Server) CreateDirectPlaySessionFromURL(ctx context.Context, nzbURL string, stream *auth.Stream) (string, error) {
	trimmedURL := strings.TrimSpace(nzbURL)
	if trimmedURL == "" {
		return "", fmt.Errorf("missing NZB URL")
	}
	parsedURL, err := neturl.Parse(trimmedURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") {
		return "", fmt.Errorf("invalid NZB URL")
	}

	data, err := s.downloadNZBForDirectPlay(ctx, trimmedURL)
	if err != nil {
		return "", err
	}
	return s.CreateDirectPlaySessionFromNZBData(ctx, trimmedURL, data, stream)
}

func (s *Server) CreateDirectPlaySessionFromNZBData(ctx context.Context, sourceName string, nzbData []byte, stream *auth.Stream) (string, error) {
	if s == nil || s.sessionManager == nil {
		return "", fmt.Errorf("%w: session manager unavailable", ErrDirectPlayUnavailable)
	}
	if len(nzbData) == 0 {
		return "", fmt.Errorf("empty NZB payload")
	}
	if len(nzbData) > MaxDirectPlayNZBSize {
		return "", fmt.Errorf("NZB payload exceeds the %d MiB limit", MaxDirectPlayNZBSize>>20)
	}

	parsedNZB, err := nzb.ParseWithContext(ctx, bytes.NewReader(nzbData))
	if err != nil {
		return "", fmt.Errorf("failed to parse NZB: %w", err)
	}

	sessionID, err := newDirectPlaySessionID()
	if err != nil {
		return "", err
	}

	sess, err := s.sessionManager.CreateSessionWithFetcher(
		sessionID,
		parsedNZB,
		nil,
		nil,
		s.segmentFetcherForStream(stream),
		s.providerHostsForStream(stream),
	)
	if err != nil {
		return "", fmt.Errorf("%w: failed to create session: %v", ErrDirectPlayUnavailable, err)
	}
	sess.StreamName = streamID(stream)
	sess.ContentType = "direct"
	sess.ContentID = sessionID
	sess.ContentTitle = strings.TrimSpace(sourceName)
	return sessionID, nil
}

func (s *Server) DirectPlayURLForSession(sessionID string, stream *auth.Stream) string {
	return s.baseURLWithToken(stream) + "/play/" + sessionID
}

func (s *Server) DirectPlayPathForSession(sessionID string, stream *auth.Stream) string {
	if stream != nil && strings.TrimSpace(stream.Token) != "" {
		return "/" + strings.TrimSpace(stream.Token) + "/play/" + sessionID
	}
	return "/play/" + sessionID
}

func (s *Server) downloadNZBForDirectPlay(ctx context.Context, nzbURL string) ([]byte, error) {
	rt := s.runtime()
	if s == nil {
		return nil, fmt.Errorf("%w: playback server unavailable", ErrDirectPlayUnavailable)
	}
	dlCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	var nzbData []byte
	var err error
	// Only a URL on a configured indexer goes through the indexer clients: they
	// may live on the LAN, carry the API key and count the grab, none of which
	// is right for an arbitrary URL a caller typed in.
	if rt.indexer != nil && urlOnConfiguredIndexer(rt.config, nzbURL) {
		nzbData, err = rt.indexer.DownloadNZB(dlCtx, nzbURL)
		if err == nil && len(nzbData) > 0 {
			if len(nzbData) > MaxDirectPlayNZBSize {
				return nil, fmt.Errorf("downloaded NZB exceeds the %d MiB limit", MaxDirectPlayNZBSize>>20)
			}
			return nzbData, nil
		}
	}

	req, reqErr := http.NewRequestWithContext(dlCtx, http.MethodGet, nzbURL, nil)
	if reqErr != nil {
		return nil, reqErr
	}
	// Any other URL is fetched like a share code or catalog source: every dial,
	// redirects included, is refused for internal addresses (loopback, LAN,
	// the cloud metadata endpoint) unless the operator allowed that network.
	// The transport error is logged, not returned: echoing "connection refused
	// on 10.0.0.5:22" would turn this into a port scanner.
	resp, httpErr := directPlayClient(rt.config).Do(req)
	if httpErr != nil {
		logger.Warn("Direct play NZB download failed", "host", req.URL.Hostname(), "indexer_err", err, "err", httpErr)
		return nil, fmt.Errorf("%w from %s", ErrDirectPlayDownload, req.URL.Hostname())
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s answered HTTP %d", ErrDirectPlayDownload, req.URL.Hostname(), resp.StatusCode)
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxDirectPlayNZBSize+1))
	if readErr != nil {
		return nil, fmt.Errorf("failed to read NZB body: %w", readErr)
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("downloaded NZB is empty")
	}
	if len(body) > MaxDirectPlayNZBSize {
		return nil, fmt.Errorf("downloaded NZB exceeds the %d MiB limit", MaxDirectPlayNZBSize>>20)
	}
	return body, nil
}

func newDirectPlaySessionID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		logger.Error("Failed to generate direct play session id", "err", err)
		return "", fmt.Errorf("%w: failed to generate session id", ErrDirectPlayUnavailable)
	}
	return "direct-" + hex.EncodeToString(buf), nil
}

// directPlayClient fetches a Direct Play URL that is not on a configured
// indexer, guarded against internal addresses outside the operator's allowed
// networks (the same list catalog sources use).
var directPlayClient = func(cfg *config.Config) *http.Client {
	var allowed []*net.IPNet
	if cfg != nil {
		allowed = cfg.CatalogSourceAllowedNetworks()
	}
	return httpx.GuardedClient(60*time.Second, allowed)
}

// urlOnConfiguredIndexer reports whether rawURL's host is the host of one of
// the configured indexers.
func urlOnConfiguredIndexer(cfg *config.Config, rawURL string) bool {
	if cfg == nil {
		return false
	}
	target, err := neturl.Parse(strings.TrimSpace(rawURL))
	if err != nil || target.Hostname() == "" {
		return false
	}
	for _, idx := range cfg.Indexers {
		base, err := neturl.Parse(strings.TrimSpace(idx.URL))
		if err == nil && base.Hostname() != "" && strings.EqualFold(base.Hostname(), target.Hostname()) {
			return true
		}
	}
	return false
}

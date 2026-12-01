package stremio

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"streamnzb/pkg/core/logger"
)

// arrEndpoint is one Radarr or Sonarr instance from Config.ArrNotify.
type arrEndpoint struct {
	URL    string
	APIKey string
}

// parseArrNotify reads "url|apikey" entries separated by commas.
func parseArrNotify(raw string) []arrEndpoint {
	var out []arrEndpoint
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.SplitN(entry, "|", 2)
		if len(parts) != 2 {
			logger.Warn("ARR_NOTIFY entry needs url|apikey", "entry", entry)
			continue
		}
		u, key := strings.TrimRight(strings.TrimSpace(parts[0]), "/"), strings.TrimSpace(parts[1])
		if u == "" || key == "" {
			continue
		}
		out = append(out, arrEndpoint{URL: u, APIKey: key})
	}
	return out
}

// arrNotifier asks the configured *arr instances to rescan their files when a
// library release they may have imported goes bad. The export has dropped the
// file by then; the rescan is what makes the *arr see that and search again.
type arrNotifier struct {
	client *http.Client

	mu   sync.Mutex
	apps map[string]string // endpoint URL -> "Sonarr" | "Radarr", learned once
}

func newArrNotifier() *arrNotifier {
	return &arrNotifier{client: &http.Client{Timeout: 15 * time.Second}, apps: map[string]string{}}
}

// rescanAll tells every endpoint to rescan. Failures are logged, never fatal.
func (n *arrNotifier) rescanAll(ctx context.Context, endpoints []arrEndpoint, reason string) {
	for _, ep := range endpoints {
		app := n.appName(ctx, ep)
		var command string
		switch app {
		case "Sonarr":
			command = "RescanSeries"
		case "Radarr":
			command = "RescanMovie"
		default:
			logger.Warn("ARR_NOTIFY endpoint is neither Sonarr nor Radarr; not notified", "url", ep.URL, "app", app)
			continue
		}
		body, _ := json.Marshal(map[string]string{"name": command})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL+"/api/v3/command", bytes.NewReader(body))
		if err != nil {
			continue
		}
		req.Header.Set("X-Api-Key", ep.APIKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := n.client.Do(req)
		if err != nil {
			logger.Warn("Could not ask the *arr to rescan", "url", ep.URL, "err", err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			logger.Warn("The *arr refused the rescan request", "url", ep.URL, "status", resp.StatusCode)
			continue
		}
		logger.Info("Asked the *arr to rescan after a library release went bad", "app", app, "url", ep.URL, "reason", reason)
	}
}

// appName asks /api/v3/system/status which application answers at ep, once.
func (n *arrNotifier) appName(ctx context.Context, ep arrEndpoint) string {
	n.mu.Lock()
	if app, ok := n.apps[ep.URL]; ok {
		n.mu.Unlock()
		return app
	}
	n.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.URL+"/api/v3/system/status", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-Api-Key", ep.APIKey)
	resp, err := n.client.Do(req)
	if err != nil {
		logger.Warn("Could not reach the *arr", "url", ep.URL, "err", err)
		return ""
	}
	defer resp.Body.Close()
	var status struct {
		AppName string `json:"appName"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil || status.AppName == "" {
		return ""
	}
	n.mu.Lock()
	n.apps[ep.URL] = status.AppName
	n.mu.Unlock()
	return status.AppName
}

// libraryRowsWentBad runs after rows were marked bad: their aliases leave the
// export, and the configured *arr instances are asked to rescan.
func (s *Server) libraryRowsWentBad(reason string) {
	if s == nil || s.attemptRecorder == nil {
		return
	}
	if es := s.attemptRecorder.ExportStore(); es != nil {
		if n, err := es.RemoveAliasesOfBad(); err != nil {
			logger.Warn("Could not drop bad releases from the NFS export", "err", err)
		} else if n > 0 {
			logger.Info("Dropped bad releases from the NFS export", "files", n, "reason", reason)
		} else {
			return
		}
	}
	cfg := s.runtime().config
	if cfg == nil || strings.TrimSpace(cfg.ArrNotify) == "" {
		return
	}
	endpoints := parseArrNotify(cfg.ArrNotify)
	if len(endpoints) == 0 {
		return
	}
	s.arrNotifyOnce.Do(func() { s.arrNotifier = newArrNotifier() })
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		s.arrNotifier.rescanAll(ctx, endpoints, reason)
	}()
}

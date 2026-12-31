package newznab

import (
	"net/url"
	"strings"

	"streamnzb/pkg/core/config"
)

// minRedactLength keeps a trivially short key from being cut out of unrelated
// text.
const minRedactLength = 6

// redactor keeps the indexers' own credentials out of what is relayed. Text
// fields are passed on as the indexer wrote them, and some indexers write
// links with the caller's API key into them.
type redactor struct {
	secrets []string
}

func newRedactor(cfg *config.Config) redactor {
	var r redactor
	if cfg == nil {
		return r
	}
	for i := range cfg.Indexers {
		key := strings.TrimSpace(cfg.Indexers[i].APIKey)
		if len(key) < minRedactLength {
			continue
		}
		r.secrets = append(r.secrets, key)
		if escaped := url.QueryEscape(key); escaped != key {
			r.secrets = append(r.secrets, escaped)
		}
	}
	return r
}

// text cuts every known credential out of s.
func (r redactor) text(s string) string {
	for _, secret := range r.secrets {
		s = strings.ReplaceAll(s, secret, "REDACTED")
	}
	return s
}

// exposes reports whether a link identifies the account it was issued to,
// whether by a key we know or by a parameter that carries one.
func (r redactor) exposes(link string) bool {
	if r.text(link) != link {
		return true
	}
	parsed, err := url.Parse(link)
	if err != nil {
		return true
	}
	if parsed.User != nil {
		return true
	}
	for name := range parsed.Query() {
		switch strings.ToLower(name) {
		case "apikey", "api_key", "r", "token", "rsstoken", "passkey":
			return true
		}
	}
	return false
}

// link passes a page link on, or drops one that would expose an account.
func (r redactor) link(link string) string {
	if link == "" || r.exposes(link) {
		return ""
	}
	return link
}

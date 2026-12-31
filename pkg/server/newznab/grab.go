package newznab

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strings"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/indexer"
)

// grabRef is what a rewritten download link stands for: which indexer owns the
// release and where that indexer serves the NZB.
type grabRef struct {
	Indexer string `json:"i"`
	URL     string `json:"u"`
	Title   string `json:"t,omitempty"`
	// ID is the indexer's own id for the release, for the functions that take
	// one instead of a URL.
	ID string `json:"g,omitempty"`
}

var errBadGrabRef = errors.New("newznab: malformed download reference")

// grabKey derives the sealing key from a server secret. Deriving rather than
// using the secret directly keeps the admin token out of the cipher key, and
// ties every link's lifetime to that token: rotating it invalidates links
// handed out earlier, which is the behaviour you want from a credential.
func grabKey(secret string) []byte {
	sum := sha256.Sum256([]byte("streamnzb/newznab/grab\x00" + secret))
	return sum[:]
}

// sealGrabRef encrypts ref into an opaque, URL-safe id. Upstream download URLs
// carry that indexer's API key, so they are never handed to a client in the
// clear — not even base64'd.
func sealGrabRef(secret string, ref grabRef) (string, error) {
	payload, err := json.Marshal(ref)
	if err != nil {
		return "", err
	}
	gcm, err := grabCipher(secret)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, payload, nil)
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

// openGrabRef reverses sealGrabRef. A reference that fails to open — tampered
// with, or sealed under a since-rotated secret — is reported as missing rather
// than as an error the client could probe.
func openGrabRef(secret, id string) (grabRef, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(id))
	if err != nil {
		return grabRef{}, errBadGrabRef
	}
	gcm, err := grabCipher(secret)
	if err != nil {
		return grabRef{}, err
	}
	if len(raw) < gcm.NonceSize() {
		return grabRef{}, errBadGrabRef
	}
	payload, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return grabRef{}, errBadGrabRef
	}
	var ref grabRef
	if err := json.Unmarshal(payload, &ref); err != nil || strings.TrimSpace(ref.URL) == "" {
		return grabRef{}, errBadGrabRef
	}
	return ref, nil
}

func grabCipher(secret string) (cipher.AEAD, error) {
	block, err := aes.NewCipher(grabKey(secret))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// handleGet serves t=get: the NZB behind a sealed download reference, fetched
// through the indexer that published it so its grab quota and grab User-Agent
// still apply.
func (s *Server) handleGet(w http.ResponseWriter, r *http.Request, idx indexer.Indexer) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		s.writeError(w, r, http.StatusBadRequest, errMissingParameter, "Missing parameter (id)")
		return
	}
	ref, err := openGrabRef(s.grabSecret(), id)
	if err != nil {
		logger.Debug("Newznab grab rejected", "reason", "unresolvable id", "err", err)
		s.writeError(w, r, http.StatusNotFound, errNoSuchItem, "No such item")
		return
	}
	source := findIndexer(idx, ref.Indexer)
	if source == nil {
		logger.Debug("Newznab grab rejected", "reason", "indexer unavailable", "indexer", ref.Indexer)
		s.writeError(w, r, http.StatusNotFound, errNoSuchItem, "No such item")
		return
	}

	download, err := indexer.FetchNZB(r.Context(), source, ref.URL)
	if err != nil {
		logger.Warn("Newznab grab failed", "indexer", ref.Indexer, "title", ref.Title, "err", err)
		s.writeFailure(w, r, classifyFailure(err, grabRequest))
		return
	}
	data := download.Data
	logger.Info("Newznab grab", "indexer", ref.Indexer, "title", ref.Title, "bytes", len(data))

	relayGrabHeaders(w.Header(), download.Header, newRedactor(s.currentConfig()))
	w.Header().Set("Content-Type", nzbMediaType)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", nzbFilename(firstNonEmpty(attachmentName(download.Header), ref.Title))))
	if r.Method == http.MethodHead {
		return
	}
	if _, err := w.Write(data); err != nil {
		logger.Debug("Newznab grab write failed", "indexer", ref.Indexer, "err", err)
	}
}

// relayGrabHeaders copies the X-DNZB-* headers an indexer describes a release
// with, which download clients read for its name, category and links. A link
// that carries the indexer account's credentials stays behind.
func relayGrabHeaders(dst, src http.Header, redact redactor) {
	for name, values := range src {
		if !strings.HasPrefix(name, "X-Dnzb-") {
			continue
		}
		for _, value := range values {
			if redact.text(value) != value || (strings.Contains(value, "://") && redact.exposes(value)) {
				continue
			}
			dst.Add(name, value)
		}
	}
}

// attachmentName is the file name the indexer gave the NZB, "" without one.
func attachmentName(h http.Header) string {
	_, params, err := mime.ParseMediaType(h.Get("Content-Disposition"))
	if err != nil {
		return ""
	}
	return params["filename"]
}

// nzbFilename renders a release title as a safe attachment filename.
func nzbFilename(title string) string {
	name := strings.TrimSpace(title)
	if name == "" {
		name = "release"
	}
	name = strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\r', '\n':
			return '_'
		}
		return r
	}, name)
	if len(name) > 180 {
		name = name[:180]
	}
	if !strings.HasSuffix(strings.ToLower(name), ".nzb") {
		name += ".nzb"
	}
	return name
}

// findIndexer resolves one indexer out of the fan-out by the name its results
// were tagged with.
func findIndexer(idx indexer.Indexer, name string) indexer.Indexer {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	for _, candidate := range indexersOf(idx) {
		if strings.EqualFold(candidate.Name(), name) {
			return candidate
		}
	}
	return nil
}

// indexersOf lists the members of the fan-out.
func indexersOf(idx indexer.Indexer) []indexer.Indexer {
	if idx == nil {
		return nil
	}
	if agg, ok := idx.(*indexer.Aggregator); ok {
		return agg.GetIndexers()
	}
	return []indexer.Indexer{idx}
}

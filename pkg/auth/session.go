package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// SessionStore holds the browser login sessions. The session cookie used to
// carry the account's own token — for the admin, the permanent admin token
// that also signs Newznab download links — so logging out only forgot it in
// the browser and nothing could ever revoke it. A session is now a random
// token of its own: logout deletes it, and a password change deletes every
// other session of that user, while the admin token (and every link built on
// it) stays as it is.
//
// Only a SHA-256 of each token is kept, so a copy of the stored sessions is
// not a set of working cookies.
type SessionStore struct {
	mu       sync.Mutex
	sessions map[string]SessionRecord
	persist  func(map[string]SessionRecord) error
	now      func() time.Time
}

// SessionRecord is one stored session, keyed by the hash of its token.
type SessionRecord struct {
	Username string    `json:"username"`
	Expires  time.Time `json:"expires"`
}

func NewSessionStore() *SessionStore {
	return &SessionStore{sessions: map[string]SessionRecord{}, now: time.Now}
}

func hashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Attach loads stored sessions and saves every later change through persist.
// Sessions created before it (none, in practice) are kept.
func (s *SessionStore) Attach(stored map[string]SessionRecord, persist func(map[string]SessionRecord) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for key, rec := range stored {
		if rec.Expires.After(now) {
			s.sessions[key] = rec
		}
	}
	s.persist = persist
}

// saveLocked persists the current set. A failed write keeps the in-memory
// state, so the running server still behaves; the caller logs.
func (s *SessionStore) saveLocked() error {
	if s.persist == nil {
		return nil
	}
	snapshot := make(map[string]SessionRecord, len(s.sessions))
	for key, rec := range s.sessions {
		snapshot[key] = rec
	}
	return s.persist(snapshot)
}

// Create starts a session for username and returns its token.
func (s *SessionStore) Create(username string, ttl time.Duration) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	token := hex.EncodeToString(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for key, rec := range s.sessions {
		if !rec.Expires.After(now) {
			delete(s.sessions, key)
		}
	}
	s.sessions[hashSessionToken(token)] = SessionRecord{Username: username, Expires: now.Add(ttl)}
	return token, s.saveLocked()
}

// Lookup returns the user a live session token belongs to.
func (s *SessionStore) Lookup(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.sessions[hashSessionToken(token)]
	if !ok || !rec.Expires.After(s.now()) {
		return "", false
	}
	return rec.Username, true
}

// Revoke ends one session.
func (s *SessionStore) Revoke(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := hashSessionToken(token)
	if _, ok := s.sessions[key]; !ok {
		return nil
	}
	delete(s.sessions, key)
	return s.saveLocked()
}

// RevokeUser ends every session of username except keep (the caller's own,
// so changing the password does not log out the browser that changed it).
func (s *SessionStore) RevokeUser(username, keep string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	keepKey := ""
	if keep != "" {
		keepKey = hashSessionToken(keep)
	}
	changed := false
	for key, rec := range s.sessions {
		if rec.Username == username && key != keepKey {
			delete(s.sessions, key)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.saveLocked()
}

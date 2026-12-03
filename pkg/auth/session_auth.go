package auth

import (
	"fmt"
	"time"
)

// adminSessionUser is the user an admin session is stored under: a marker no
// stream name can equal, rather than the admin's name, so renaming the admin
// does not log out the browser that did it.
const adminSessionUser = "\x00admin"

// SessionTTL is how long a browser session lasts: as long as its cookie.
const SessionTTL = time.Duration(SessionCookieMaxAge) * time.Second

// SetSessionStore installs the browser session store.
func (dm *StreamManager) SetSessionStore(store *SessionStore) {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	dm.sessions = store
}

func (dm *StreamManager) sessionStore() *SessionStore {
	dm.mu.RLock()
	defer dm.mu.RUnlock()
	return dm.sessions
}

func sessionUserFor(stream *Stream, adminUsername string) string {
	if adminUsername == "" {
		adminUsername = "admin"
	}
	if stream.Username == adminUsername {
		return adminSessionUser
	}
	return stream.Username
}

// StartSession begins a browser session for an authenticated stream (the
// admin included) and returns the token for its cookie. Without a session
// store it falls back to the stream's own token, the old behaviour.
func (dm *StreamManager) StartSession(stream *Stream, adminUsername string) (string, error) {
	store := dm.sessionStore()
	if store == nil {
		return stream.Token, nil
	}
	return store.Create(sessionUserFor(stream, adminUsername), SessionTTL)
}

// EndSession revokes the session a cookie carries (logout). A cookie that is
// not a session - the account token itself, from before sessions - has
// nothing to revoke.
func (dm *StreamManager) EndSession(cookieValue string) error {
	if store := dm.sessionStore(); store != nil {
		return store.Revoke(cookieValue)
	}
	return nil
}

// EndOtherAdminSessions revokes every admin session except the one in keep,
// for a password change.
func (dm *StreamManager) EndOtherAdminSessions(keep string) error {
	if store := dm.sessionStore(); store != nil {
		return store.RevokeUser(adminSessionUser, keep)
	}
	return nil
}

// AuthenticateCookie resolves a session cookie. legacy reports a cookie that
// still carries an account token rather than a session (issued before
// sessions existed): it is accepted, and the caller should swap it for a
// session cookie so the next logout can end it.
func (dm *StreamManager) AuthenticateCookie(value, adminUsername, adminToken string) (stream *Stream, legacy bool, err error) {
	if store := dm.sessionStore(); store != nil {
		if user, ok := store.Lookup(value); ok {
			stream, err := dm.streamForSession(user, adminUsername, adminToken)
			return stream, false, err
		}
	}
	stream, err = dm.AuthenticateToken(value, adminUsername, adminToken)
	return stream, err == nil, err
}

func (dm *StreamManager) streamForSession(user, adminUsername, adminToken string) (*Stream, error) {
	if adminUsername == "" {
		adminUsername = "admin"
	}
	if user == adminSessionUser {
		if adminToken == "" {
			return nil, fmt.Errorf("invalid session")
		}
		return &Stream{Username: adminUsername, Token: adminToken}, nil
	}
	dm.mu.RLock()
	defer dm.mu.RUnlock()
	if stream, ok := dm.streams[user]; ok {
		return stream, nil
	}
	return nil, fmt.Errorf("invalid session")
}

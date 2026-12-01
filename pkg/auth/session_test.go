package auth

import (
	"testing"
	"time"
)

func TestSessionStoreLifecycle(t *testing.T) {
	store := NewSessionStore()
	var saved map[string]SessionRecord
	store.Attach(nil, func(m map[string]SessionRecord) error { saved = m; return nil })

	a, err := store.Create("admin", time.Hour)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	b, _ := store.Create("admin", time.Hour)
	other, _ := store.Create("kitchen", time.Hour)
	if user, ok := store.Lookup(a); !ok || user != "admin" {
		t.Fatalf("lookup a = %q, %v", user, ok)
	}
	for key := range saved {
		if key == a || key == b {
			t.Fatal("tokens must be stored hashed, not as-is")
		}
	}

	// Logout ends exactly that session.
	_ = store.Revoke(a)
	if _, ok := store.Lookup(a); ok {
		t.Fatal("a revoked session still works")
	}
	if _, ok := store.Lookup(b); !ok {
		t.Fatal("revoking one session ended another")
	}

	// A password change ends the user's other sessions, keeps the caller's.
	c, _ := store.Create("admin", time.Hour)
	_ = store.RevokeUser("admin", c)
	if _, ok := store.Lookup(b); ok {
		t.Fatal("another browser's session survived the password change")
	}
	if _, ok := store.Lookup(c); !ok {
		t.Fatal("the changing browser was logged out")
	}
	if _, ok := store.Lookup(other); !ok {
		t.Fatal("another user's session was revoked")
	}
}

func TestSessionStoreExpiresAndReloads(t *testing.T) {
	now := time.Now()
	store := NewSessionStore()
	store.now = func() time.Time { return now }
	token, _ := store.Create("admin", time.Minute)

	var saved map[string]SessionRecord
	store.Attach(nil, func(m map[string]SessionRecord) error { saved = m; return nil })
	_, _ = store.Create("admin", time.Minute) // triggers a save of both

	reloaded := NewSessionStore()
	reloaded.now = func() time.Time { return now }
	reloaded.Attach(saved, nil)
	if _, ok := reloaded.Lookup(token); !ok {
		t.Fatal("a stored session did not survive a reload")
	}
	reloaded.now = func() time.Time { return now.Add(2 * time.Minute) }
	if _, ok := reloaded.Lookup(token); ok {
		t.Fatal("an expired session still works")
	}
}

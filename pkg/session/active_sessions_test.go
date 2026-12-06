package session

import (
	"testing"
	"time"
)

// ageClients makes every client of s look last seen long ago, which is what a
// player with a full buffer looks like: its serve is open, but it has not
// pulled a byte in minutes.
func ageClients(s *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ip := range s.clients {
		s.clients[ip] = time.Now().Add(-5 * clientStaleTTL)
	}
}

func activeIDs(m *Manager) []string {
	var ids []string
	for _, info := range m.GetActiveSessions() {
		ids = append(ids, info.ID)
	}
	return ids
}

// A paused read is not the end of playback: while the serve is open the
// session stays in the stats however long the client goes without reading.
func TestActiveSessionsKeepAnOpenServeWhoseClientStoppedReading(t *testing.T) {
	m := newAccountingManager(t)
	s := newSlotSession(t, m, "x", "https://indexer/a.nzb")
	m.StartPlayback(s, "1.1.1.1")
	s.AddBytesRead(activeStreamMinBytes)
	ageClients(s)

	if ids := activeIDs(m); len(ids) != 1 || ids[0] != "x" {
		t.Fatalf("active = %v, want [x] while the serve is open", ids)
	}

	m.EndPlayback(s, "1.1.1.1")
	ageClients(s)
	if ids := activeIDs(m); len(ids) != 0 {
		t.Fatalf("active = %v, want none once the serve ended and went stale", ids)
	}
}

// Only the client with the open serve is kept; another one that finished and
// went quiet still ages out.
func TestActiveSessionsAgeOutClientsWithoutAnOpenServe(t *testing.T) {
	m := newAccountingManager(t)
	s := newSlotSession(t, m, "x", "https://indexer/a.nzb")
	m.StartPlayback(s, "1.1.1.1")
	m.StartPlayback(s, "2.2.2.2")
	m.StartPlayback(s, "2.2.2.2")
	s.AddBytesRead(activeStreamMinBytes)
	m.EndPlayback(s, "2.2.2.2")
	m.EndPlayback(s, "1.1.1.1")
	ageClients(s)

	got := m.GetActiveSessions()
	if len(got) != 1 || len(got[0].Clients) != 1 || got[0].Clients[0] != "2.2.2.2" {
		t.Fatalf("active = %+v, want x with only 2.2.2.2", got)
	}
}

// A session whose lock is busy at collection time is reported as it was last
// time instead of disappearing for that tick.
func TestActiveSessionsReportABusySessionFromTheLastAnswer(t *testing.T) {
	m := newAccountingManager(t)
	s := newSlotSession(t, m, "x", "https://indexer/a.nzb")
	m.StartPlayback(s, "1.1.1.1")
	s.AddBytesRead(activeStreamMinBytes)
	if ids := activeIDs(m); len(ids) != 1 {
		t.Fatalf("active = %v, want [x]", ids)
	}

	s.AddBytesRead(42)
	s.mu.Lock()
	got := m.GetActiveSessions()
	s.mu.Unlock()
	if len(got) != 1 || got[0].ID != "x" || got[0].BytesRead != activeStreamMinBytes+42 {
		t.Fatalf("active while busy = %+v, want x with fresh bytes", got)
	}
}

// Opening a file is not watching it. A scanner that opens and reads a header
// is not an active stream; the same session becomes one once it has read
// enough to be playing.
func TestActiveSessionsNeedBytesRead(t *testing.T) {
	m := newAccountingManager(t)
	s := newSlotSession(t, m, "x", "https://indexer/a.nzb")
	m.StartPlayback(s, "1.1.1.1")
	s.AddBytesRead(100 << 10)
	if ids := activeIDs(m); len(ids) != 0 {
		t.Fatalf("active = %v, want none for an open that read only a header", ids)
	}
	s.AddBytesRead(activeStreamMinBytes)
	if ids := activeIDs(m); len(ids) != 1 {
		t.Fatalf("active = %v, want [x] once the play has read enough", ids)
	}
}

// A new play counts from zero, so a later probe of a session that once
// played is not an active stream; a reopen after a seek is the same play.
func TestActiveSessionsCountBytesPerPlay(t *testing.T) {
	m := newAccountingManager(t)
	s := newSlotSession(t, m, "x", "https://indexer/a.nzb")
	m.StartPlayback(s, "1.1.1.1")
	s.AddBytesRead(activeStreamMinBytes)
	m.EndPlayback(s, "1.1.1.1")

	// A seek: the player reopens at once and is still the same play.
	m.StartPlayback(s, "1.1.1.1")
	if ids := activeIDs(m); len(ids) != 1 {
		t.Fatalf("active = %v, want [x] across a reopen", ids)
	}
	m.EndPlayback(s, "1.1.1.1")

	// Long after: a scanner opens the file again and reads nothing.
	ageClients(s)
	m.StartPlayback(s, "2.2.2.2")
	if ids := activeIDs(m); len(ids) != 0 {
		t.Fatalf("active = %v, want none for a fresh open with nothing read", ids)
	}
}

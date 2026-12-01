package stremio

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/search/triage"
	"streamnzb/pkg/session"
)

func cursorSlots(n int) []string {
	key := StreamSlotKey{StreamID: "OK", ContentType: "series", ID: "tt1:1:5"}
	slots := make([]string, n)
	for i := range slots {
		slots[i] = key.SlotPath(i)
	}
	return slots
}

func slotSet(slots ...string) func(string) bool {
	set := make(map[string]bool, len(slots))
	for _, s := range slots {
		set[s] = true
	}
	return func(slot string) bool { return set[slot] }
}

var noSlots = slotSet()

func TestNextReleaseCursorHoldsAPendingSlotUntilItCommits(t *testing.T) {
	slots := cursorSlots(5)
	c := &nextReleaseCursor{nextIndex: 1}

	if got := c.pick(slots, noSlots, noSlots, false); got != slots[1] {
		t.Fatalf("first pick = %s, want %s", got, slots[1])
	}
	// A player retrying the /next/ URL while the slot loads stays put.
	if got := c.pick(slots, noSlots, noSlots, false); got != slots[1] {
		t.Fatalf("retry while loading = %s, want %s", got, slots[1])
	}
	// Opening it fresh after it committed is the user asking for the next one.
	if got := c.pick(slots, noSlots, slotSet(slots[1]), false); got != slots[2] {
		t.Fatalf("fresh open after commit = %s, want %s", got, slots[2])
	}
}

// Issue #424: after a pause the player re-opens the /next/ URL with a Range at
// the byte it stopped on. That offset belongs to the file it was watching, so
// it has to get that file back, not the next release.
func TestNextReleaseCursorResumeStaysOnACommittedSlot(t *testing.T) {
	slots := cursorSlots(5)
	c := &nextReleaseCursor{nextIndex: 1}
	c.pick(slots, noSlots, noSlots, false)

	if got := c.pick(slots, noSlots, slotSet(slots[1]), true); got != slots[1] {
		t.Fatalf("resume of a committed slot = %s, want %s", got, slots[1])
	}
	// A failed slot is not resumed, Range or not.
	if got := c.pick(slots, slotSet(slots[1]), noSlots, true); got != slots[2] {
		t.Fatalf("resume of a failed slot = %s, want %s", got, slots[2])
	}
}

// Issue #424: the /next/ redirect sent the client to :2, failover walked it to
// :3 and it played there. Re-opening the /next/ URL must return :3, and once :3
// is done the user's next "next" is :4, not :3 again.
func TestNextReleaseCursorFollowsFailover(t *testing.T) {
	slots := cursorSlots(6)
	c := &nextReleaseCursor{nextIndex: 2}
	if got := c.pick(slots, noSlots, noSlots, false); got != slots[2] {
		t.Fatalf("first pick = %s, want %s", got, slots[2])
	}

	failed := slotSet(slots[2])
	c.follow(slots[3], failed)

	if got := c.pick(slots, failed, noSlots, true); got != slots[3] {
		t.Fatalf("resume after failover = %s, want %s", got, slots[3])
	}
	if got := c.pick(slots, failed, slotSet(slots[3]), false); got != slots[4] {
		t.Fatalf("advance after the failover target committed = %s, want %s", got, slots[4])
	}
}

func TestNextReleaseCursorResetsWhenExhausted(t *testing.T) {
	slots := cursorSlots(3)
	c := &nextReleaseCursor{nextIndex: 1}
	failed := slotSet(slots[1], slots[2])
	if got := c.pick(slots, failed, noSlots, false); got != "" {
		t.Fatalf("pick with every slot failed = %q, want none", got)
	}
	if c.nextIndex != 1 || c.pendingSlot != "" {
		t.Fatalf("exhausted cursor not reset: next=%d pending=%q", c.nextIndex, c.pendingSlot)
	}
}

// A healthy pending slot is never followed away from: a straggling request for
// a release the user already moved on from must not drag the cursor back.
func TestNextReleaseCursorIgnoresPlaysOffAHealthyPendingSlot(t *testing.T) {
	slots := cursorSlots(6)
	c := &nextReleaseCursor{nextIndex: 5, pendingSlot: slots[4]}
	c.follow(slots[3], noSlots)
	if c.pendingSlot != slots[4] {
		t.Fatalf("a play of %s moved a healthy pending slot to %s", slots[3], c.pendingSlot)
	}
}

func newCursorTestServer(t *testing.T) *Server {
	t.Helper()
	logger.Init("ERROR")
	manager := session.NewManager(nil, time.Minute)
	t.Cleanup(manager.Shutdown)
	return &Server{config: &config.Config{}, sessionManager: manager, baseURL: "http://addon.test"}
}

func TestNoteNextReleasePlayFollowsOnlyNextRedirects(t *testing.T) {
	s := newCursorTestServer(t)
	stream := &auth.Stream{Token: "tok"}
	key := StreamSlotKey{StreamID: "OK", ContentType: "series", ID: "tt1:1:5"}
	cursor := &nextReleaseCursor{nextIndex: 3, pendingSlot: key.SlotPath(2)}
	s.nextReleaseIndex.Store(nextReleaseCursorKey(stream, key), cursor)
	s.sessionManager.SetSlotFailedDuringPlayback(key.SlotPath(2))

	plain := httptest.NewRequest(http.MethodGet, "/play/"+key.SlotPath(4), nil)
	s.noteNextReleasePlay(plain, stream, key.SlotPath(4))
	if cursor.pendingSlot != key.SlotPath(2) {
		t.Fatalf("a play without the next marker moved the cursor to %s", cursor.pendingSlot)
	}

	redirected := httptest.NewRequest(http.MethodGet, "/play/"+key.SlotPath(3)+"?next=1", nil)
	s.noteNextReleasePlay(redirected, stream, key.SlotPath(3))
	if cursor.pendingSlot != key.SlotPath(3) {
		t.Fatalf("pending = %s after a failover redirect, want %s", cursor.pendingSlot, key.SlotPath(3))
	}

	// Another device's cursor is its own.
	other := &auth.Stream{Token: "other"}
	s.noteNextReleasePlay(redirected, other, key.SlotPath(5))
	if _, ok := s.nextReleaseIndex.Load(nextReleaseCursorKey(other, key)); ok {
		t.Fatal("a play created a cursor")
	}
}

// End to end through the handler: once the pending slot committed, a fresh
// open of the /next/ URL advances, while a re-open with a mid-file Range (a
// resume after a pause, issue #424) gets the same release back.
func TestHandleNextReleaseResumeKeepsTheCommittedRelease(t *testing.T) {
	s := newCursorTestServer(t)
	stream := &auth.Stream{Token: "tok"}
	key := StreamSlotKey{StreamID: "OK", ContentType: "series", ID: "tt1:1:5"}

	list := &playlistResult{Candidates: make([]triage.Candidate, 4)}
	now := time.Now()
	s.playlistCache.Store(key.CacheKey(), &playlistCacheEntry{
		result: list, until: now.Add(time.Hour), live: list, liveUntil: now.Add(time.Hour),
	})

	pending := newLiveSession(t, s.sessionManager, key.SlotPath(1))
	pending.Once(onceSuccessRecorded)
	s.nextReleaseIndex.Store(nextReleaseCursorKey(stream, key), &nextReleaseCursor{nextIndex: 2, pendingSlot: key.SlotPath(1)})

	next := func(rangeHeader string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/next/"+key.SlotPath(0), nil)
		if rangeHeader != "" {
			r.Header.Set("Range", rangeHeader)
		}
		w := httptest.NewRecorder()
		s.handleNextRelease(w, r, stream)
		if w.Code != http.StatusTemporaryRedirect {
			t.Fatalf("status = %d, want %d", w.Code, http.StatusTemporaryRedirect)
		}
		return w.Header().Get("Location")
	}

	if loc := next("bytes=147989665-"); !strings.Contains(loc, "/play/"+key.SlotPath(1)+"?") {
		t.Fatalf("resume went to %q, want the committed %s", loc, key.SlotPath(1))
	}
	if loc := next("bytes=0-"); !strings.Contains(loc, "/play/"+key.SlotPath(2)+"?") {
		t.Fatalf("fresh open went to %q, want the next release %s", loc, key.SlotPath(2))
	}
}

func TestIsResumeRange(t *testing.T) {
	for header, want := range map[string]bool{
		"":                 false,
		"bytes=0-":         false,
		"bytes=0-262143":   false,
		"bytes=147989665-": true,
	} {
		if got := isResumeRange(header); got != want {
			t.Errorf("isResumeRange(%q) = %v, want %v", header, got, want)
		}
	}
}

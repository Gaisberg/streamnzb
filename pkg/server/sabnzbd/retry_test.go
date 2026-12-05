package sabnzbd

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/server/stremio"
)

func quickRetries(t *testing.T) {
	t.Helper()
	old := retryDelays
	retryDelays = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { retryDelays = old })
}

func inconclusive() error {
	return fmt.Errorf("%w: articles could not all be verified: 3 articles answered with errors on every attempt", stremio.ErrIngestInconclusive)
}

// A validation with no verdict goes back in the queue and runs again; the
// retry resumes the job's earlier work rather than starting over.
func TestInconclusiveJobIsRetriedAndCompletes(t *testing.T) {
	quickRetries(t)
	var calls atomic.Int32
	h := newHarness(t, func(req stremio.IngestRequest) ([]*persistence.LibraryItem, error) {
		if calls.Add(1) == 1 {
			return nil, inconclusive()
		}
		return []*persistence.LibraryItem{{ID: "x", ReleaseTitle: req.Name, MediaFileName: "a.mkv", MediaFileSize: 1, Status: "good"}}, nil
	})
	h.addfile("Movie.2020.1080p-GRP", "movies", h.token)
	first, second := <-h.ingests, <-h.ingests
	if first.ReuseValidatedSince.IsZero() || !second.ReuseValidatedSince.Equal(first.ReuseValidatedSince) {
		t.Fatalf("every attempt must reuse from the job's arrival: %v, %v", first.ReuseValidatedSince, second.ReuseValidatedSince)
	}
	entry := h.waitHistory(1)[0].(map[string]interface{})
	if entry["status"] != "Completed" {
		t.Fatalf("a retried job that verifies must complete: %v", entry)
	}
}

// Out of retries with nothing verified, the job fails as unverified, not as
// an unusable release.
func TestInconclusiveJobFailsAfterRetries(t *testing.T) {
	quickRetries(t)
	h := newHarness(t, func(req stremio.IngestRequest) ([]*persistence.LibraryItem, error) {
		return nil, inconclusive()
	})
	h.addfile("Movie.2020.1080p-GRP", "movies", h.token)
	for i := 0; i <= len(retryDelays); i++ {
		<-h.ingests
	}
	entry := h.waitHistory(1)[0].(map[string]interface{})
	msg, _ := entry["fail_message"].(string)
	if entry["status"] != "Failed" || !strings.Contains(msg, fmt.Sprintf("after %d attempts", len(retryDelays)+1)) {
		t.Fatalf("failed entry: %v", entry)
	}
	if strings.Contains(msg, "unusable") {
		t.Fatalf("an unverified release must not be called unusable: %q", msg)
	}
	if got := failureBucket(msg); got != "unverified articles" && got != "unverified" {
		t.Fatalf("bucket = %q", got)
	}
}

// Out of retries with part of a pack verified, the job completes with the
// files it verified: each of them is whole.
func TestInconclusivePackCompletesWithVerifiedFilesAfterRetries(t *testing.T) {
	quickRetries(t)
	h := newHarness(t, func(req stremio.IngestRequest) ([]*persistence.LibraryItem, error) {
		return []*persistence.LibraryItem{{ID: "e1", ReleaseTitle: req.Name, MediaFileName: "e1.mkv", MediaFileSize: 1, Status: "good"}}, inconclusive()
	})
	h.addfile("Show.S01.1080p-GRP", "tv", h.token)
	for i := 0; i <= len(retryDelays); i++ {
		<-h.ingests
	}
	entry := h.waitHistory(1)[0].(map[string]interface{})
	if entry["status"] != "Completed" {
		t.Fatalf("a pack with verified files must complete with them: %v", entry)
	}
}

// A job held back for its retry does not hold up the jobs behind it.
func TestNextJobSkipsJobsHeldBack(t *testing.T) {
	s := New(Options{})
	defer s.cancel()
	now := time.Now()
	held := &job{ID: "held", notBefore: now.Add(time.Minute)}
	ready := &job{ID: "ready"}
	s.queue = []*job{held, ready}

	j, _ := s.nextJob(now)
	if j != ready || s.queue[0] != ready || s.queue[1] != held {
		t.Fatalf("ready job not taken to the head: got %v, queue %v %v", j, s.queue[0].ID, s.queue[1].ID)
	}
	j.cancel()

	s.queue = []*job{held}
	j, wait := s.nextJob(now)
	if j != nil || wait != time.Minute {
		t.Fatalf("held job: got %v, wait %v", j, wait)
	}
}

package stremio

import (
	"bytes"
	"context"
	"fmt"
	"net/textproto"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"testing"
	"time"

	"streamnzb/pkg/core/persistence"
)

// partial430 is what the pool returns for a 430 it cannot vouch for.
func partial430(idx int) error {
	return fmt.Errorf("fetch segment <seg-%d>: %w", idx, &textproto.Error{Code: 430, Msg: "No Such Article"})
}

// slotFixture is a history-backed fixture whose copies carry details URLs unique
// to the run, so a durable verdict recorded (or not) for one cannot be another
// test's: the persistence manager is one per process.
func slotFixture(t *testing.T, copies int) (copyRetireFixture, *persistence.StateManager, []string) {
	t.Helper()
	f, mgr := newHistoryFixture(t, copies)
	name := fmt.Sprintf("%s-%d", strings.ReplaceAll(t.Name(), "/", "_"), historySlotSeq.Add(1))
	urls := make([]string, copies)
	urls[0] = "https://idx.invalid/details/" + name + "/0"
	f.rel.DetailsURL = urls[0]
	for i, v := range f.rel.Variants {
		urls[i+1] = fmt.Sprintf("https://idx.invalid/details/%s/%d", name, i+1)
		v.DetailsURL = urls[i+1]
	}
	return f, mgr, urls
}

func requireNoDurableVerdict(t *testing.T, mgr *persistence.StateManager, urls []string) {
	t.Helper()
	for _, u := range urls {
		if badReleaseRecorded(t, mgr, u) {
			t.Fatalf("a durable bad-release verdict was stored for %s", u)
		}
	}
}

const gateBound = 10 * time.Second

// awaitSignal receives from ch within gateBound.
func awaitSignal[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(gateBound):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

const drainLabel = "streamnzb-test"

// labeled runs fn under this test's pprof label. Goroutines inherit their parent's
// labels, so everything the loader starts for work done under it (read-ahead
// included) can be found again by drainLabeled.
func labeled(t *testing.T, fn func()) {
	pprof.Do(context.Background(), pprof.Labels(drainLabel, t.Name()), func(context.Context) { fn() })
}

// drainLabeled waits, within a bound and without sleeping, until nothing started
// under the test's label is still running. A background reader that outlives its
// test logs while the next test re-initializes the global logger, which the race
// detector reports; joining it here keeps that from being the next test's problem.
func drainLabeled(t *testing.T) {
	t.Helper()
	want := strconv.Quote(drainLabel) + ":" + strconv.Quote(t.Name())
	running := func() bool {
		var buf bytes.Buffer
		_ = pprof.Lookup("goroutine").WriteTo(&buf, 1)
		for _, group := range strings.Split(buf.String(), "\n\n") {
			if strings.Contains(group, want) && !strings.Contains(group, "net/http.(*persistConn)") {
				return true
			}
		}
		return false
	}
	deadline := time.Now().Add(gateBound)
	for running() {
		if time.Now().After(deadline) {
			t.Errorf("goroutines started by this test are still running")
			return
		}
		runtime.Gosched()
	}
}

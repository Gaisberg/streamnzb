package loader

import (
	"fmt"
	"net/textproto"
	"testing"
	"time"

	"streamnzb/pkg/usenet/pool"
)

// attestedMissing stands in for what pool.FetchSegment returns once every
// provider in the caller's configuration has answered a typed 430: the 430
// stays in the chain and errors.Is matches pool.ErrArticleMissingEverywhere.
// The pool's own marker type is unexported, so loader tests use this.
type attestedMissing struct{ err error }

func (e attestedMissing) Error() string        { return e.err.Error() }
func (e attestedMissing) Unwrap() error        { return e.err }
func (e attestedMissing) Is(target error) bool { return target == pool.ErrArticleMissingEverywhere }

// bare430 is what the pool returns for a 430 it cannot vouch for: one provider
// answered, another was unreachable, or the entry came from a STAT.
func bare430(id string) error {
	return fmt.Errorf("fetch segment %s: %w", id, &textproto.Error{Code: 430, Msg: "No Such Article"})
}

func definitiveMissing(id string) error { return attestedMissing{bare430(id)} }

// gateBound is how long a test waits on something it started itself before it
// calls that a failure. Nothing here is expected to take anywhere near it: it
// exists so a broken gate fails the test instead of hanging the package.
const gateBound = 10 * time.Second

// awaitSignal waits for ch to close or carry a value, within gateBound.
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

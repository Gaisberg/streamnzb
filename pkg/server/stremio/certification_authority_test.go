package stremio

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/services/metadata/tmdb"
)

var mediaKinds = []string{"movie", "tv"}

func authClient(token, base string) *tmdb.Client {
	c := tmdb.NewClient(token)
	c.BaseURL = base
	return c
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }
func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// provider is the authority's fetch with every step under the test's control:
// it counts calls, announces each one on entered, and holds it on the key's
// gate (when there is one) until the gate is closed or the fetch's context ends.
type provider struct {
	mu      sync.Mutex
	calls   map[string]int
	gates   map[string]chan struct{}
	answers map[string]fetched
	entered chan string
	ctxErrs chan error // each fetch's own context error when it returned
	// deaf makes a held fetch ignore its context, as a provider answering at
	// the moment it is cancelled would: the authority must not rely on the
	// cancellation to keep a retired answer out.
	deaf bool
	// lateAnswer makes a fetch wait for its context to end and then answer
	// successfully, as a provider whose reply crosses the deadline does.
	lateAnswer bool
	total      atomic.Int32
}

type fetched struct {
	age   int
	known bool
	err   error
}

func newProvider() *provider {
	return &provider{calls: map[string]int{}, gates: map[string]chan struct{}{}, answers: map[string]fetched{},
		entered: make(chan string, 256), ctxErrs: make(chan error, 256)}
}

func pk(media string, id int) string { return fmt.Sprintf("%s/%d", media, id) }

func (p *provider) gate(media string, id int) chan struct{} {
	ch := make(chan struct{})
	p.mu.Lock()
	p.gates[pk(media, id)] = ch
	p.mu.Unlock()
	return ch
}

func (p *provider) answer(media string, id int, f fetched) {
	p.mu.Lock()
	p.answers[pk(media, id)] = f
	p.mu.Unlock()
}

func (p *provider) count(media string, id int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[pk(media, id)]
}

func (p *provider) fetch(ctx context.Context, _ *tmdb.Client, media string, id int) (int, bool, error) {
	key := pk(media, id)
	p.mu.Lock()
	p.calls[key]++
	gate, ans := p.gates[key], p.answers[key]
	p.mu.Unlock()
	p.total.Add(1)
	p.entered <- key
	if p.lateAnswer {
		<-ctx.Done()
		return ans.age, ans.known, ans.err
	}
	if gate != nil {
		if p.deaf {
			<-gate
		} else {
			select {
			case <-gate:
			case <-ctx.Done():
				p.ctxErrs <- ctx.Err()
				return 0, false, ctx.Err()
			}
		}
	}
	return ans.age, ans.known, ans.err
}

func (p *provider) waitEntered(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-p.entered:
		if got != want {
			t.Fatalf("fetch of %s began, want %s", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no fetch of %s began", want)
	}
}

// waitAll waits for fetches of every key, in whatever order they begin.
func (p *provider) waitAll(t *testing.T, keys ...string) {
	t.Helper()
	pending := map[string]bool{}
	for _, k := range keys {
		pending[k] = true
	}
	for len(pending) > 0 {
		select {
		case got := <-p.entered:
			delete(pending, got)
		case <-time.After(10 * time.Second):
			t.Fatalf("fetches still to begin: %v", pending)
		}
	}
}

func newAuthority(p *provider, clock *fakeClock) *certAuthority {
	a := &certAuthority{fetch: p.fetch}
	if clock != nil {
		a.now = clock.now
	}
	return a
}

type lookupResult struct {
	age   int
	known bool
	err   error
}

func goLookup(ctx context.Context, a *certAuthority, c *tmdb.Client, media string, id int) <-chan lookupResult {
	out := make(chan lookupResult, 1)
	go func() {
		age, known, err := a.lookup(ctx, a.epochFor(c, nil), c, media, id)
		out <- lookupResult{age, known, err}
	}()
	return out
}

func recv(t *testing.T, ch <-chan lookupResult) lookupResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("lookup did not return")
		return lookupResult{}
	}
}

// idle fails unless every flight has ended and been forgotten.
func idle(t *testing.T, a *certAuthority) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		a.mu.Lock()
		flights, active := len(a.flights), a.active
		a.mu.Unlock()
		if flights == 0 && active == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d flights, %d active after the work ended", flights, active)
		}
		runtime.Gosched()
	}
}

func entryCount(a *certAuthority) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.entries)
}

func each(t *testing.T, fn func(t *testing.T, media string)) {
	for _, media := range mediaKinds {
		t.Run(media, func(t *testing.T) { fn(t, media) })
	}
}

// Many callers for one title cause one provider fetch, and every one of them
// is answered from it.
func TestAuthorityOneFetchForManyCallers(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		p := newProvider()
		p.answer(media, 1, fetched{age: 17, known: true})
		gate := p.gate(media, 1)
		a, c := newAuthority(p, nil), authClient("k", "https://tmdb.test")
		var results []<-chan lookupResult
		for i := 0; i < 20; i++ {
			results = append(results, goLookup(context.Background(), a, c, media, 1))
		}
		p.waitEntered(t, pk(media, 1))
		close(gate)
		for _, r := range results {
			if got := recv(t, r); got.err != nil || got.age != 17 || !got.known {
				t.Fatalf("%+v", got)
			}
		}
		if n := p.count(media, 1); n != 1 {
			t.Fatalf("%d fetches", n)
		}
		idle(t, a)
	})
}

// One caller giving up does not stop the fetch the others wait on.
func TestAuthorityCancellingOneWaiterLeavesAnotherServed(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		p := newProvider()
		p.answer(media, 1, fetched{age: 12, known: true})
		gate := p.gate(media, 1)
		a, c := newAuthority(p, nil), authClient("k", "https://tmdb.test")
		ctxA, cancelA := context.WithCancel(context.Background())
		first := goLookup(ctxA, a, c, media, 1)
		p.waitEntered(t, pk(media, 1))
		second := goLookup(context.Background(), a, c, media, 1)
		cancelA()
		if got := recv(t, first); !errors.Is(got.err, context.Canceled) || got.known || got.age != 0 {
			t.Fatalf("cancelled waiter: %+v", got)
		}
		close(gate)
		if got := recv(t, second); got.err != nil || got.age != 12 || !got.known {
			t.Fatalf("remaining waiter: %+v", got)
		}
		if n := p.count(media, 1); n != 1 {
			t.Fatalf("%d fetches", n)
		}
		select {
		case err := <-p.ctxErrs:
			t.Fatalf("the fetch was cancelled with its first waiter: %v", err)
		default:
		}
	})
}

// A waiter uses what the authority holds when it wakes, never what the fetch
// produced: an entry that was evicted, expired or replaced meanwhile decides
// as the current state says, which is never the fetch's stale answer.
func TestAuthorityWaiterReadsTheCurrentEntry(t *testing.T) {
	once := func(fn func()) func() {
		var done atomic.Bool
		return func() {
			if done.CompareAndSwap(false, true) {
				fn()
			}
		}
	}
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		t.Run("evicted", func(t *testing.T) {
			p, clock := newProvider(), newFakeClock()
			p.answer(media, 1, fetched{age: 0, known: false})
			a := newAuthority(p, clock)
			a.maxEntries = 1
			a.afterWake = once(func() { // another title's answer pushes this one out
				if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 2); err != nil {
					t.Errorf("filler: %v", err)
				}
			})
			if got := recv(t, goLookup(context.Background(), a, c, media, 1)); !errors.Is(got.err, errCertificationUnavailable) || got.known {
				t.Fatalf("%+v", got)
			}
		})
		t.Run("expired", func(t *testing.T) {
			p, clock := newProvider(), newFakeClock()
			p.answer(media, 1, fetched{age: 0, known: false})
			a := newAuthority(p, clock)
			a.afterWake = once(func() { clock.advance(certTTLUnrated) })
			if got := recv(t, goLookup(context.Background(), a, c, media, 1)); !errors.Is(got.err, errCertificationUnavailable) || got.known {
				t.Fatalf("%+v", got)
			}
			// Nothing falls back to the expired entry afterwards either.
			p.answer(media, 1, fetched{age: 17, known: true})
			if age, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil || age != 17 || !known || p.count(media, 1) != 2 {
				t.Fatalf("after expiry: %d %v %v, %d fetches", age, known, err, p.count(media, 1))
			}
		})
		t.Run("replaced by a restrictive rating", func(t *testing.T) {
			p, clock := newProvider(), newFakeClock()
			p.answer(media, 1, fetched{age: 0, known: false})
			a := newAuthority(p, clock)
			a.afterWake = once(func() {
				clock.advance(certTTLUnrated)
				p.answer(media, 1, fetched{age: 18, known: true})
				if age, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil || age != 18 || !known {
					t.Errorf("replacement: %d %v %v", age, known, err)
				}
			})
			if got := recv(t, goLookup(context.Background(), a, c, media, 1)); got.err != nil || got.age != 18 || !got.known {
				t.Fatalf("the delayed waiter used the superseded answer: %+v", got)
			}
		})
	})
}

// The source a certification was read from is part of what it is. Every actual
// change of source starts a new epoch, retiring everything read under the old
// one, in flight or kept, for the requests that began in it, even when the
// source later comes back; rebuilding the client from the same settings changes
// nothing.
func TestAuthorityEpochs(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		A := func() *tmdb.Client { return authClient("k", "https://tmdb.test") }
		B := authClient("other", "https://tmdb.test")
		ctx := context.Background()
		read := func(a *certAuthority, epoch uint64, c *tmdb.Client) (int, bool, error) {
			return a.lookup(ctx, epoch, c, media, 1)
		}
		t.Run("equivalent reconstruction keeps the epoch and the entries", func(t *testing.T) {
			p := newProvider()
			p.answer(media, 1, fetched{age: 17, known: true})
			a := newAuthority(p, nil)
			first := A()
			e1 := a.epochFor(first, nil)
			if _, _, err := read(a, e1, first); err != nil {
				t.Fatal(err)
			}
			rebuilt := A()
			a.setSource(rebuilt, nil)
			if e := a.epochFor(rebuilt, nil); e != e1 {
				t.Fatalf("epoch %d became %d with no change of source", e1, e)
			}
			if age, known, err := read(a, e1, rebuilt); err != nil || age != 17 || !known || p.count(media, 1) != 1 {
				t.Fatalf("%d %v %v after %d fetches", age, known, err, p.count(media, 1))
			}
			if err := a.check(e1); err != nil {
				t.Fatalf("the request's epoch: %v", err)
			}
		})
		transitions := map[string][]*tmdb.Client{
			"A to B":                {B},
			"A to unavailable":      {nil},
			"A to B to A":           {B, A()},
			"A to unavailable to A": {nil, A()},
		}
		for name, steps := range transitions {
			t.Run(name+" retires the request that began under A", func(t *testing.T) {
				p := newProvider()
				p.answer(media, 1, fetched{age: 0, known: false})
				a := newAuthority(p, nil)
				first := A()
				e1 := a.epochFor(first, nil)
				if _, known, err := read(a, e1, first); err != nil || known {
					t.Fatalf("the unrated answer: %v %v", known, err)
				}
				last := e1
				for _, step := range steps {
					a.setSource(step, nil)
					if e := a.epochFor(step, nil); e <= last {
						t.Fatalf("epoch %d after %d: epochs only advance", e, last)
					}
					last = a.epochFor(step, nil)
				}
				// The old request is retired though its client is, at the end,
				// the very source that is current again.
				if err := a.check(e1); !errors.Is(err, errCertificationRetired) {
					t.Fatalf("check of the old epoch: %v", err)
				}
				if _, known, err := read(a, e1, A()); !errors.Is(err, errCertificationRetired) || known {
					t.Fatalf("the old epoch is answered: %v %v", known, err)
				}
				if entryCount(a) != 0 {
					t.Fatal("entries of a retired epoch were kept")
				}
				// A new request starts afresh, and its answer is its own.
				if steps[len(steps)-1] == nil {
					if _, _, err := a.lookup(ctx, last, nil, media, 1); !errors.Is(err, errNoCertificationSource) {
						t.Fatalf("no client: %v", err)
					}
					return
				}
				p.answer(media, 1, fetched{age: 18, known: true})
				now := steps[len(steps)-1]
				if age, known, err := read(a, a.epochFor(now, nil), now); err != nil || age != 18 || !known || p.count(media, 1) != 2 {
					t.Fatalf("the new epoch: %d %v %v after %d fetches", age, known, err, p.count(media, 1))
				}
			})
		}
		t.Run("a flight of a retired epoch publishes nothing", func(t *testing.T) {
			p := newProvider()
			p.answer(media, 1, fetched{age: 0, known: false})
			p.deaf = true
			gate := p.gate(media, 1)
			a := newAuthority(p, nil)
			first := A()
			e1 := a.epochFor(first, nil)
			waiting := goLookup(context.Background(), a, first, media, 1)
			p.waitEntered(t, pk(media, 1))
			a.setSource(nil, nil)
			a.setSource(A(), nil) // the same source is back: still a new epoch
			if got := recv(t, waiting); !errors.Is(got.err, errCertificationRetired) || got.known {
				t.Fatalf("the request that began under the old source: %+v", got)
			}
			close(gate)
			idle(t, a)
			if entryCount(a) != 0 {
				t.Fatal("a flight of the retired epoch published its answer")
			}
			if err := a.check(e1); !errors.Is(err, errCertificationRetired) {
				t.Fatal(err)
			}
		})
	})
}

// Expiry reads the monotonic clock, never the wall clock, and nothing orders
// answers by time: the answer that was published last stands however the clock
// moved or whatever instant it was published at.
func TestAuthorityOrderingIgnoresTheClock(t *testing.T) {
	var a certAuthority
	if !strings.Contains(a.clock().String(), "m=+") {
		t.Fatalf("the default clock has no monotonic reading: %v", a.clock())
	}
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		t.Run("rollback", func(t *testing.T) {
			p, clock := newProvider(), newFakeClock()
			a := newAuthority(p, clock)
			p.answer(media, 1, fetched{age: 0, known: false})
			if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil {
				t.Fatal(err)
			}
			clock.advance(2 * certTTLUnrated)
			p.answer(media, 1, fetched{age: 18, known: true})
			if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil {
				t.Fatal(err)
			}
			clock.advance(-48 * time.Hour) // the clock is set back before the first answer was read
			p.answer(media, 1, fetched{age: 0, known: false})
			if age, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil || age != 18 || !known {
				t.Fatalf("an older answer outranks the newer: %d %v %v", age, known, err)
			}
		})
		t.Run("equal instants", func(t *testing.T) {
			p, clock := newProvider(), newFakeClock()
			a := newAuthority(p, clock)
			a.maxEntries = 1
			p.answer(media, 1, fetched{age: 0, known: false})
			if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil {
				t.Fatal(err)
			}
			if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 2); err != nil { // evicts title 1
				t.Fatal(err)
			}
			p.answer(media, 1, fetched{age: 18, known: true})
			if age, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil || age != 18 || !known {
				t.Fatalf("with every read at one instant: %d %v %v", age, known, err)
			}
		})
	})
}

// A title the authority evicted is asked for again, safely; and a rating's
// kept time is the policy's, from publication.
func TestAuthorityEvictionAndExpiryRefetch(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		p, clock := newProvider(), newFakeClock()
		a := newAuthority(p, clock)
		a.maxEntries = 3
		p.answer(media, 1, fetched{age: 17, known: true})
		for id := 1; id <= 3; id++ {
			if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, id); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 4); err != nil {
			t.Fatal(err)
		}
		if n := entryCount(a); n > 3 {
			t.Fatalf("%d entries over a bound of 3", n)
		}
		// Whatever was evicted is read again, not guessed.
		for id := 1; id <= 4; id++ {
			if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, id); err != nil {
				t.Fatal(err)
			}
		}
		if n := p.count(media, 1) + p.count(media, 2) + p.count(media, 3) + p.count(media, 4); n < 5 {
			t.Fatalf("%d fetches: eviction must cost a fetch", n)
		}
		// An expired entry goes first when room is needed.
		clock.advance(certTTLKnown)
		before := p.total.Load()
		if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil || p.total.Load() != before+1 {
			t.Fatalf("an expired entry answered: %v, %d fetches", err, p.total.Load()-before)
		}
		// Rated and unrated titles are kept for their own times.
		p.answer(media, 9, fetched{age: 0, known: false})
		if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 9); err != nil {
			t.Fatal(err)
		}
		clock.advance(certTTLUnrated - time.Second)
		before = p.total.Load()
		if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 9); err != nil || p.total.Load() != before {
			t.Fatalf("an unrated answer was read again within its time: %v", err)
		}
		clock.advance(time.Second)
		if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 9); err != nil || p.total.Load() != before+1 {
			t.Fatalf("an unrated answer outlived its time: %v", err)
		}
	})
}

// Titles are independent, and movie and series numbers are distinct titles.
func TestAuthorityKeysAreIndependent(t *testing.T) {
	c := authClient("k", "https://tmdb.test")
	p := newProvider()
	p.answer("movie", 1, fetched{age: 18, known: true})
	p.answer("tv", 1, fetched{age: 0, known: false})
	p.answer("movie", 2, fetched{age: 7, known: true})
	g1, g2 := p.gate("movie", 1), p.gate("movie", 2)
	a := newAuthority(p, nil)
	one := goLookup(context.Background(), a, c, "movie", 1)
	two := goLookup(context.Background(), a, c, "movie", 2)
	p.waitAll(t, "movie/1", "movie/2") // both fetches are in flight together
	close(g2)
	if got := recv(t, two); got.err != nil || got.age != 7 {
		t.Fatalf("%+v", got)
	}
	select {
	case got := <-one:
		t.Fatalf("title 1 returned before its fetch was released: %+v", got)
	default:
	}
	close(g1)
	if got := recv(t, one); got.err != nil || got.age != 18 || !got.known {
		t.Fatalf("%+v", got)
	}
	// The series with the same number is its own title.
	if age, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, "tv", 1); err != nil || known || age != 0 {
		t.Fatalf("tv/1: %d %v %v", age, known, err)
	}
	if age, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, "movie", 1); err != nil || !known || age != 18 {
		t.Fatalf("movie/1: %d %v %v", age, known, err)
	}
}

// At the ceiling a title not in flight is refused (and is not fetched, nor
// queued); one that is in flight can still be joined; and the room comes back.
func TestAuthorityFlightCeiling(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		p := newProvider()
		p.answer(media, 1, fetched{age: 12, known: true})
		p.answer(media, 3, fetched{age: 12, known: true})
		g1, g2 := p.gate(media, 1), p.gate(media, 2)
		a := newAuthority(p, nil)
		a.maxFlights = 2
		one := goLookup(context.Background(), a, c, media, 1)
		two := goLookup(context.Background(), a, c, media, 2)
		p.waitAll(t, pk(media, 1), pk(media, 2))
		if _, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 3); !errors.Is(err, errCertificationBusy) || known {
			t.Fatalf("a third title at the ceiling: %v %v", known, err)
		}
		if p.count(media, 3) != 0 {
			t.Fatal("a refused title was fetched")
		}
		joined := goLookup(context.Background(), a, c, media, 1)
		close(g1)
		close(g2)
		for _, r := range []<-chan lookupResult{one, two, joined} {
			if got := recv(t, r); got.err != nil {
				t.Fatalf("%+v", got)
			}
		}
		idle(t, a)
		if _, _, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 3); err != nil {
			t.Fatalf("after the room came back: %v", err)
		}
	})
}

// A caller whose context has ended causes no provider work; one whose context
// ends while it waits is told so and authorizes nothing.
func TestAuthorityCancellation(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		p := newProvider()
		p.answer(media, 1, fetched{age: 12, known: true})
		a := newAuthority(p, nil)
		done, cancel := context.WithCancel(context.Background())
		cancel()
		if age, known, err := a.lookup(done, a.epochFor(c, nil), c, media, 1); !errors.Is(err, context.Canceled) || known || age != 0 {
			t.Fatalf("pre-cancelled: %d %v %v", age, known, err)
		}
		if p.total.Load() != 0 {
			t.Fatal("a cancelled caller caused a provider call")
		}
		a.mu.Lock()
		started := len(a.flights) + a.active
		a.mu.Unlock()
		if started != 0 {
			t.Fatal("a cancelled caller started a flight")
		}

		gate := p.gate(media, 1)
		ctx, cancelWaiting := context.WithCancel(context.Background())
		waiting := goLookup(ctx, a, c, media, 1)
		p.waitEntered(t, pk(media, 1))
		cancelWaiting()
		if got := recv(t, waiting); !errors.Is(got.err, context.Canceled) || got.known {
			t.Fatalf("cancelled while waiting: %+v", got)
		}
		close(gate)
		idle(t, a)
	})
}

// Shutdown admits nothing more and cancels every fetch, whose waiters are told
// the server is going away.
func TestAuthorityShutdown(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		p := newProvider()
		p.answer(media, 1, fetched{age: 12, known: true})
		p.gate(media, 1)
		a := newAuthority(p, nil)
		waiting := goLookup(context.Background(), a, c, media, 1)
		p.waitEntered(t, pk(media, 1))
		a.close()
		if got := recv(t, waiting); !errors.Is(got.err, errCertificationClosed) || got.known {
			t.Fatalf("waiter of a fetch cancelled by shutdown: %+v", got)
		}
		select {
		case err := <-p.ctxErrs:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the fetch ended with %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("shutdown did not cancel the fetch")
		}
		before := p.total.Load()
		if _, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 2); !errors.Is(err, errCertificationClosed) || known || p.total.Load() != before {
			t.Fatalf("after shutdown: %v %v, %d new fetches", known, err, p.total.Load()-before)
		}
		a.close() // twice is fine
		idle(t, a)
		if entryCount(a) != 0 {
			t.Fatal("entries survived shutdown")
		}
	})
}

// A fetch has a deadline of its own; when it passes the flight is gone, its
// waiters got the error, and the next caller begins afresh.
func TestAuthorityFetchTimeout(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		p := newProvider()
		p.gate(media, 1) // never released
		a := newAuthority(p, nil)
		a.timeout = 20 * time.Millisecond
		if _, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); !errors.Is(err, context.DeadlineExceeded) || known {
			t.Fatalf("%v %v", known, err)
		}
		idle(t, a)
		if entryCount(a) != 0 {
			t.Fatal("a timed-out fetch left an entry")
		}
		p.mu.Lock()
		delete(p.gates, pk(media, 1))
		p.mu.Unlock()
		p.answer(media, 1, fetched{age: 12, known: true})
		if age, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil || age != 12 || !known || p.count(media, 1) != 2 {
			t.Fatalf("%d %v %v after %d fetches", age, known, err, p.count(media, 1))
		}
	})
}

// A failed fetch is every waiter's error, is kept by no one, and is never
// unrated; the next caller asks again.
func TestAuthorityErrorsAreSharedAndNeverKept(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		boom := errors.New("provider down")
		p := newProvider()
		p.answer(media, 1, fetched{err: boom})
		gate := p.gate(media, 1)
		a := newAuthority(p, nil)
		var results []<-chan lookupResult
		for i := 0; i < 5; i++ {
			results = append(results, goLookup(context.Background(), a, c, media, 1))
		}
		p.waitEntered(t, pk(media, 1))
		close(gate)
		for _, r := range results {
			if got := recv(t, r); !errors.Is(got.err, boom) || got.known || got.age != 0 {
				t.Fatalf("%+v", got)
			}
		}
		if entryCount(a) != 0 {
			t.Fatal("a failure was kept")
		}
		p.mu.Lock()
		delete(p.gates, pk(media, 1))
		p.mu.Unlock()
		p.answer(media, 1, fetched{age: 0, known: false})
		if _, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil || known {
			t.Fatalf("retry: %v %v", known, err)
		}
		if p.count(media, 1) < 2 {
			t.Fatal("the failure was not retried")
		}
	})
}

// The work leaves nothing behind: no flight, no counted fetch, no goroutine.
func TestAuthorityLeavesNothingRunning(t *testing.T) {
	c := authClient("k", "https://tmdb.test")
	before := runtime.NumGoroutine()
	for _, media := range mediaKinds {
		p := newProvider()
		p.answer(media, 1, fetched{age: 12, known: true})
		a := newAuthority(p, nil)
		a.timeout = 10 * time.Millisecond
		gate := p.gate(media, 2)
		var results []<-chan lookupResult
		for id := 1; id <= 2; id++ {
			results = append(results, goLookup(context.Background(), a, c, media, id))
		}
		if got := recv(t, results[0]); got.err != nil {
			t.Fatalf("%+v", got)
		}
		if got := recv(t, results[1]); !errors.Is(got.err, context.DeadlineExceeded) {
			t.Fatalf("%+v", got)
		}
		close(gate)
		a.close()
		idle(t, a)
	}
	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines, %d before", runtime.NumGoroutine(), before)
		}
		runtime.Gosched()
	}
}

// Every stream applies its own cap and AllowUnrated to the same kept age: one
// read of TMDB serves a strict and a lenient profile, each as it is set.
func TestFilmographyStreamsShareOneCertificationRead(t *testing.T) {
	for _, kind := range kinds {
		api := &filmographyAPI{
			credits: `{"id":7,"crew":[],"cast":[` + credit(kind.media, 603, "Rated", 9) + `,` + credit(kind.media, 604, "Unrated", 8) + `]}`,
			ratings: map[string]string{kind.media + "/603": map[string]string{"movie": "R", "tv": "TV-MA"}[kind.media]},
		}
		yes := true
		srv, strict := filmographyServer(t, api,
			config.MetadataProfileConfig{Name: "Default", MaxCertification: "13"},
			config.MetadataProfileConfig{Name: "Lenient", MaxCertification: "13", AllowUnrated: &yes},
			config.MetadataProfileConfig{Name: "Open"})
		lenient, open := *strict, *strict
		lenient.MetadataProfileName, open.MetadataProfileName = "Lenient", "Open"
		rowType := map[string]string{"movie": "movie", "tv": "series"}[kind.media]
		for stream, want := range map[*auth.Stream][]string{strict: {}, &lenient: {rowType + ":tt0000604"}, &open: {rowType + ":tt0000603", rowType + ":tt0000604"}} {
			rows, err := srv.Filmography(context.Background(), stream, 7, true, true)
			if err != nil || strings.Join(rowKeys(rows), ",") != strings.Join(want, ",") {
				t.Errorf("%s %s: rows %v, %v, want %v", kind.name, stream.MetadataProfileName, rowKeys(rows), err, want)
			}
		}
		if got := api.certCalls.Load(); got != 2 {
			t.Errorf("%s: %d certification reads for two titles across three streams", kind.name, got)
		}
	}
}

// A fetch that answers after shutdown (one that does not notice its
// cancellation) is discarded: nothing is published into a closed authority.
func TestAuthorityShutdownDiscardsLateAnswers(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		p := newProvider()
		p.deaf = true
		p.answer(media, 1, fetched{age: 12, known: true})
		gate := p.gate(media, 1)
		a := newAuthority(p, nil)
		waiting := goLookup(context.Background(), a, c, media, 1)
		p.waitEntered(t, pk(media, 1))
		a.close()
		if got := recv(t, waiting); !errors.Is(got.err, errCertificationClosed) {
			t.Fatalf("%+v", got)
		}
		close(gate)
		idle(t, a)
		if entryCount(a) != 0 {
			t.Fatal("a late answer was published after shutdown")
		}
	})
}

// A caller whose context ends after its first look at it but before it is
// admitted starts nothing: the check that matters is made where the flight
// would be reserved. Nor does a caller that is still waiting for admission
// when its context ends reserve one.
func TestAuthorityCancellationBeforeAdmission(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		t.Run("between the first look and the reservation", func(t *testing.T) {
			p := newProvider()
			a := newAuthority(p, nil)
			ctx, cancel := context.WithCancel(context.Background())
			a.afterPrecheck = cancel // the caller leaves exactly here
			age, known, err := a.lookup(ctx, a.epochFor(c, nil), c, media, 1)
			if !errors.Is(err, context.Canceled) || known || age != 0 {
				t.Fatalf("%d %v %v", age, known, err)
			}
			a.afterPrecheck = nil
			if p.total.Load() != 0 {
				t.Fatalf("%d provider requests for a caller that had gone", p.total.Load())
			}
			a.mu.Lock()
			flights, active := len(a.flights), a.active
			a.mu.Unlock()
			if flights != 0 || active != 0 {
				t.Fatalf("%d flights, %d active", flights, active)
			}
		})
		t.Run("while waiting for admission", func(t *testing.T) {
			p := newProvider()
			a := newAuthority(p, nil)
			epoch := a.epochFor(c, nil)
			ctx, cancel := context.WithCancel(context.Background())
			reached := make(chan struct{})
			a.afterPrecheck = func() { close(reached) }
			a.mu.Lock() // admission is held up
			result := goLookup2(ctx, a, epoch, c, media, 1)
			<-reached // the caller is on its way to the lock
			cancel()
			a.mu.Unlock()
			if got := recv(t, result); !errors.Is(got.err, context.Canceled) || got.known {
				t.Fatalf("%+v", got)
			}
			if p.total.Load() != 0 {
				t.Fatal("a caller that left while waiting for admission started a fetch")
			}
			a.mu.Lock()
			flights, active := len(a.flights), a.active
			a.mu.Unlock()
			if flights != 0 || active != 0 {
				t.Fatalf("%d flights, %d active", flights, active)
			}
		})
		t.Run("a caller that is still there joins at the ceiling", func(t *testing.T) {
			p := newProvider()
			p.answer(media, 1, fetched{age: 12, known: true})
			gate := p.gate(media, 1)
			a := newAuthority(p, nil)
			a.maxFlights = 1
			first := goLookup(context.Background(), a, c, media, 1)
			p.waitEntered(t, pk(media, 1))
			joined := goLookup(context.Background(), a, c, media, 1)
			gone, cancel := context.WithCancel(context.Background())
			cancel()
			if _, _, err := a.lookup(gone, a.epochFor(c, nil), c, media, 1); !errors.Is(err, context.Canceled) {
				t.Fatalf("a cancelled caller joined: %v", err)
			}
			close(gate)
			for _, r := range []<-chan lookupResult{first, joined} {
				if got := recv(t, r); got.err != nil || got.age != 12 {
					t.Fatalf("%+v", got)
				}
			}
		})
	})
}

func goLookup2(ctx context.Context, a *certAuthority, epoch uint64, c *tmdb.Client, media string, id int) <-chan lookupResult {
	out := make(chan lookupResult, 1)
	go func() {
		age, known, err := a.lookup(ctx, epoch, c, media, id)
		out <- lookupResult{age, known, err}
	}()
	return out
}

// A fetch whose own context has ended by the time it answers is not
// published, however valid its answer, and its caller is told why; the next
// caller asks again.
func TestAuthorityLateAnswersAreNotPublished(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		t.Run("past its deadline", func(t *testing.T) {
			p := newProvider()
			p.lateAnswer = true
			p.answer(media, 1, fetched{age: 0, known: false}) // would let the title through
			a := newAuthority(p, nil)
			a.timeout = 20 * time.Millisecond
			age, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1)
			if !errors.Is(err, context.DeadlineExceeded) || known || age != 0 {
				t.Fatalf("%d %v %v", age, known, err)
			}
			idle(t, a)
			if entryCount(a) != 0 {
				t.Fatal("a late answer was cached")
			}
			p.lateAnswer = false
			p.answer(media, 1, fetched{age: 18, known: true})
			if age, known, err := a.lookup(context.Background(), a.epochFor(c, nil), c, media, 1); err != nil || age != 18 || !known || p.count(media, 1) != 2 {
				t.Fatalf("%d %v %v after %d fetches", age, known, err, p.count(media, 1))
			}
		})
		t.Run("after shutdown", func(t *testing.T) {
			p := newProvider()
			p.lateAnswer = true
			p.answer(media, 1, fetched{age: 0, known: false})
			a := newAuthority(p, nil)
			waiting := goLookup(context.Background(), a, c, media, 1)
			p.waitEntered(t, pk(media, 1))
			a.close()
			if got := recv(t, waiting); !errors.Is(got.err, errCertificationClosed) {
				t.Fatalf("%+v", got)
			}
			idle(t, a)
			if entryCount(a) != 0 {
				t.Fatal("a late answer was cached after shutdown")
			}
		})
	})
}

// Whatever ends a flight (an answer, a failure, the deadline, a retired epoch,
// shutdown) gives its slot back once: with room for one flight, a new title is
// admitted after each, and the count is exactly zero when all has ended.
func TestAuthorityEveryFlightReleasesOneSlot(t *testing.T) {
	each(t, func(t *testing.T, media string) {
		c := authClient("k", "https://tmdb.test")
		p := newProvider()
		a := newAuthority(p, nil)
		a.maxFlights = 1
		a.timeout = 20 * time.Millisecond
		ctx := context.Background()
		next := 0
		title := func() int { next++; return next }
		active := func() int { a.mu.Lock(); defer a.mu.Unlock(); return a.active }
		drain := func() { // the announcements of the fetches that have ended
			for {
				select {
				case <-p.entered:
				default:
					return
				}
			}
		}
		settle := func(what string) {
			t.Helper()
			idle(t, a)
			if n := active(); n != 0 {
				t.Fatalf("after %s: %d active", what, n)
			}
		}

		id := title()
		p.answer(media, id, fetched{age: 7, known: true})
		if _, _, err := a.lookup(ctx, a.epochFor(c, nil), c, media, id); err != nil {
			t.Fatal(err)
		}
		settle("an answer")

		id = title()
		p.answer(media, id, fetched{err: errors.New("down")})
		if _, _, err := a.lookup(ctx, a.epochFor(c, nil), c, media, id); err == nil {
			t.Fatal("a failure was not an error")
		}
		settle("a failure")

		id = title()
		p.lateAnswer = true
		if _, _, err := a.lookup(ctx, a.epochFor(c, nil), c, media, id); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a deadline: %v", err)
		}
		p.lateAnswer = false
		settle("a deadline")

		id = title()
		p.deaf = true
		gate := p.gate(media, id)
		drain()
		waiting := goLookup(ctx, a, c, media, id)
		p.waitEntered(t, pk(media, id))
		a.setSource(authClient("other", "https://tmdb.test"), nil)
		if got := recv(t, waiting); !errors.Is(got.err, errCertificationRetired) {
			t.Fatalf("%+v", got)
		}
		if n := active(); n != 1 {
			t.Fatalf("a retired flight that is still fetching holds its slot: %d active", n)
		}
		close(gate)
		settle("a retired epoch")
		p.deaf = false

		// With the slot back, a title of the new source is admitted.
		c = authClient("other", "https://tmdb.test")
		id = title()
		p.answer(media, id, fetched{age: 7, known: true})
		if _, _, err := a.lookup(ctx, a.epochFor(c, nil), c, media, id); err != nil {
			t.Fatalf("a slot was not returned: %v", err)
		}
		settle("an answer in the new epoch")

		id = title()
		p.gate(media, id)
		drain()
		waiting = goLookup(ctx, a, c, media, id)
		p.waitEntered(t, pk(media, id))
		a.close()
		recv(t, waiting)
		settle("shutdown")
	})
}

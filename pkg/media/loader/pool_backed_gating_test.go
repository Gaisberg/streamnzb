package loader

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/media/decode"
	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/usenet/nntp"
	"streamnzb/pkg/usenet/pool"
)

// These tests run the loader over the real pool and real NNTP conversations, so
// the classification they check is what the pool actually produces, not what a
// fake says it would. Providers are loopback servers with scripted answers; no
// external NNTP and no sleeps: every wait is on a channel the server closes.

const (
	pbBody430  = "430 No Such Article\r\n"
	pbBody502  = "502 transient server hiccup\r\n"
	pbBodyHang = ""
	// A 431-byte article under a header that declares 430: the decoder's own
	// text reads "expected size 430 but got 431".
	pbBodyMismatch = "222 Body follows\r\n=ybegin size=430 line=128 name=t\r\n" +
		"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\r\n=yend size=430\r\n.\r\n"
)

type pbProvider struct {
	cfg    pool.ProviderConfig
	bodies atomic.Int32
	// got is signalled by every BODY command; release lets a hanging BODY go.
	got     chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *pbProvider) open() { p.once.Do(func() { close(p.release) }) }

// pbScripted starts a provider that answers every BODY with bodyResponse (a
// hanging one waits for open) and every STAT with a 430.
func pbScripted(t *testing.T, id string, priority int, bodyResponse string) *pbProvider {
	return pbScriptedBy(t, id, priority, func(string) string { return bodyResponse })
}

// pbScriptedBy is pbScripted with the answer chosen per BODY command line, so a
// provider can carry some articles and not others.
func pbScriptedBy(t *testing.T, id string, priority int, bodyFor func(cmd string) string) *pbProvider {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &pbProvider{got: make(chan struct{}, 16), release: make(chan struct{})}
	var wg sync.WaitGroup
	conns := &pbConns{}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.add(c)
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				_, _ = c.Write([]byte("200 Welcome\r\n"))
				r := bufio.NewReader(c)
				for {
					cmd, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch {
					case strings.HasPrefix(cmd, "AUTHINFO USER"):
						_, _ = c.Write([]byte("381 PASS required\r\n"))
					case strings.HasPrefix(cmd, "AUTHINFO PASS"):
						_, _ = c.Write([]byte("281 Authentication accepted\r\n"))
					case strings.HasPrefix(cmd, "GROUP"):
						_, _ = c.Write([]byte("211 group selected\r\n"))
					case strings.HasPrefix(cmd, "STAT"):
						_, _ = c.Write([]byte(pbBody430))
					case strings.HasPrefix(cmd, "BODY"):
						p.bodies.Add(1)
						select {
						case p.got <- struct{}{}:
						default:
						}
						bodyResponse := bodyFor(cmd)
						if bodyResponse == pbBodyHang {
							select {
							case <-p.release:
							case <-time.After(30 * time.Second):
							}
							return
						}
						_, _ = c.Write([]byte(bodyResponse))
					default:
						_, _ = c.Write([]byte("500 Unknown command\r\n"))
					}
				}
			}(c)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	cp := nntp.NewClientPool(addr.IP.String(), addr.Port, false, id, "pass", 2)
	p.cfg = pool.ProviderConfig{ID: id, Priority: priority, ClientPool: cp}
	t.Cleanup(func() {
		p.open()
		cp.Shutdown()
		pbStop(t, ln, conns, &wg)
	})
	return p
}

// pbDropping accepts every connection and closes it before any greeting, so
// checking a connection out of it always fails.
func pbDropping(t *testing.T, id string, priority int) pool.ProviderConfig {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	cp := nntp.NewClientPool(addr.IP.String(), addr.Port, false, id, "pass", 1)
	t.Cleanup(func() { cp.Shutdown(); pbStop(t, ln, &pbConns{}, &wg) })
	return pool.ProviderConfig{ID: id, Priority: priority, ClientPool: cp}
}

// pbConns remembers the connections a fixture accepted so that cleanup can close
// them: a handler blocked reading from a client that is still connected would
// otherwise never return, and the cleanup waiting for it would hang the package.
type pbConns struct {
	mu     sync.Mutex
	conns  []net.Conn
	closed bool
}

func (p *pbConns) add(c net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed { // accepted after cleanup began
		_ = c.Close()
		return
	}
	p.conns = append(p.conns, c)
}

func (p *pbConns) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, c := range p.conns {
		_ = c.Close()
	}
}

// pbStop ends a fixture: closing the listener releases a blocked Accept, closing
// the accepted connections releases the handlers, and the wait for them is bounded
// so a stuck goroutine fails the test instead of hanging it.
func pbStop(t *testing.T, ln net.Listener, conns *pbConns, wg *sync.WaitGroup) {
	t.Helper()
	_ = ln.Close()
	conns.closeAll()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Errorf("NNTP fixture goroutines did not stop within 10s of cleanup")
	}
}

func pbPool(t *testing.T, providers ...pool.ProviderConfig) *pool.Pool {
	t.Helper()
	p, err := pool.NewPool(&pool.Config{Providers: providers})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	return p
}

func pbID(t *testing.T, i int) string {
	return fmt.Sprintf("<%s-%d@loader.test>", strings.ReplaceAll(t.Name(), "/", "_"), i)
}

// pbFile is a file of n articles of size bytes over p, with ids unique to the
// test so the pool's process-wide-looking caches cannot cross tests.
func pbFile(t *testing.T, ctx context.Context, p *pool.Pool, n, size int) *File {
	t.Helper()
	segs := make([]nzb.Segment, n)
	for i := range segs {
		segs[i] = nzb.Segment{Number: i + 1, ID: pbID(t, i), Bytes: int64(size)}
	}
	return NewFile(ctx, &nzb.File{Subject: "video.mkv", Groups: []string{"alt.test"}, Segments: segs}, nil, p)
}

func requireNotAHole(t *testing.T, f *File, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("the read succeeded, want a failure")
	}
	if errors.Is(err, pool.ErrArticleMissingEverywhere) || errors.Is(err, ErrSegmentMissing) {
		t.Fatalf("classified as definitive: %v", err)
	}
	if holes := f.ZeroFilledSegments(); holes != 0 {
		t.Fatalf("recorded %d holes", holes)
	}
}

// A 430 from every provider in the configuration is the one thing that makes a
// hole. The verified entry then answers a second file with no provider traffic.
func TestPoolDefinitive430AcrossAllProvidersIsAHole(t *testing.T) {
	a := pbScripted(t, "a", 0, pbBody430)
	b := pbScripted(t, "b", 1, pbBody430)
	p := pbPool(t, a.cfg, b.cfg)
	ctx := context.Background()

	first := pbFile(t, ctx, p, 6, 1024)
	data, err := first.DownloadSegment(playbackCtx(), 2)
	if err != nil || len(data) != 1024 || !allZero(data) {
		t.Fatalf("definitive 430 must be a hole: %d bytes, err %v", len(data), err)
	}
	if first.ZeroFilledSegments() != 1 {
		t.Fatalf("holes = %d, want 1", first.ZeroFilledSegments())
	}
	if a.bodies.Load() != 1 || b.bodies.Load() != 1 {
		t.Fatalf("each provider must be asked once, got a=%d b=%d", a.bodies.Load(), b.bodies.Load())
	}

	// Verified cached proof: a second file over the same pool and ids is told
	// the same thing without asking anyone.
	second := pbFile(t, ctx, p, 6, 1024)
	data, err = second.DownloadSegment(playbackCtx(), 2)
	if err != nil || len(data) != 1024 || !allZero(data) {
		t.Fatalf("a verified cached proof must be a hole: %d bytes, err %v", len(data), err)
	}
	if a.bodies.Load() != 1 || b.bodies.Load() != 1 {
		t.Fatalf("the cached proof still reached the providers: a=%d b=%d", a.bodies.Load(), b.bodies.Load())
	}
}

// Everything the pool cannot vouch for stays a failing read that keeps its
// cause, whatever the 430s in it look like.
func TestPoolAmbiguousOutcomesAreNeverHoles(t *testing.T) {
	cases := map[string]struct {
		build func(t *testing.T) (*pool.Pool, int) // pool and article size
		// setup runs before the read, e.g. to seed a STAT-origin cache entry.
		setup   func(t *testing.T, p *pool.Pool)
		want430 bool
	}{
		"typed 430 with an unreachable provider (checkout failure)": {
			build: func(t *testing.T) (*pool.Pool, int) {
				return pbPool(t, pbScripted(t, "a", 0, pbBody430).cfg, pbDropping(t, "down", 1)), 1024
			},
			want430: true,
		},
		"typed 430 with a failing provider": {
			build: func(t *testing.T) (*pool.Pool, int) {
				return pbPool(t, pbScripted(t, "a", 0, pbBody430).cfg, pbScripted(t, "b", 1, pbBody502).cfg), 1024
			},
		},
		"decoder size mismatch mentioning 430": {
			build: func(t *testing.T) (*pool.Pool, int) {
				return pbPool(t, pbScripted(t, "a", 0, pbBodyMismatch).cfg), 430
			},
		},
		"STAT-origin cache entry": {
			build: func(t *testing.T) (*pool.Pool, int) {
				return pbPool(t, pbScripted(t, "a", 0, pbBody430).cfg), 1024
			},
			setup: func(t *testing.T, p *pool.Pool) {
				exists, err := p.StatSegment(context.Background(), pbID(t, 2), []string{"alt.test"})
				if exists || err != nil {
					t.Fatalf("setup: STAT must record a clean miss (exists=%v err=%v)", exists, err)
				}
			},
			want430: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p, size := tc.build(t)
			if tc.setup != nil {
				tc.setup(t, p)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			f := pbFile(t, ctx, p, 6, size)

			data, err := f.DownloadSegment(playbackCtx(), 2)
			if data != nil {
				t.Fatalf("returned %d synthetic bytes", len(data))
			}
			requireNotAHole(t, f, err)
			if !errors.Is(err, ErrSegmentInconclusive) && !decode.IsCorrupt(err) {
				t.Fatalf("want inconclusive (or confirmed corruption), got %v", err)
			}
			if tc.want430 && !nntp.IsArticleNotFound(err) {
				t.Fatalf("the original 430 cause was lost: %v", err)
			}
		})
	}
}

// A hole proven for one provider set says nothing once the set changes: the
// reconfigured pool asks again and, with one provider failing, cannot conclude.
func TestPoolReconfigurationDoesNotCarryAProofOver(t *testing.T) {
	a := pbScripted(t, "a", 0, pbBody430)
	p := pbPool(t, a.cfg)
	ctx := context.Background()

	if data, err := pbFile(t, ctx, p, 6, 1024).DownloadSegment(playbackCtx(), 2); err != nil || len(data) != 1024 {
		t.Fatalf("setup: the first configuration must prove the hole: %d bytes, err %v", len(data), err)
	}

	b := pbScripted(t, "b", 1, pbBody502)
	p.UpdateProviders([]pool.ProviderConfig{a.cfg, b.cfg})
	after := pbFile(t, ctx, p, 6, 1024)
	data, err := after.DownloadSegment(playbackCtx(), 2)
	if data != nil {
		t.Fatalf("returned %d synthetic bytes for a provider set nobody has proven", len(data))
	}
	requireNotAHole(t, after, err)
	if !errors.Is(err, ErrSegmentInconclusive) {
		t.Fatalf("want inconclusive, got %v", err)
	}
	if b.bodies.Load() == 0 {
		t.Fatal("the new provider was never asked")
	}
}

// A cancelled read is neither a hole nor a verdict.
func TestPoolCancelledReadIsNotAHole(t *testing.T) {
	hang := pbScripted(t, "hang", 0, pbBodyHang)
	p := pbPool(t, hang.cfg)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // a failed assertion must not leave the hung BODY behind
	f := pbFile(t, ctx, p, 6, 1024)

	done := make(chan error, 1)
	go func() {
		_, err := f.DownloadSegment(playbackCtx(), 2)
		done <- err
	}()
	select {
	case <-hang.got:
	case err := <-done:
		t.Fatalf("the read ended before a BODY reached the provider: %v", err)
	case <-time.After(gateBound):
		t.Fatal("no BODY reached the provider")
	}
	cancel()
	err := awaitSignal(t, done, "the cancelled read to return")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	requireNotAHole(t, f, err)
	if errors.Is(err, ErrSegmentInconclusive) {
		t.Fatalf("a cancellation must not read as an inconclusive retrieval: %v", err)
	}
}

// The first segment goes through FetchSegmentFirst, which never attests a fresh
// miss. Its failure is still a failed read and never padding, but it is not a
// verdict about the release: even a 430 from every provider it asked is a bare
// typed 430 here, and the loader does not promote it. The 430 stays on the chain.
func TestPoolFirstSegmentFailsWithoutAVerdictUnlessAttested(t *testing.T) {
	t.Run("430 from every provider asked, unattested", func(t *testing.T) {
		p := pbPool(t, pbScripted(t, "a", 0, pbBody430).cfg, pbScripted(t, "b", 1, pbBody430).cfg)
		f := pbFile(t, context.Background(), p, 6, 1024)
		data, err := f.DownloadSegment(playbackCtx(), 0)
		if data != nil || err == nil {
			t.Fatalf("want a failing first segment, got %d bytes, err %v", len(data), err)
		}
		if errors.Is(err, ErrSegmentMissing) || errors.Is(err, pool.ErrArticleMissingEverywhere) {
			t.Fatalf("FetchSegmentFirst attests nothing, so this is no verdict: %v", err)
		}
		if !errors.Is(err, ErrSegmentInconclusive) || !nntp.IsArticleNotFound(err) {
			t.Fatalf("want an inconclusive failure that keeps its typed 430, got %v", err)
		}
		if f.ZeroFilledSegments() != 0 {
			t.Fatal("the first segment was zero-filled")
		}
	})
	t.Run("verified cached proof", func(t *testing.T) {
		p := pbPool(t, pbScripted(t, "a", 0, pbBody430).cfg, pbScripted(t, "b", 1, pbBody430).cfg)
		f := pbFile(t, context.Background(), p, 6, 1024)
		// A full-coverage fetch of the same article attests it and publishes the
		// proof FetchSegmentFirst then reads back from the pool's cache.
		if _, err := p.FetchSegment(context.Background(), &nzb.Segment{ID: pbID(t, 0)}, []string{"alt.test"}); !errors.Is(err, pool.ErrArticleMissingEverywhere) {
			t.Fatalf("setup: the full-coverage fetch must attest the miss, got %v", err)
		}
		data, err := f.DownloadSegment(playbackCtx(), 0)
		if data != nil || !errors.Is(err, ErrSegmentMissing) {
			t.Fatalf("a verified proof must make the missing first segment a verdict, got %d bytes, err %v", len(data), err)
		}
		if f.ZeroFilledSegments() != 0 {
			t.Fatal("the first segment was zero-filled")
		}
	})
	t.Run("430 with a failing provider", func(t *testing.T) {
		p := pbPool(t, pbScripted(t, "a", 0, pbBody430).cfg, pbScripted(t, "b", 1, pbBody502).cfg)
		f := pbFile(t, context.Background(), p, 6, 1024)
		data, err := f.DownloadSegment(playbackCtx(), 0)
		if data != nil || err == nil {
			t.Fatalf("want a failing first segment, got %d bytes, err %v", len(data), err)
		}
		if errors.Is(err, ErrSegmentMissing) || !errors.Is(err, ErrSegmentInconclusive) {
			t.Fatalf("a first segment the pool could not settle must be inconclusive: %v", err)
		}
	})
}

// pbAuthRejecting greets and then refuses the login, the way a provider with a
// bad or expired account does.
func pbAuthRejecting(t *testing.T, id string, priority int) pool.ProviderConfig {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	conns := &pbConns{}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.add(c)
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				_, _ = c.Write([]byte("200 Welcome\r\n"))
				r := bufio.NewReader(c)
				for {
					cmd, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch {
					case strings.HasPrefix(cmd, "AUTHINFO USER"):
						_, _ = c.Write([]byte("381 PASS required\r\n"))
					case strings.HasPrefix(cmd, "AUTHINFO PASS"):
						_, _ = c.Write([]byte("481 Authentication failed\r\n"))
					default:
						_, _ = c.Write([]byte("502 Authentication required\r\n"))
					}
				}
			}(c)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	cp := nntp.NewClientPool(addr.IP.String(), addr.Port, false, id, "pass", 1)
	t.Cleanup(func() { cp.Shutdown(); pbStop(t, ln, conns, &wg) })
	return pool.ProviderConfig{ID: id, Priority: priority, ClientPool: cp}
}

// One provider's 430 beside another whose login is refused covers only half the
// configuration.
func TestPoolAuthenticationFailureBesideA430IsNotAHole(t *testing.T) {
	p := pbPool(t, pbScripted(t, "a", 0, pbBody430).cfg, pbAuthRejecting(t, "locked", 1))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	f := pbFile(t, ctx, p, 6, 1024)

	data, err := f.DownloadSegment(playbackCtx(), 2)
	if data != nil {
		t.Fatalf("returned %d synthetic bytes", len(data))
	}
	requireNotAHole(t, f, err)
	if !errors.Is(err, ErrSegmentInconclusive) {
		t.Fatalf("want inconclusive, got %v", err)
	}
}

// FetchSegmentFirst leaves a provider that has recently answered a run of 430s
// out of its race. When the one it does ask answers a typed 430, that is half
// the configuration's word and the other half, which carries the article, was
// never asked. The read fails without padding and without a verdict; it
// succeeds once the provider is eligible again.
func TestPoolBenchedProviderBesideATyped430IsNotAMissingFirstSegment(t *testing.T) {
	const warmPrefix = "<warm-"
	good := pbScriptedBy(t, "good", 0, func(cmd string) string {
		if strings.Contains(cmd, warmPrefix) {
			return pbBody430
		}
		return "222 Body follows\r\n=ybegin size=4 line=128 name=t\r\ndata\r\n=yend size=4\r\n.\r\n"
	})
	// Only "good" may arm a cooloff: "empty" answers the warm-up articles with a
	// failure that is not a 430, and the target with a typed 430.
	empty := pbScriptedBy(t, "empty", 1, func(cmd string) string {
		if strings.Contains(cmd, warmPrefix) {
			return pbBody502
		}
		return pbBody430
	})
	p := pbPool(t, good.cfg, empty.cfg)
	ctx := context.Background()

	// Five consecutive 430s from "good" arm its cooloff, which benches it.
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("%s%d@bench.test>", warmPrefix, i)
		if _, err := p.FetchSegment(ctx, &nzb.Segment{ID: id}, []string{"alt.test"}); err == nil {
			t.Fatalf("setup: warm article %d was served", i)
		}
	}

	f := pbFile(t, ctx, p, 6, 4)
	before := good.bodies.Load()
	data, err := f.DownloadSegment(playbackCtx(), 0)
	if data != nil || err == nil {
		t.Fatalf("want a failing first segment while the provider that carries it is benched, got %d bytes, err %v", len(data), err)
	}
	if good.bodies.Load() != before {
		t.Fatal("the benched provider was asked anyway, so this configuration does not show the case")
	}
	if errors.Is(err, ErrSegmentMissing) || errors.Is(err, pool.ErrArticleMissingEverywhere) {
		t.Fatalf("a typed 430 from the one provider asked was promoted to a verdict: %v", err)
	}
	if !errors.Is(err, ErrSegmentInconclusive) || !nntp.IsArticleNotFound(err) {
		t.Fatalf("want an inconclusive failure that keeps its typed 430, got %v", err)
	}
	if f.ZeroFilledSegments() != 0 {
		t.Fatal("the first segment was zero-filled")
	}

	// Cooloff is a time window, so eligibility is restored the way a reload
	// does: the provider leaves the configuration and comes back clean.
	p.UpdateProviders([]pool.ProviderConfig{empty.cfg})
	p.UpdateProviders([]pool.ProviderConfig{good.cfg, empty.cfg})
	data, err = pbFile(t, ctx, p, 6, 4).DownloadSegment(playbackCtx(), 0)
	if err != nil || len(data) != 4 {
		t.Fatalf("once the provider is eligible the read must succeed with its 4 bytes: %q, err %v", data, err)
	}
}

// A provider failure is not a cancellation because of what its text, or the
// article id inside it, says. Only typed context errors and the context itself
// are cancellation; everything else that is not corruption or attested absence
// is an inconclusive retrieval, at the first segment as well as past it.
func TestOrdinaryFailureIsNotACancellationWhateverTheArticleIdSays(t *testing.T) {
	const size = 1024
	cases := map[string]error{
		"network failure":                      fmt.Errorf("fetch segment <canceled-3@x>: read tcp 192.0.2.1:119: i/o timeout"),
		"british spelling":                     fmt.Errorf("fetch segment <cancelled-3@x>: %w", errors.New("502 server busy")),
		"decoder size mismatch mentioning 430": fmt.Errorf("fetch segment <canceled-3@x>: %w", errors.New("yenc: expected size 430 but got 431")),
		"unverified 430":                       fmt.Errorf("fetch segment <canceled-3@x>: 430 No Such Article"),
	}
	for name, cause := range cases {
		for _, index := range []int{0, 3} {
			t.Run(fmt.Sprintf("%s at %d", name, index), func(t *testing.T) {
				f := newGatingFile(8, size, newIndexErrFetcher(size, map[int]error{index: cause}))
				data, err := f.DownloadSegment(playbackCtx(), index)
				if data != nil || err == nil {
					t.Fatalf("want a failing read, got %d bytes, err %v", len(data), err)
				}
				if isContextErr(err) {
					t.Fatalf("an ordinary failure was read as a cancellation: %v", err)
				}
				if !errors.Is(err, ErrSegmentInconclusive) {
					t.Fatalf("want ErrSegmentInconclusive, got %v", err)
				}
				if errors.Is(err, ErrSegmentMissing) || errors.Is(err, pool.ErrArticleMissingEverywhere) {
					t.Fatalf("classified as proven absent: %v", err)
				}
				if !strings.Contains(err.Error(), cause.Error()) {
					t.Fatalf("the decoder or provider cause was not preserved: %v", err)
				}
				if holes := f.ZeroFilledSegments(); holes != 0 {
					t.Fatalf("recorded %d holes", holes)
				}
			})
		}
	}

	// Typed context errors, and a finished context, still are cancellation.
	f := newGatingFile(8, size, newIndexErrFetcher(size, map[int]error{3: fmt.Errorf("fetch segment: %w", context.DeadlineExceeded)}))
	if _, err := f.DownloadSegment(playbackCtx(), 3); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrSegmentInconclusive) {
		t.Fatalf("a typed deadline must stay a deadline, got %v", err)
	}
}

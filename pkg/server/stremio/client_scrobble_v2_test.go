package stremio

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/services/metadata/scrobble"
	"streamnzb/pkg/session"
)

func (h *scrobbleHarness) pause(playback string, position float64) {
	h.reportTitle("kitsu:114:1", playback, ClientPlaybackProgress, position, true)
}

func (h *scrobbleHarness) reportTitle(contentID, playback string, event ClientPlaybackEvent, position float64, paused bool) {
	device, playSession, _ := strings.Cut(playback, "|")
	h.server.ReportClientPlayback(h.stream, ClientPlayback{ContentID: contentID, Device: device, Address: "127.0.0.1", PlaySession: playSession, Event: event, PositionSeconds: position, Paused: paused})
}

func (h *scrobbleHarness) setDelay(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.delay = d
}

// wantSends checks what landed, in order: verb and progress, and that each
// went to the API version wanted.
func wantSends(t *testing.T, sent []sentScrobble, v2 bool, want ...sentScrobble) {
	t.Helper()
	if len(sent) != len(want) {
		t.Fatalf("sent %+v, want %d", sent, len(want))
	}
	for i, w := range want {
		wantScrobble(t, sent[i], w.verb, w.progress)
		if sent[i].v2 != v2 {
			t.Fatalf("send %d went to v2=%v, want %v: %+v", i, sent[i].v2, v2, sent[i])
		}
	}
}

func send(verb string, progress float64) sentScrobble {
	return sentScrobble{verb: verb, progress: progress}
}

// Every client-reported send is v2 and names the app.
func TestClientReportsUseV2WithTheAppName(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	h.report("a", ClientPlaybackStart, 120)
	h.pause("a", 1224) // 85%: a pause all the same
	h.report("a", ClientPlaybackProgress, 1224)
	h.report("a", ClientPlaybackStop, 1300)
	sent := h.settle(t, 4)
	wantSends(t, sent, true, send("start", 8.33), send("pause", 85), send("start", 85), send("stop", 90.28))
	for _, s := range sent {
		if s.body["app_name"] != "StreamNZB (Jellyfin)" {
			t.Fatalf("app_name = %v in %+v", s.body["app_name"], s)
		}
	}
}

// Simkl hears a start and a stop, whatever pauses come between; MDBList
// hears all four.
func TestSimklGetsNoPauseOrResume(t *testing.T) {
	h, report, pause := odinPausing(t)
	report(ClientPlaybackStart, 1649)
	pause(1700)
	report(ClientPlaybackProgress, 1701)
	report(ClientPlaybackStop, 1769)
	mdblist, simkl := byTarget(h.settle(t, 6))
	wantSends(t, mdblist, true, send("start", 59.11), send("pause", 60.94), send("start", 60.97), send("stop", 63.41))
	wantSends(t, simkl, false, send("start", 59.11), send("stop", 63.41))
}

// odinPausing is odinHarness, a series both Simkl and MDBList can place, with
// a paused report besides.
func odinPausing(t *testing.T) (*scrobbleHarness, func(ClientPlaybackEvent, float64), func(float64)) {
	t.Helper()
	h, report := odinHarness(t)
	h.servedMKV(t, 2789792)
	return h, report, func(position float64) {
		h.server.ReportClientPlayback(h.stream, ClientPlayback{ContentID: "tt10986410:4:3", Device: "odin", Address: "127.0.0.1", PlaySession: "ps", Event: ClientPlaybackProgress, PositionSeconds: position, Paused: true})
	}
}

func byTarget(sent []sentScrobble) (mdblist, simkl []sentScrobble) {
	for _, s := range sent {
		if s.simkl {
			simkl = append(simkl, s)
		} else {
			mdblist = append(mdblist, s)
		}
	}
	return mdblist, simkl
}

// A playback first heard of paused starts and pauses; a repeated start that
// no longer says paused resumes it.
func TestPausedFirstReportAndResumeByStart(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	h.pause("a|p", 720)
	h.report("a|p", ClientPlaybackStart, 720)
	wantSends(t, h.settle(t, 3), true, send("start", 50), send("pause", 50), send("start", 50))
}

// Going quiet while paused sends MDBList nothing, at any progress: a stop
// would mark it watched. Simkl keeps its stop.
func TestPausedIdleExpiry(t *testing.T) {
	h, report, pause := odinPausing(t)
	h.server.clientPlayback.timings.idleTTL = 300 * time.Millisecond
	report(ClientPlaybackStart, 1649)
	pause(2400)
	time.Sleep(600 * time.Millisecond)
	mdblist, simkl := byTarget(h.settle(t, 4))
	wantSends(t, mdblist, true, send("start", 59.11), send("pause", 86.03))
	wantSends(t, simkl, false, send("start", 59.11), send("stop", 86.03))

	// Reporting again is a new playback.
	report(ClientPlaybackProgress, 2400)
	wantBoth(t, h.settle(t, 6)[4:], "start", 86.03)
}

// The pause of one episode is not overtaken by the next one's start, and
// neither is a second device's.
func TestJellyfinSendsShareOneLanePerStream(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	next := h.addEpisode(t, 2)
	h.report("a|p", ClientPlaybackStart, 0)
	h.settle(t, 1)
	h.setDelay(200 * time.Millisecond)
	h.pause("a|p", 1224)
	h.reportTitle(next, "a|q", ClientPlaybackStart, 0, false)
	h.reportTitle(next, "tv|r", ClientPlaybackStart, 144, false)
	if n := h.laneWaiting(); n != 2 {
		t.Fatalf("%d sends wait, want the two starts behind the pause", n)
	}
	h.server.scrobbleSends.Wait()
	wantSends(t, h.sentSoFar(), true, send("start", 0), send("pause", 85), send("start", 0), send("start", 10))
}

// A Jellyfin fallback stays on the legacy API but takes its turn on the
// Jellyfin lane.
func TestFallbackSharesTheJellyfinLaneOnV1(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{runtime: 10})
	h.server.clientPlayback.timings.reportGrace = 100 * time.Millisecond
	next := h.addEpisode(t, 2)
	h.setDelay(500 * time.Millisecond)
	h.serveRange(t, "bytes=0-", 60e6, 0, jellyfinServe("silent"))
	time.Sleep(250 * time.Millisecond) // the fallback's start is in flight
	h.reportTitle(next, "tv|p", ClientPlaybackStart, 0, false)
	h.server.scrobbleSends.Wait()
	sent := h.sentSoFar()
	if len(sent) != 3 || sent[0].v2 || sent[1].v2 || !sent[2].v2 {
		t.Fatalf("want the fallback's legacy start and stop, then the report's v2 start: %+v", sent)
	}
}

// Stremio's transport keeps the legacy API and a lane per title: one title's
// send gets through while another's is still held.
func TestStremioTitlesStayIndependent(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	other := h.server.sessionManager.PeekSession("stream:Test:anime:" + h.addEpisode(t, 2) + ":0")
	arrived, release := h.holdNext(t)
	h.server.scrobbleStart(h.stream, h.sess, nil)
	select {
	case <-arrived:
	case <-time.After(3 * time.Second):
		t.Fatal("the first title's start never reached the fake")
	}
	h.server.scrobbleStart(h.stream, other, nil)
	sent := h.settle(t, 1) // the held request is not recorded until released
	if show, _ := sent[0].body["show"].(map[string]any); show["episode"] != float64(2) {
		t.Fatalf("want the second title's start past the held one: %+v", sent)
	}
	release()
	sent = h.settle(t, 2)
	if sent[0].v2 || sent[1].v2 {
		t.Fatalf("transport sends went to v2: %+v", sent)
	}
}

// Past the bound the lane drops starts and resumes first, then pauses and
// partial stops, and watched stops last: the pause and the watched stop of
// an earlier title survive a flood of later starts.
func TestFullJellyfinLaneDropsStartsFirst(t *testing.T) {
	logger.Init("WARN")
	h := newScrobbleHarness(t, harnessOpts{})
	next := h.addEpisode(t, 2)
	h.setDelay(100 * time.Millisecond)
	h.report("a|p", ClientPlaybackStart, 0) // in flight
	h.pause("a|p", 1224)
	h.report("b|p", ClientPlaybackStart, 0)
	h.report("b|p", ClientPlaybackStop, 1368)
	for i := range maxQueuedScrobbles {
		h.reportTitle(next, fmt.Sprintf("d%d|p", i), ClientPlaybackStart, float64(i), false)
	}
	if n := h.laneWaiting(); n != maxQueuedScrobbles {
		t.Fatalf("%d sends waiting, want the bound %d", n, maxQueuedScrobbles)
	}
	h.server.scrobbleSends.Wait() // every dropped send released its count
	sent := h.sentSoFar()
	if len(sent) != maxQueuedScrobbles+1 {
		t.Fatalf("sent %d: %+v", len(sent), sent)
	}
	wantScrobble(t, sent[1], "pause", 85)
	wantScrobble(t, sent[2], "stop", 95)
	// The oldest starts went: b's, then the first two devices'.
	wantScrobble(t, sent[3], "start", 0.14)
	if !slices.ContainsFunc(logger.GetHistory(), func(line string) bool {
		return strings.Contains(line, "Scrobble dropped: the queue is full") && strings.Contains(line, "attempt=client-")
	}) {
		t.Fatal("no diagnostic names the dropped send")
	}
}

// A slow start or resume is not overtaken by the next title's start.
func TestSlowStartOrResumeIsNotOvertaken(t *testing.T) {
	for _, resume := range []bool{false, true} {
		h := newScrobbleHarness(t, harnessOpts{})
		next := h.addEpisode(t, 2)
		before := 0
		if resume {
			h.report("a|p", ClientPlaybackStart, 0)
			h.pause("a|p", 720)
			h.settle(t, 2)
			before = 2
		}
		h.mu.Lock()
		h.startLag = 500 * time.Millisecond
		h.mu.Unlock()
		h.report("a|p", ClientPlaybackProgress, 720) // the start, or the resume
		h.reportTitle(next, "a|q", ClientPlaybackStart, 144, false)
		sent := h.settle(t, before+2)[before:]
		wantScrobble(t, sent[0], "start", 50)
		wantScrobble(t, sent[1], "start", 10)
	}
}

// A paused report trailing its playback's stop is the stopped playback's own;
// a new play session stops a paused one where it was and starts afresh.
func TestPausedPlaybackStopReopenAndReplace(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	h.report("a|p", ClientPlaybackStart, 0)
	h.report("a|p", ClientPlaybackStop, 720)
	h.pause("a|p", 720)
	h.settle(t, 2)
	h.report("a|q", ClientPlaybackStart, 720)
	h.pause("a|q", 1224)
	h.report("a|r", ClientPlaybackStart, 0)
	h.pause("a|q", 1224) // late, from the replaced session
	wantSends(t, h.settle(t, 6)[2:], true, send("start", 50), send("pause", 85), send("stop", 85), send("start", 0))
}

// Stremio's legacy sends and a Jellyfin client's v2 sends of one title go
// their own ways: a slow legacy stop holds back nothing.
func TestSameTitleStremioAndJellyfinStayApart(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	item, _ := h.server.scrobbleItemForSession(h.sess)
	targets := scrobbleTargets(h.server.runtime(), h.stream)
	h.mu.Lock()
	h.stopLag = 500 * time.Millisecond
	h.mu.Unlock()
	h.server.sendScrobble(targets, clientPlaybackKey(h.stream, h.sess.ContentID), h.sess.ContentID, scrobble.VerbStop, item, 40, scrobbleOrigin{})
	time.Sleep(50 * time.Millisecond)
	h.pause("a|p", 720) // v2 start and pause
	sent := h.settle(t, 3)
	if !sent[0].v2 || !sent[1].v2 || sent[2].v2 {
		t.Fatalf("want the v2 start and pause past the slow legacy stop: %+v", sent)
	}
}

// The two full-lane policies, by what each drops.
func TestFullLaneEviction(t *testing.T) {
	at := func(verb string, progress float64) laneSend { return laneSend{verb: verb, progress: progress} }
	watched, partial, pause := at("stop", 90), at("stop", 40), at("pause", 85)
	start, resume := at("start", 0), at("resume", 50)
	for _, c := range []struct {
		name string
		all  []laneSend // the newest send last
		drop int
	}{
		{"oldest start or resume", []laneSend{watched, resume, start, pause}, 1},
		{"a new start, when all else outranks it", []laneSend{watched, pause, start}, 2},
		{"then the oldest pause or partial stop", []laneSend{watched, partial, pause, watched}, 1},
		{"a pause and a partial stop rank alike", []laneSend{pause, partial}, 0},
		{"then the oldest watched stop", []laneSend{watched, watched}, 0},
	} {
		if got := evict(c.all); got != c.drop {
			t.Errorf("%s: drops %d, want %d", c.name, got, c.drop)
		}
	}
	// A title lane drops what a later send makes moot, as before: the start
	// first, and a pause never reaches it.
	if got := overflow([]laneSend{partial, start, watched}, watched); got != 1 {
		t.Errorf("legacy: drops %d, want the start", got)
	}
	if got := overflow([]laneSend{partial, watched}, partial); got != 0 {
		t.Errorf("legacy: drops %d, want the partial stop a later one replaces", got)
	}
}

// holdNext parks the next request at the fake. It is recorded only once
// released, so whatever is recorded meanwhile got past it.
func (h *scrobbleHarness) holdNext(t *testing.T) (arrived <-chan struct{}, release func()) {
	t.Helper()
	gate, parked := make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.gate, h.arrived = gate, parked
	h.mu.Unlock()
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	return parked, release
}

func (h *scrobbleHarness) waitingOn(lane string) int {
	h.server.scrobbleLanes.mu.Lock()
	defer h.server.scrobbleLanes.mu.Unlock()
	return len(h.server.scrobbleLanes.lanes[lane])
}

// queuedBehind fails unless n sends come to wait on lane while nothing has
// got past the held request.
func (h *scrobbleHarness) queuedBehind(t *testing.T, lane string, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for h.waitingOn(lane) != n {
		if sent := h.sentSoFar(); len(sent) > 0 || time.Now().After(deadline) {
			t.Fatalf("%d sends wait on %q, want %d; past the held request: %+v", h.waitingOn(lane), lane, n, sent)
		}
		time.Sleep(time.Millisecond)
	}
}

const (
	jellyfinLane = "jellyfin\x00MDBList\x00Test"
	titleLane    = "MDBList|Test|kitsu:114:1"
)

func (h *scrobbleHarness) servedHalf() {
	h.sess.NoteServedWindow(session.ServeWindow{StartOffset: 0, MaxOffset: 500, TotalSize: 1000, Elapsed: time.Hour})
}

func silentServe() *reportingServe {
	return &reportingServe{device: "silent", address: "127.0.0.1", began: time.Now(), media: true}
}

// A session's transport stop takes the lane its start took, whoever ends the
// session, so it cannot overtake it.
func TestTransportStopFollowsItsStartsLane(t *testing.T) {
	t.Run("jellyfin fallback start, stremio stop", func(t *testing.T) {
		h := newScrobbleHarness(t, harnessOpts{})
		h.server.clientPlayback.timings.reportGrace = time.Hour
		next := h.addEpisode(t, 2)
		arrived, release := h.holdNext(t)
		h.reportTitle(next, "tv|p", ClientPlaybackStart, 0, false)
		<-arrived // the Jellyfin lane is busy
		h.servedHalf()
		rs := silentServe()
		h.server.scrobbleStart(h.stream, h.sess, rs)
		h.server.runFallbackStart(rs)
		h.server.scrobbleStopIfIdle(h.stream, h.sess, nil)
		h.queuedBehind(t, jellyfinLane, 2)
		release()
		sent := h.settle(t, 3)
		wantSends(t, sent[1:], false, send("start", 50), send("stop", 50))
	})
	t.Run("stremio start, jellyfin fallback stop", func(t *testing.T) {
		h := newScrobbleHarness(t, harnessOpts{})
		h.server.clientPlayback.timings.reportGrace = 10 * time.Millisecond
		h.servedHalf()
		arrived, release := h.holdNext(t)
		h.server.scrobbleStart(h.stream, h.sess, nil)
		<-arrived
		h.server.scrobbleStopIfIdle(h.stream, h.sess, silentServe())
		h.queuedBehind(t, titleLane, 1)
		release()
		wantSends(t, h.settle(t, 2), false, send("start", 50), send("stop", 50))
	})
}

// A stop decided while the start is still being built waits for it.
func TestTransportStopWaitsForAStartBeingBuilt(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	h.servedHalf()
	item, ok := h.server.scrobbleItemForSession(h.sess)
	building, finish := make(chan struct{}), make(chan struct{})
	started, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(started)
		h.server.transportStart(h.stream, h.sess, func() (scrobble.Item, bool) {
			close(building)
			<-finish
			return item, ok
		}, true)
	}()
	<-building
	go func() {
		defer close(stopped)
		h.server.scrobbleStopIfIdle(h.stream, h.sess, nil)
	}()
	// The wait only bounds how long an undecided stop is watched for.
	select {
	case <-stopped:
		t.Error("the stop was decided before the start was queued")
	case <-time.After(200 * time.Millisecond):
	}
	close(finish)
	<-started
	<-stopped
	wantSends(t, h.settle(t, 2), false, send("start", 50), send("stop", 50))
}

// Simkl's start and stop are the same whichever client opens or ends the
// session.
func TestTransportOriginLeavesSimklAlone(t *testing.T) {
	h, _ := odinHarness(t)
	h.server.clientPlayback.timings.reportGrace = time.Hour
	h.servedHalf()
	rs := silentServe()
	h.server.scrobbleStart(h.stream, h.sess, rs)
	h.server.runFallbackStart(rs)
	h.server.scrobbleStopIfIdle(h.stream, h.sess, nil)
	_, simklSends := byTarget(h.settle(t, 4))
	wantSends(t, simklSends, false, send("start", 50), send("stop", 50))
}

// A pause with nothing to place it waits, and goes out once, when a report
// gives a position.
func TestPendingPause(t *testing.T) {
	const unknown = -1
	for _, c := range []struct {
		name string
		play func(h *scrobbleHarness)
		want []sentScrobble
	}{
		{"sent once a position arrives", func(h *scrobbleHarness) {
			h.pause("a|p", unknown)
			h.pause("a|p", 720)
			h.pause("a|p", 720)
		}, []sentScrobble{send("start", 0), send("pause", 50)}},
		{"cancelled by a resume", func(h *scrobbleHarness) {
			h.pause("a|p", unknown)
			h.report("a|p", ClientPlaybackProgress, 720)
		}, []sentScrobble{send("start", 0)}},
		{"dropped by a stop", func(h *scrobbleHarness) {
			h.pause("a|p", unknown)
			h.report("a|p", ClientPlaybackStop, 900)
			h.report("a|p", ClientPlaybackStart, 900)
		}, []sentScrobble{send("start", 0), send("stop", 62.5), send("start", 62.5)}},
		{"not carried to a new play session, nor revived by the old", func(h *scrobbleHarness) {
			h.pause("a|p", unknown)
			h.report("a|q", ClientPlaybackStart, 0)
			h.report("a|q", ClientPlaybackProgress, 720)
			h.pause("a|p", 720)
		}, []sentScrobble{send("start", 0), send("start", 0)}},
		{"zero is a position", func(h *scrobbleHarness) {
			h.pause("a|p", 0)
		}, []sentScrobble{send("start", 0), send("pause", 0)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newScrobbleHarness(t, harnessOpts{})
			c.play(h)
			wantSends(t, h.settle(t, len(c.want)), true, c.want...)
		})
	}
}

func TestPendingPauseWaitsForARuntime(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{noRuntime: true})
	h.pause("a|p", 720)
	h.settle(t, 1)
	h.sess.SetMediaCapabilities(&session.MediaCapabilities{DurationSeconds: 1440})
	h.pause("a|p", 720)
	wantSends(t, h.settle(t, 2), true, send("start", 0), send("pause", 50))
}

// A title no id placed yet keeps its pause until one does.
func TestPendingPauseWaitsForAnID(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	open := func(id string, meta *session.AvailReportMeta) {
		sess, err := h.server.sessionManager.CreateSession(id, h.sess.NZB(), nil, meta)
		if err != nil {
			t.Fatal(err)
		}
		sess.ContentType, sess.ContentID = "series", "tt0426711:1:9"
		sess.SetMediaCapabilities(&session.MediaCapabilities{DurationSeconds: 1440})
		h.server.clientPlayback.noteServed(h.stream, sess)
	}
	open("stream:Test:series:unplaced:0", &session.AvailReportMeta{})
	h.reportTitle("tt0426711:1:9", "a|p", ClientPlaybackProgress, 720, true)
	open("stream:Test:series:placed:0", &session.AvailReportMeta{ImdbID: "tt0426711", Season: 1, Episode: 9})
	h.reportTitle("tt0426711:1:9", "a|p", ClientPlaybackProgress, 720, true)
	wantSends(t, h.settle(t, 1), true, send("pause", 50))
}

// Quiet while a pause is still pending: no position, so no stop anywhere.
func TestPendingPauseIdleExpiry(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	h.server.clientPlayback.timings.idleTTL = 100 * time.Millisecond
	h.pause("a|p", -1)
	time.Sleep(300 * time.Millisecond)
	wantSends(t, h.settle(t, 1), true, send("start", 0))
}

func TestPendingPauseLeavesSimklAlone(t *testing.T) {
	h, report, pause := odinPausing(t)
	report(ClientPlaybackStart, -1)
	pause(-1)
	pause(1700)
	mdblist, simklSends := byTarget(h.settle(t, 3))
	wantSends(t, mdblist, true, send("start", 0), send("pause", 60.94))
	wantSends(t, simklSends, false, send("start", 0))
}

// A full shared lane ranks a stop by the percentage it will send.
func TestEvictionRanksTheTransmittedProgress(t *testing.T) {
	pause := laneSend{verb: scrobble.VerbPause, progress: 85}
	for _, c := range []struct {
		progress float64
		drop     int // of {the stop, a newer pause}
	}{
		{79.994, 0}, // sent as 79.99: partial, the older of equals
		{79.996, 1}, // sent as 80: watched, the pause goes
		{80, 1},
	} {
		if got := evict([]laneSend{{verb: scrobble.VerbStop, progress: c.progress}, pause}); got != c.drop {
			t.Errorf("stop at %v: drops %d, want %d", c.progress, got, c.drop)
		}
	}
}

// Building one session's scrobble item can wait on a database lookup. That
// holds back no other session: its playback handler serves the whole file and
// sends its start and stop meanwhile.
func TestSlowItemLookupHoldsBackNoOtherSession(t *testing.T) {
	// other turns the harness to the second session.
	for name, other := range map[string]func(t *testing.T, h *scrobbleHarness){
		"another title": func(t *testing.T, h *scrobbleHarness) {
			h.sess = h.server.sessionManager.PeekSession("stream:Test:anime:" + h.addEpisode(t, 2) + ":0")
		},
		"another slot of the same title": func(t *testing.T, h *scrobbleHarness) {
			h.openSession(t, "stream:Test:anime:kitsu:114:1:1")
		},
		"another stream": func(t *testing.T, h *scrobbleHarness) {
			h.stream = &auth.Stream{Username: "Second", MDBListScrobble: true}
			h.openSession(t, "stream:Second:anime:kitsu:114:1:0")
		},
		"a replacement at the same slot": func(t *testing.T, h *scrobbleHarness) {
			id := h.sess.ID
			h.server.sessionManager.DeleteSession(id)
			h.openSession(t, id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newScrobbleHarness(t, harnessOpts{runtime: 10})
			// Linked before the registry first reads the accounts.
			scrobble.NewStore[map[string]any](h.dir, "mdblist_tokens").Set("Second", map[string]any{
				"access_token": "token2", "refresh_token": "refresh2",
				"created_at":  time.Now().Format(time.RFC3339),
				"fingerprint": scrobble.CredentialFingerprint("client-id"),
			})
			first, firstStream := h.sess, h.stream
			item, ok := h.server.scrobbleItemForSession(first)
			looking, found := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(found) })
			firstDone := make(chan struct{})
			go func() {
				defer close(firstDone)
				h.server.transportStart(firstStream, first, func() (scrobble.Item, bool) {
					close(looking)
					<-found
					return item, ok
				}, false)
			}()
			<-looking

			other(t, h)
			h.sess.SetMediaCapabilities(&session.MediaCapabilities{DurationSeconds: 10})
			served := make(chan struct{})
			go func() {
				defer close(served)
				h.serveRange(t, "bytes=0-", 60e6, 0, nil)
			}()
			t.Cleanup(func() { release(); <-served; <-firstDone })
			select {
			case <-served:
			case <-time.After(10 * time.Second):
				t.Fatalf("the second session's playback waited on the first's lookup, %d bytes in", h.sess.BytesRead())
			}
			if got := h.sess.BytesRead(); got != diagFileSize {
				t.Fatalf("served %d of %d bytes", got, diagFileSize)
			}
			starts, stops := countVerbs(h.settle(t, 2))
			if starts != 1 || stops != 1 {
				t.Fatalf("second session sent %d starts and %d stops", starts, stops)
			}
			select {
			case <-firstDone:
				t.Fatal("the first lookup was not being held")
			default:
			}

			release()
			<-firstDone
			h.settle(t, 3)
			h.server.scrobbleSends.Wait()
		})
	}
}

// openSession turns the harness to a new media session for its episode.
func (h *scrobbleHarness) openSession(t *testing.T, id string) {
	t.Helper()
	data := &nzb.NZB{Files: []nzb.File{{Subject: "video.mkv", Segments: []nzb.Segment{{ID: "<c>", Bytes: 10}}}}}
	sess, err := h.server.sessionManager.CreateSession(id, data, nil, &session.AvailReportMeta{KitsuID: "114", ImdbID: "tt0426711", TmdbID: "30982", TvdbID: "72905", Season: 1, Episode: 1})
	if err != nil {
		t.Fatal(err)
	}
	sess.ContentType, sess.ContentID = "anime", "kitsu:114:1"
	h.sess = sess
}

// Requests sharing a session send one start and one stop between them.
func TestConcurrentTransportCallsOnOneSession(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	h.servedHalf()
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { h.server.scrobbleStart(h.stream, h.sess, nil) })
	}
	wg.Wait()
	for range 16 {
		wg.Go(func() { h.server.scrobbleStopIfIdle(h.stream, h.sess, nil) })
	}
	wg.Wait()
	wantSends(t, h.settle(t, 2), false, send("start", 50), send("stop", 50))
}

// setRuntime gives the harness's session a runtime, as inspecting the file does.
func (h *scrobbleHarness) setRuntime(seconds float64) {
	h.sess.SetMediaCapabilities(&session.MediaCapabilities{DurationSeconds: seconds})
}

// A position confirmed before there was a runtime places the pause, and the
// resume after it, once there is one.
func TestPauseRecoversAPositionConfirmedBeforeTheRuntime(t *testing.T) {
	const omitted = -1
	for _, c := range []struct {
		name string
		play func(h *scrobbleHarness)
		want []sentScrobble
	}{
		{"pause, resume and pause again", func(h *scrobbleHarness) {
			h.pause("a|p", 720)
			h.setRuntime(1440)
			h.pause("a|p", omitted)
			h.pause("a|p", omitted)
			h.report("a|p", ClientPlaybackProgress, omitted)
			h.report("a|p", ClientPlaybackProgress, omitted)
			h.pause("a|p", omitted)
		}, []sentScrobble{send("start", 0), send("pause", 50), send("start", 50), send("pause", 50)}},
		{"zero is a position", func(h *scrobbleHarness) {
			h.pause("a|p", 0)
			h.setRuntime(1440)
			h.pause("a|p", omitted)
		}, []sentScrobble{send("start", 0), send("pause", 0)}},
		{"no position, no pause", func(h *scrobbleHarness) {
			h.pause("a|p", omitted)
			h.setRuntime(1440)
			h.pause("a|p", omitted)
		}, []sentScrobble{send("start", 0)}},
		{"the latest position wins, even backwards", func(h *scrobbleHarness) {
			h.pause("a|p", 1224)
			h.pause("a|p", 360)
			h.pause("a|p", omitted)
			h.setRuntime(1440)
			h.pause("a|p", omitted)
		}, []sentScrobble{send("start", 0), send("pause", 25)}},
		{"resumed before the runtime", func(h *scrobbleHarness) {
			h.pause("a|p", 720)
			h.report("a|p", ClientPlaybackProgress, omitted)
			h.setRuntime(1440)
			h.report("a|p", ClientPlaybackProgress, omitted)
			h.pause("a|p", omitted)
		}, []sentScrobble{send("start", 0), send("pause", 50)}},
		{"stopped while pending", func(h *scrobbleHarness) {
			h.pause("a|p", 720)
			h.report("a|p", ClientPlaybackStop, omitted)
			h.setRuntime(1440)
			h.pause("a|p", omitted) // trails the stop
		}, []sentScrobble{send("start", 0)}},
		{"a known percentage is not recalculated", func(h *scrobbleHarness) {
			h.setRuntime(1440)
			h.report("a|p", ClientPlaybackStart, 720)
			h.setRuntime(2880)
			h.pause("a|p", omitted)
		}, []sentScrobble{send("start", 50), send("pause", 50)}},
		{"not carried to a new play session, nor set by the old", func(h *scrobbleHarness) {
			h.pause("a|p", 720)
			h.pause("a|q", omitted)
			h.pause("a|p", 1224) // late, from the replaced session
			h.setRuntime(1440)
			h.pause("a|q", omitted)
		}, []sentScrobble{send("start", 0), send("start", 0)}},
		{"not carried past a stop", func(h *scrobbleHarness) {
			h.pause("a|p", 720)
			h.report("a|p", ClientPlaybackStop, omitted)
			h.report("a|p", ClientPlaybackStart, omitted)
			h.setRuntime(1440)
			h.pause("a|p", omitted)
		}, []sentScrobble{send("start", 0), send("start", 0)}},
		{"each device and play session has its own", func(h *scrobbleHarness) {
			h.pause("a|p", 720)
			h.pause("b|q", 360)
			h.setRuntime(1440)
			h.pause("a|p", omitted)
			h.pause("b|q", omitted)
		}, []sentScrobble{send("start", 0), send("start", 0), send("pause", 50), send("pause", 25)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newScrobbleHarness(t, harnessOpts{noRuntime: true})
			c.play(h)
			wantSends(t, h.settle(t, len(c.want)), true, c.want...)
		})
	}
}

// Nor is it shared with another title, or another stream.
func TestRecoveredPositionStaysWithItsTitleAndStream(t *testing.T) {
	t.Run("title", func(t *testing.T) {
		h := newScrobbleHarness(t, harnessOpts{noRuntime: true})
		next := h.addEpisode(t, 2)
		h.pause("a|p", 720)
		h.reportTitle(next, "a|p", ClientPlaybackProgress, -1, true)
		wantSends(t, h.settle(t, 2), true, send("start", 0), send("start", 0))
	})
	t.Run("stream", func(t *testing.T) {
		h := newScrobbleHarness(t, harnessOpts{noRuntime: true})
		scrobble.NewStore[map[string]any](h.dir, "mdblist_tokens").Set("Second", map[string]any{
			"access_token": "token2", "refresh_token": "refresh2",
			"created_at":  time.Now().Format(time.RFC3339),
			"fingerprint": scrobble.CredentialFingerprint("client-id"),
		})
		h.pause("a|p", 720)
		h.settle(t, 1)
		h.stream = &auth.Stream{Username: "Second", MDBListScrobble: true}
		h.openSession(t, "stream:Second:anime:kitsu:114:1:0")
		h.server.clientPlayback.noteServed(h.stream, h.sess)
		h.setRuntime(1440)
		h.pause("a|p", -1)
		wantSends(t, h.settle(t, 2), true, send("start", 0), send("start", 0))
	})
}

// A position confirmed before any session placed the title is kept too.
func TestPauseRecoversAPositionConfirmedBeforeTheSession(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{})
	h.reportTitle("tt0426711:1:9", "a|p", ClientPlaybackProgress, 720, true)
	sess, err := h.server.sessionManager.CreateSession("stream:Test:series:late:0", h.sess.NZB(), nil, &session.AvailReportMeta{ImdbID: "tt0426711", Season: 1, Episode: 9})
	if err != nil {
		t.Fatal(err)
	}
	sess.ContentType, sess.ContentID = "series", "tt0426711:1:9"
	sess.SetMediaCapabilities(&session.MediaCapabilities{DurationSeconds: 1440})
	h.server.clientPlayback.noteServed(h.stream, sess)
	h.reportTitle("tt0426711:1:9", "a|p", ClientPlaybackProgress, -1, true)
	wantSends(t, h.settle(t, 2), true, send("start", 0), send("pause", 50))
}

// The recovered position is the pause's and resume's alone: past the watched
// mark it still gives no stop to a playback that never had a percentage, on
// any target, however it ends. A later positioned report stops as ever.
func TestRecoveredPositionNeverReachesAStop(t *testing.T) {
	type reportFunc = func(playSession string, event ClientPlaybackEvent, position float64, paused bool)
	stop := func(report reportFunc) { report("p", ClientPlaybackStop, -1, false) }
	for _, c := range []struct {
		name   string
		resume bool
		end    func(reportFunc) // nil expires the playback
		both   []sentScrobble   // what the ending sends, to each target
	}{
		{"explicit stop", true, stop, nil},
		{"stop while paused", false, stop, nil},
		{"replacement", true, func(report reportFunc) { report("q", ClientPlaybackStart, -1, false) }, []sentScrobble{send("start", 0)}},
		{"paused idle expiry", false, nil, nil},
		{"playing idle expiry", true, nil, nil},
		{"positioned stop", true, func(report reportFunc) { report("p", ClientPlaybackStop, 1296, false) }, []sentScrobble{send("stop", 90)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _ := odinHarness(t)
			report := func(playSession string, event ClientPlaybackEvent, position float64, paused bool) {
				h.server.ReportClientPlayback(h.stream, ClientPlayback{ContentID: "tt10986410:4:3", Device: "odin", Address: "127.0.0.1", PlaySession: playSession, Event: event, PositionSeconds: position, Paused: paused})
			}
			report("p", ClientPlaybackProgress, 1296, true)
			h.setRuntime(1440)
			report("p", ClientPlaybackProgress, -1, true)
			mdblist := []sentScrobble{send("start", 0), send("pause", 90)}
			if c.resume {
				report("p", ClientPlaybackProgress, -1, false)
				mdblist = append(mdblist, send("start", 90))
			}
			if c.end != nil {
				c.end(report)
			} else {
				h.expire(t, "tt10986410:4:3", "odin")
			}
			simkl := append([]sentScrobble{send("start", 0)}, c.both...)
			mdblist = append(mdblist, c.both...)
			h.server.scrobbleSends.Wait() // every send decided has landed
			gotMDBList, gotSimkl := byTarget(h.sentSoFar())
			wantSends(t, gotMDBList, true, mdblist...)
			wantSends(t, gotSimkl, false, simkl...)
		})
	}
}

// expire runs the expiry handler for a device's playback, as its idle timer
// would, without waiting out the TTL, and checks the playback is gone.
func (h *scrobbleHarness) expire(t *testing.T, contentID, device string) {
	t.Helper()
	key, c := clientPlaybackKey(h.stream, contentID), &h.server.clientPlayback
	c.mu.Lock()
	a := c.attempts[key]["id:"+device]
	gen := 0
	if a != nil {
		gen = a.timerGen
	}
	c.mu.Unlock()
	if a == nil {
		t.Fatal("no playback to expire")
	}
	h.server.expireClientPlayback(key, "id:"+device, a, gen)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.attempts[key]["id:"+device] != nil {
		t.Fatal("the playback was not expired")
	}
}

// Nor does a replayed title inherit it from the playback that expired.
func TestRecoveredPositionIsNotCarriedPastIdleExpiry(t *testing.T) {
	h := newScrobbleHarness(t, harnessOpts{noRuntime: true})
	h.pause("a|p", 720)
	h.expire(t, "kitsu:114:1", "a")
	h.setRuntime(1440)
	h.pause("a|p", -1)
	h.server.scrobbleSends.Wait()
	wantSends(t, h.sentSoFar(), true, send("start", 0), send("start", 0))
}

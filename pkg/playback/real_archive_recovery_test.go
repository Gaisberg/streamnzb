package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/release"
	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/pool"
)

// Real archives over a scripted provider: a stored RAR5 set is built here, posted
// as an NZB whose articles a fetcher serves, and prepared through the real
// session, loader files, archive scan and stream mapping. The provider goes down
// and comes back; what must hold is that the outage leaves nothing behind and the
// recovered attempt really plays the bytes.

// ---- a minimal stored RAR5 archive ----------------------------------------------

// storedRAR is one volume holding name, stored.
func storedRAR(name string, payload []byte) []byte {
	var out []byte
	out = append(out, "Rar!\x1A\x07\x01\x00"...)
	out = append(out, rarBlock(1, 0, 0, append(rarVint(0x00), rarVint(0)...))...)
	var body []byte
	body = append(body, rarVint(0)...)
	body = append(body, rarVint(uint64(len(payload)))...)
	body = append(body, rarVint(0)...)
	body = append(body, rarVint(0)...)
	body = append(body, rarVint(0)...)
	body = append(body, rarVint(uint64(len(name)))...)
	body = append(body, name...)
	out = append(out, rarBlock(2, 0x0002, int64(len(payload)), body)...)
	out = append(out, payload...)
	out = append(out, rarBlock(5, 0, 0, rarVint(0))...)
	return out
}

// mkvPayload is a small file that opens with a Matroska (EBML) header.
func mkvPayload(n int) []byte { return mkvPayloadTag(n, 0x7e) }

// mkvPayloadTag is mkvPayload with its filler byte chosen, so two files differ.
func mkvPayloadTag(n int, tag byte) []byte {
	head := []byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x86, 0x81, 0x01, 0x42, 0xF7, 0x81, 0x01, 0x42, 0xF2, 0x81, 0x04,
		0x42, 0xF3, 0x81, 0x08, 0x42, 0x82, 0x88, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a', 0x42, 0x87, 0x81, 0x04, 0x42, 0x85, 0x81, 0x02}
	return append(head, bytes.Repeat([]byte{tag}, n-len(head))...)
}

// archiveFetcher serves the posted articles of the files it was given, or fails
// each of them with the current outage.
type archiveFetcher struct {
	parts  map[string][]byte // message id -> article body
	outage atomic.Pointer[error]
	// downIDs, when set, fails exactly these articles.
	downMu  sync.Mutex
	downIDs map[string]bool
	// downPrefix, when set, fails only the articles whose id starts with it.
	downPrefix atomic.Pointer[string]
	downErr    error
	reads      atomic.Int64
	// stats counts STATs; statFn, when set, answers them.
	stats  atomic.Int64
	statFn atomic.Pointer[func(id string) (bool, error)]
}

func (f *archiveFetcher) FetchSegment(_ context.Context, seg *nzb.Segment, _ []string) (pool.SegmentData, error) {
	f.reads.Add(1)
	if p := f.outage.Load(); p != nil {
		return pool.SegmentData{}, *p
	}
	f.downMu.Lock()
	downByID := f.downIDs[seg.ID]
	f.downMu.Unlock()
	if downByID {
		return pool.SegmentData{}, f.downErr
	}
	if p := f.downPrefix.Load(); p != nil && strings.HasPrefix(seg.ID, *p) {
		return pool.SegmentData{}, f.downErr
	}
	body, ok := f.parts[seg.ID]
	if !ok {
		return pool.SegmentData{}, fmt.Errorf("no such article %s", seg.ID)
	}
	return pool.SegmentData{Body: body, ProviderHost: "news.example"}, nil
}

func (f *archiveFetcher) StatSegment(_ context.Context, id string, _ []string) (bool, error) {
	f.stats.Add(1)
	if fn := f.statFn.Load(); fn != nil {
		return (*fn)(id)
	}
	return true, nil
}
func (f *archiveFetcher) StatConcurrency() int { return 2 }

func (f *archiveFetcher) setDownIDs(ids ...string) {
	f.downMu.Lock()
	defer f.downMu.Unlock()
	if len(ids) == 0 {
		f.downIDs = nil
		return
	}
	f.downIDs = map[string]bool{}
	for _, id := range ids {
		f.downIDs[id] = true
	}
}

func (f *archiveFetcher) setOutage(err error) {
	if err == nil {
		f.outage.Store(nil)
		return
	}
	f.outage.Store(&err)
}

// postFile splits data into articles of size, registers them with the fetcher and
// returns the NZB <file> element that posts them.
func (f *archiveFetcher) postFile(subject string, data []byte, size int) string {
	if f.parts == nil {
		f.parts = map[string][]byte{}
	}
	var segs strings.Builder
	n := 0
	for off := 0; off < len(data); off += size {
		end := off + size
		if end > len(data) {
			end = len(data)
		}
		n++
		id := fmt.Sprintf("%s-%d@x", strings.ReplaceAll(subject, ".", "_"), n)
		f.parts[id] = data[off:end]
		fmt.Fprintf(&segs, `<segment bytes="%d" number="%d">%s</segment>`, end-off, n, id)
	}
	return fmt.Sprintf(`<file poster="p@x" date="1700000000" subject="&quot;%s&quot; yEnc (1/%d)"><groups><group>alt.test</group></groups><segments>%s</segments></file>`, subject, n, segs.String())
}

func archiveSession(t *testing.T, id string, fetcher *archiveFetcher, ids *session.AvailReportMeta, files ...string) (*Service, *session.Session) {
	t.Helper()
	mgr := session.NewManager(nil, time.Minute)
	t.Cleanup(mgr.Shutdown)
	doc := `<?xml version="1.0" encoding="UTF-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">` + strings.Join(files, "") + `</nzb>`
	parsed, err := nzb.Parse(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("parsing the test NZB: %v", err)
	}
	sess, err := mgr.CreateSessionWithFetcher(id, parsed, &release.Release{Title: "Movie", DetailsURL: "https://idx.invalid/" + id}, ids, fetcher, nil)
	if err != nil {
		t.Fatalf("creating the session: %v", err)
	}
	return &Service{Sessions: mgr, StartupTimeout: func() time.Duration { return 10 * time.Second }}, sess
}

func readAll(t *testing.T, stream io.ReadSeekCloser) []byte {
	t.Helper()
	defer stream.Close()
	got, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("reading the prepared stream: %v", err)
	}
	return got
}

// B. A real RAR set: the provider is down, so the scan cannot read it; nothing is
// cached, and once the provider is back the same session maps the archive and
// plays the file's bytes.
func TestRealRARScanRecoversAfterAProviderOutage(t *testing.T) {
	payload := mkvPayload(48 << 10)
	rar := storedRAR("Movie.mkv", payload)
	fetcher := &archiveFetcher{}
	svc, sess := archiveSession(t, "real-rar", fetcher, nil, fetcher.postFile("Movie.rar", rar, 16<<10))

	fetcher.setOutage(fmt.Errorf("read tcp: i/o timeout"))
	_, _, _, err := svc.OpenSource(context.Background(), sess)
	if !errors.Is(err, unpack.ErrSegmentInconclusive) {
		t.Fatalf("an outage must be an inconclusive retrieval, got %v", err)
	}
	if bp := sess.Blueprint(); bp != nil {
		t.Fatalf("the outage left %T cached on the session", bp)
	}
	down := fetcher.reads.Load()
	if down == 0 {
		t.Fatal("the archive was never read")
	}

	fetcher.setOutage(nil)
	stream, name, size, err := svc.OpenSource(context.Background(), sess)
	if err != nil {
		t.Fatalf("the recovered provider must play: %v", err)
	}
	if fetcher.reads.Load() <= down {
		t.Fatal("recovery did not read from the provider again")
	}
	if name != "Movie.mkv" || size != int64(len(payload)) {
		t.Fatalf("opened %q (%d bytes), want Movie.mkv (%d)", name, size, len(payload))
	}
	if got := readAll(t, stream); !bytes.Equal(got, payload) {
		t.Fatalf("the recovered stream does not carry the file's bytes (%d of %d)", len(got), len(payload))
	}
	if bp := sess.Blueprint(); bp == nil || bp.Kind() == "failed" {
		t.Fatalf("a successful mapping must be cached as a usable plan, got %v", bp)
	}
}

// A. An unreadable RAR set beside a readable file that is the wrong episode. The
// wrong-episode finding is about a file that was read; the RAR could not be, and
// may hold the right one. So the preparation is a failure to look: typed, not
// cached, and a recovered provider is read afresh.
func TestUnreadableRARBesideAReadableWrongEpisodeIsNotCached(t *testing.T) {
	payload := mkvPayload(48 << 10)
	rar := storedRAR("Show.S01E02.mkv", payload)
	fetcher := &archiveFetcher{}
	other := mkvPayload(64 << 20 >> 8) // a readable direct file, named for another episode
	svc, sess := archiveSession(t, "wrong-episode", fetcher,
		&session.AvailReportMeta{Season: 1, Episode: 2},
		fetcher.postFile("Release.rar", rar, 16<<10),
		fetcher.postFile("Show.S01E01.mkv", other, 64<<10))

	// Only the RAR's articles are down; the other file reads fine.
	prefix := "Release_rar"
	fetcher.downErr = fmt.Errorf("read tcp: i/o timeout")
	fetcher.downPrefix.Store(&prefix)

	_, _, _, err := svc.OpenSource(context.Background(), sess)
	if err == nil {
		t.Fatal("a release whose archive cannot be read opened")
	}
	if !errors.Is(err, unpack.ErrSegmentInconclusive) {
		t.Fatalf("the temporary retrieval cause was masked: %v", err)
	}
	if errors.Is(err, unpack.ErrEpisodeTargetNotFound) && !errors.Is(err, unpack.ErrSegmentInconclusive) {
		t.Fatalf("a generic wrong-episode result replaced the retrieval failure: %v", err)
	}
	if bp := sess.Blueprint(); bp != nil {
		t.Fatalf("the unresolved scan was cached as %T", bp)
	}
	down := fetcher.reads.Load()

	fetcher.downPrefix.Store(nil) // the provider recovers
	stream, name, _, err := svc.OpenSource(context.Background(), sess)
	if err != nil {
		t.Fatalf("after recovery the right episode must play: %v", err)
	}
	if fetcher.reads.Load() <= down {
		t.Fatal("recovery did not read from the provider again")
	}
	if name != "Show.S01E02.mkv" {
		t.Fatalf("opened %q, want the requested episode", name)
	}
	if got := readAll(t, stream); !bytes.Equal(got, payload) {
		t.Fatalf("the recovered stream does not carry the episode's bytes (%d of %d)", len(got), len(payload))
	}
}

// ---- an unreadable volume beside a readable wrong-episode volume -------------------

var twoEpisodes = &session.AvailReportMeta{Season: 1, Episode: 2}

// requireEpisodeBytes opens the session's source and checks it is exactly want.
func requireEpisodeBytes(t *testing.T, svc *Service, sess *session.Session, wantName string, want []byte) {
	t.Helper()
	stream, name, size, err := svc.OpenSource(context.Background(), sess)
	if err != nil {
		t.Fatalf("the requested episode must play: %v", err)
	}
	if name != wantName || size != int64(len(want)) {
		stream.Close()
		t.Fatalf("opened %q (%d bytes), want %q (%d)", name, size, wantName, len(want))
	}
	if got := readAll(t, stream); !bytes.Equal(got, want) {
		t.Fatalf("the stream does not carry the episode's bytes (%d of %d)", len(got), len(want))
	}
}

// A holds S01E01 and reads fine; B holds the requested S01E02 and times out. A
// readable wrong-episode volume proves nothing about the one that could not be
// read: the first preparation is a failure to look, nothing is cached, and once B
// recovers a fresh read finds the episode and plays its exact bytes.
func TestUnreadableVolumeHoldingTheRequestedEpisodeIsNotAMissingEpisode(t *testing.T) {
	e1, e2 := mkvPayloadTag(48<<10, 0x11), mkvPayloadTag(48<<10, 0x22)
	fetcher := &archiveFetcher{}
	svc, sess := archiveSession(t, "two-vols", fetcher, twoEpisodes,
		fetcher.postFile("A.rar", storedRAR("Show.S01E01.mkv", e1), 16<<10),
		fetcher.postFile("B.part01.rar", storedRAR("Show.S01E02.mkv", e2), 16<<10))
	prefix := "B_part01_rar"
	fetcher.downErr = fmt.Errorf("read tcp: i/o timeout")
	fetcher.downPrefix.Store(&prefix)

	_, _, _, err := svc.OpenSource(context.Background(), sess)
	if err == nil {
		t.Fatal("an episode in an unreadable volume was found")
	}
	if !errors.Is(err, unpack.ErrSegmentInconclusive) || !unpack.IsUnsettledRetrieval(err) {
		t.Fatalf("the typed temporary cause was erased by the wrong-episode result: %v", err)
	}
	if bp := sess.Blueprint(); bp != nil {
		t.Fatalf("a failed plan was cached for a temporary outcome: %T", bp)
	}
	down := fetcher.reads.Load()

	fetcher.downPrefix.Store(nil) // B recovers
	requireEpisodeBytes(t, svc, sess, "Show.S01E02.mkv", e2)
	if fetcher.reads.Load() <= down {
		t.Fatal("the recovered preparation did not read from the provider again")
	}
}

// Controls: the requested episode in the readable volume wins even while the other
// volume is unreadable; and when every volume was read and the episode is simply
// not there, the finding is conclusive and cached as it always was.
func TestRequestedEpisodeInTheReadableVolumeWinsAndAnAbsentEpisodeStaysConclusive(t *testing.T) {
	t.Run("readable volume holds the episode", func(t *testing.T) {
		e1, e2 := mkvPayloadTag(48<<10, 0x11), mkvPayloadTag(48<<10, 0x22)
		fetcher := &archiveFetcher{}
		svc, sess := archiveSession(t, "ctl-win", fetcher, twoEpisodes,
			fetcher.postFile("A.rar", storedRAR("Show.S01E02.mkv", e2), 16<<10),
			fetcher.postFile("B.part01.rar", storedRAR("Show.S01E01.mkv", e1), 16<<10))
		prefix := "B_part01_rar"
		fetcher.downErr = fmt.Errorf("read tcp: i/o timeout")
		fetcher.downPrefix.Store(&prefix)
		requireEpisodeBytes(t, svc, sess, "Show.S01E02.mkv", e2)
	})
	t.Run("every volume read, episode absent", func(t *testing.T) {
		e1, e3 := mkvPayloadTag(48<<10, 0x11), mkvPayloadTag(48<<10, 0x33)
		fetcher := &archiveFetcher{}
		svc, sess := archiveSession(t, "ctl-absent", fetcher, twoEpisodes,
			fetcher.postFile("A.rar", storedRAR("Show.S01E01.mkv", e1), 16<<10),
			fetcher.postFile("B.part01.rar", storedRAR("Show.S01E03.mkv", e3), 16<<10))
		_, _, _, err := svc.OpenSource(context.Background(), sess)
		if !errors.Is(err, unpack.ErrEpisodeTargetNotFound) || unpack.IsUnsettledRetrieval(err) {
			t.Fatalf("a fully inspected set without the episode is a confirmed finding: %v", err)
		}
		if _, ok := sess.Blueprint().(*unpack.FailedBlueprint); !ok {
			t.Fatalf("the confirmed finding must stay cached, got %T", sess.Blueprint())
		}
	})
}

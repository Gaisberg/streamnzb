package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"streamnzb/pkg/core/logger"
	"streamnzb/pkg/core/persistence"
	"streamnzb/pkg/indexer"
	"streamnzb/pkg/media/ebml"
	"streamnzb/pkg/media/fileutil"
	"streamnzb/pkg/media/loader"
	"streamnzb/pkg/media/nzb"
	"streamnzb/pkg/media/seek"
	"streamnzb/pkg/media/unpack"
	"streamnzb/pkg/release"
	searchparser "streamnzb/pkg/search/parser"
	"streamnzb/pkg/usenet/pool"
)

type PlaybackStreamSpec struct {
	Key  string
	Name string
	Size int64
}

type PlaybackStreamSnapshot struct {
	Spec           PlaybackStreamSpec
	StartupInfo    seek.StreamStartInfo
	HasStartupInfo bool
}

type playbackStreamState struct {
	spec           PlaybackStreamSpec
	stream         io.ReadSeekCloser
	opening        bool
	inUse          bool
	startupInfo    seek.StreamStartInfo
	hasStartupInfo bool
	cond           *sync.Cond
}

type playbackLease struct {
	session *Session
	state   *playbackStreamState
	closed  bool
}

type Session struct {
	ID         string
	StreamName string

	// nzbData, files, file, blueprint, rel and clients are mutated under mu by
	// the lazy NZB download and by close/teardown; read them only through the
	// locked accessors (NZB, Files, File, Blueprint, Release) and snapshot into
	// a local before dereferencing — never re-fetch after a nil check.
	nzbData *nzb.NZB
	files   []*loader.File
	file    *loader.File

	blueprint           unpack.Blueprint
	CreatedAt           time.Time
	LastAccess          time.Time
	ActivePlays         int32
	PlaybackValidatedAt time.Time // when probe/prepare proved the file is playable; separate from playback end bookkeeping
	PlaybackStartedAt   time.Time // when ActivePlays went from 0 to >0; used to evict stuck sessions
	PlaybackEndedAt     time.Time // when ActivePlays went to 0; used to evict session soon after stream stops
	playbackStarting    int       // number of in-flight playback startups; prevents background refresh from replacing the session mid-startup
	clients             map[string]time.Time
	// servingClients counts each client's open serves. A client with one open
	// is active however long ago it last pulled bytes: a player whose buffer
	// is full stops reading, and the stalled write is still its playback.
	servingClients map[string]int32
	mu             sync.Mutex

	// copyRetired is set by RetireSlotCopy and SettleFailedStartup when the
	// session's copy failed and the slot moved on, always under m.mu and
	// before the session is closed — RetireSlotCopy right after removing it
	// from the slot, SettleFailedStartup just before. A later report about it
	// is then known to be stale, and a request preparing or priming it carries
	// on rather than aborting (CopyRetired).
	copyRetired atomic.Bool

	ctx    context.Context
	cancel context.CancelFunc

	rel      *release.Release
	NZBBytes []byte

	ContentIDs *AvailReportMeta

	// ContentType and ContentID are the request context (e.g. "movie"/"series" and "tt123" or "tmdb:123:1:2") for NZB attempt history.
	ContentType          string
	ContentID            string
	ContentTitle         string
	selectedPlaybackFile string

	downloadURL string
	indexer     indexer.Indexer

	nzbDownloadInFlight bool
	nzbDownloadDone     chan struct{}
	nzbDownloadErr      error

	segmentFetcher loader.SegmentFetcher
	providerHosts  []string
	// estimator caches measured decoded article sizes for this release only.
	// A yEnc article's decoded length is not in the NZB, so the map costs one
	// probe per size class per volume; caching it across a release's volumes
	// is the whole point. Sharing one estimator process-wide was not: it is
	// keyed on the NZB-declared article size alone, so an unrelated poster
	// whose articles happen to declare a similar size inherited a decoded
	// length it never measured, and every read against the resulting map was
	// refused by verifyMappedSegmentLength. Set once — at construction, or
	// lazily under mu for a Session built without one — and never replaced.
	estimator          *loader.SegmentSizeEstimator
	attemptedProviders map[string]struct{}
	usedProviders      map[string]struct{}
	servedProviders    map[string]struct{}
	serveTrackingDepth int
	// servingSince is when serveTrackingDepth last went from 0 to 1, and
	// servedFor the wall time of every finished span with it above 0. See
	// ServedDuration.
	servingSince time.Time
	servedFor    time.Duration

	bytesRead atomic.Int64 // bytes read during playback; used for AvailNZB good-report threshold
	// playBytesBase is bytesRead when the current play began: a play counts
	// as an active stream once it has read activeStreamMinBytes past it.
	// Guarded by mu.
	playBytesBase int64
	playback      *playbackStreamState

	// Watched-progress bookkeeping for the layers above (scrobbling):
	// the highest byte offset a real (non-probe) serve delivered, the size of
	// the file it indexes into, and the last progress percentage reported
	// externally (stored in hundredths so it fits an atomic).
	servedHighWater   atomic.Int64
	servedTotal       atomic.Int64
	reportedProgressH atomic.Int64

	mediaCaps *MediaCapabilities // codec/profile/HDR metadata captured during probing

	// holeFill holds the container repair for each zero-filled hole of the
	// file being played, shared by every concurrent range request so
	// overlapping ranges over one hole serve the same bytes. Guarded by mu;
	// dropped with the playback stream, because a different stream is a
	// different set of offsets.
	holeFill *ebml.PatchCache

	libraryBlueprintJSON string // serialized archive blueprint from the library, rehydrated onto Blueprint once loader files exist

	// Per-session bookkeeping for the layers above; see bookkeeping.go. All
	// three are guarded by mu.
	once          map[OnceKey]struct{}
	counts        map[OnceKey]int
	deferredToken int64

	// attemptRowMu serializes the creation of attemptRow; held across a DB
	// insert, so it is not mu. See AttemptRow.
	attemptRowMu  sync.Mutex
	attemptRow    int64
	attemptRowGen int64

	// reportMu makes a report's claim and its queueing one step, held across
	// whatever builds the report, so it is not mu. See LockReports.
	reportMu sync.Mutex
}

// MediaCapabilities holds client-relevant properties of the selected playback
// file, captured by ffprobe during (pre-)probing. It lets the addon distinguish
// "this release is broken" from "this client cannot decode this codec."
//
// The type itself lives in pkg/release so that search ranking can read the same
// values back off library items; this alias keeps playback code reading as it
// always has.
type MediaCapabilities = release.MediaCaps

// Done returns a channel that is closed when the session is closed (e.g. user closed from dashboard).
// Use with request context so playback aborts when either the client disconnects or the session is closed.
func (s *Session) Done() <-chan struct{} {
	// A session only gets a context from the manager that created it. One built
	// directly — as tests do — has none, and a nil channel is the right answer
	// there: it blocks forever, which is what "never closed" means in a select.
	// Context() already guards the same way.
	if s == nil || s.ctx == nil {
		return nil
	}
	return s.ctx.Done()
}

// CopyRetired reports whether the session left its slot because its copy was
// retired (RetireSlotCopy, SettleFailedStartup), set before the session is
// closed — as opposed to closed for another reason, such as the dashboard or
// shutdown.
func (s *Session) CopyRetired() bool {
	return s != nil && s.copyRetired.Load()
}

func (s *Session) Context() context.Context {
	if s == nil || s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}

func (s *Session) IsWarm() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nzbData != nil
}

// ReportMeta returns the content ids the session was opened with, nil once
// it has closed. Read through here by anything that can outlive the serve —
// a timer, a client's report — since Close clears them.
func (s *Session) ReportMeta() *AvailReportMeta {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ContentIDs
}

// NZB returns the parsed NZB, or nil before the lazy download completes or
// after teardown. Snapshot into a local before dereferencing.
func (s *Session) NZB() *nzb.NZB {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nzbData
}

// Files returns the loader files backing this session (nil after teardown).
func (s *Session) Files() []*loader.File {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.files
}

// File returns the single pre-selected loader file, if any.
func (s *Session) File() *loader.File {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.file
}

// Blueprint returns the cached archive blueprint (nil when not yet scanned or
// after teardown).
func (s *Session) Blueprint() unpack.Blueprint {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blueprint
}

// Release returns the release this session was created from (nil after
// teardown). Snapshot into a local before dereferencing.
func (s *Session) Release() *release.Release {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rel
}

func (s *Session) IsNZBDownloadInFlight() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nzbDownloadInFlight
}

func (s *Session) ReleaseURL() string {
	s.mu.Lock()
	rel, downloadURL := s.rel, s.downloadURL
	s.mu.Unlock()
	if rel != nil && rel.DetailsURL != "" {
		return rel.DetailsURL
	}
	return downloadURL
}

func (s *Session) ReportSize() int64 {
	s.mu.Lock()
	nzbData, rel := s.nzbData, s.rel
	s.mu.Unlock()
	if nzbData != nil {
		return nzbData.TotalSize()
	}
	if rel != nil {
		return rel.Size
	}
	return 0
}

func (s *Session) ReportReleaseName() string {
	if rel := s.Release(); rel != nil {
		return rel.Title
	}
	return ""
}

func (s *Session) ReleaseIndexer() string {
	if rel := s.Release(); rel != nil {
		return rel.Indexer
	}
	return ""
}

func (s *Session) ProviderHosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.providerHosts...)
}

// sortedHostSet renders a provider-host set as a sorted slice. Callers must
// already hold s.mu.
func sortedHostSet(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	hosts := make([]string, 0, len(set))
	for host := range set {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	return hosts
}

// addHostsLocked inserts the non-empty hosts into *set, creating it on first
// use. Callers must already hold s.mu.
func addHostsLocked(set *map[string]struct{}, hosts ...string) {
	for _, host := range hosts {
		host = strings.TrimSpace(host)
		if host == "" {
			continue
		}
		if *set == nil {
			*set = make(map[string]struct{})
		}
		(*set)[host] = struct{}{}
	}
}

func (s *Session) UsedProviderHosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sortedHostSet(s.usedProviders)
}

func (s *Session) AttemptedProviderHosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sortedHostSet(s.attemptedProviders)
}

func (s *Session) ServedProviderHosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return sortedHostSet(s.servedProviders)
}

func (s *Session) RecordAttemptedProviderHost(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	addHostsLocked(&s.attemptedProviders, host)
}

func (s *Session) RecordAttemptedProviderHosts(hosts []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	addHostsLocked(&s.attemptedProviders, hosts...)
}

func (s *Session) RecordConfiguredProviderHostsAttempted() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	addHostsLocked(&s.attemptedProviders, s.providerHosts...)
}

// RecordUsedProviderHost marks a host as used, which also implies attempted.
func (s *Session) RecordUsedProviderHost(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	addHostsLocked(&s.attemptedProviders, host)
	addHostsLocked(&s.usedProviders, host)
}

func (s *Session) RecordServedProviderHost(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	addHostsLocked(&s.servedProviders, host)
}

// BeginServeProviderTracking marks a serve as delivering media: called once
// the range is primed, so startup time is not counted as served.
func (s *Session) BeginServeProviderTracking() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.serveTrackingDepth == 0 {
		s.servingSince = time.Now()
	}
	s.serveTrackingDepth++
}

func (s *Session) EndServeProviderTracking() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.serveTrackingDepth == 0 {
		return
	}
	s.serveTrackingDepth--
	if s.serveTrackingDepth == 0 && !s.servingSince.IsZero() {
		s.servedFor += time.Since(s.servingSince)
		s.servingSince = time.Time{}
	}
}

// ServedDuration is how long the session has been serving media in total:
// the wall time during which at least one serve was between
// BeginServeProviderTracking and EndServeProviderTracking, summed over every
// span so far. Concurrent serves count once, so a player that splits playback
// over several parallel or back-to-back range requests — none of which lasts
// long on its own — still accrues the time it played.
func (s *Session) ServedDuration() time.Duration {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.servedFor
	if s.serveTrackingDepth > 0 && !s.servingSince.IsZero() {
		d += time.Since(s.servingSince)
	}
	return d
}

func (s *Session) IsServeProviderTrackingEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.serveTrackingDepth > 0
}

type sessionTrackingFetcher struct {
	session *Session
	base    loader.SegmentFetcher
}

func (f *sessionTrackingFetcher) record(data pool.SegmentData) {
	if f == nil || f.session == nil {
		return
	}
	f.session.RecordUsedProviderHost(data.ProviderHost)
	if f.session.IsServeProviderTrackingEnabled() {
		f.session.RecordServedProviderHost(data.ProviderHost)
	}
}

func (f *sessionTrackingFetcher) FetchSegment(ctx context.Context, segment *nzb.Segment, groups []string) (pool.SegmentData, error) {
	if f == nil || f.base == nil {
		return pool.SegmentData{}, fmt.Errorf("segment fetcher unavailable")
	}
	data, err := f.base.FetchSegment(ctx, segment, groups)
	if err == nil {
		f.record(data)
	} else {
		f.session.RecordAttemptedProviderHosts(pool.AttemptedProviderHosts(err))
	}
	return data, err
}

func (f *sessionTrackingFetcher) FetchSegmentFirst(ctx context.Context, segment *nzb.Segment, groups []string) (pool.SegmentData, error) {
	if f == nil || f.base == nil {
		return pool.SegmentData{}, fmt.Errorf("segment fetcher unavailable")
	}
	first, ok := f.base.(loader.SegmentFirstFetcher)
	if !ok {
		return f.FetchSegment(ctx, segment, groups)
	}
	data, err := first.FetchSegmentFirst(ctx, segment, groups)
	if err == nil {
		f.record(data)
	} else {
		f.session.RecordAttemptedProviderHosts(pool.AttemptedProviderHosts(err))
	}
	return data, err
}

// PipelineDepth, FetchSegmentsPipelined and FetchConcurrency forward the
// optional read-ahead batching capability. They live on the base wrapper rather
// than in a fourth wrapper type: the loader reads a zero depth as "no
// pipelining", so a base fetcher without the capability degrades to the
// one-segment-per-connection path without any composition change here.
func (f *sessionTrackingFetcher) batcher() loader.SegmentBatchFetcher {
	if f == nil || f.base == nil {
		return nil
	}
	batcher, _ := f.base.(loader.SegmentBatchFetcher)
	return batcher
}

func (f *sessionTrackingFetcher) PipelineDepth() int {
	batcher := f.batcher()
	if batcher == nil {
		return 0
	}
	return batcher.PipelineDepth()
}

func (f *sessionTrackingFetcher) FetchSegmentsPipelined(ctx context.Context, segments []*nzb.Segment, groups []string) []pool.PipelinedResult {
	return f.FetchSegmentsPipelinedIncremental(ctx, segments, groups, nil)
}

func (f *sessionTrackingFetcher) FetchSegmentsPipelinedIncremental(ctx context.Context, segments []*nzb.Segment, groups []string, publish func(int, pool.SegmentData)) []pool.PipelinedResult {
	batcher := f.batcher()
	if batcher == nil {
		return make([]pool.PipelinedResult, len(segments))
	}
	delivered := make([]bool, len(segments))
	deliver := func(i int, data pool.SegmentData) {
		if i < 0 || i >= len(delivered) || delivered[i] {
			return
		}
		delivered[i] = true
		f.record(data)
		if publish != nil {
			publish(i, data)
		}
	}
	var results []pool.PipelinedResult
	if incremental, ok := batcher.(loader.IncrementalSegmentBatchFetcher); ok {
		results = incremental.FetchSegmentsPipelinedIncremental(ctx, segments, groups, deliver)
	} else {
		results = batcher.FetchSegmentsPipelined(ctx, segments, groups)
	}
	for i := range results {
		if results[i].OK {
			deliver(i, results[i].Data)
		}
	}
	return results
}

func (f *sessionTrackingFetcher) FetchConcurrency() int {
	if f == nil || f.base == nil {
		return 0
	}
	hinter, ok := f.base.(loader.FetchConcurrencyHinter)
	if !ok {
		return 0
	}
	return hinter.FetchConcurrency()
}

// StatConcurrency forwards the pool's STAT budget; without it every census
// through a session ran at the loader's default of four.
func (f *sessionTrackingFetcher) StatConcurrency() int {
	if f == nil || f.base == nil {
		return 0
	}
	hinter, ok := f.base.(loader.StatConcurrencyHinter)
	if !ok {
		return 0
	}
	return hinter.StatConcurrency()
}

type sessionTrackingFetcherWithStat struct {
	*sessionTrackingFetcher
	statter loader.SegmentStatter
}

func (f *sessionTrackingFetcherWithStat) StatSegment(ctx context.Context, messageID string, groups []string) (bool, error) {
	if f == nil || f.statter == nil {
		return false, fmt.Errorf("segment statter unavailable")
	}
	exists, err := f.statter.StatSegment(ctx, messageID, groups)
	if err != nil {
		f.session.RecordAttemptedProviderHosts(pool.AttemptedProviderHosts(err))
		return exists, err
	}
	if !exists && f.session != nil {
		f.session.RecordConfiguredProviderHostsAttempted()
	}
	return exists, nil
}

func attachProviderTracking(session *Session, fetcher loader.SegmentFetcher) loader.SegmentFetcher {
	if session == nil || fetcher == nil {
		return fetcher
	}
	wrapped := &sessionTrackingFetcher{session: session, base: fetcher}
	if statter, ok := fetcher.(loader.SegmentStatter); ok {
		return &sessionTrackingFetcherWithStat{sessionTrackingFetcher: wrapped, statter: statter}
	}
	return wrapped
}

// BytesRead returns the number of bytes read from this session during playback.
func (s *Session) BytesRead() int64 {
	return s.bytesRead.Load()
}

// AddBytesRead adds n to the session's bytes-read counter (called from stream read path).
func (s *Session) AddBytesRead(n int64) {
	if s != nil && n > 0 {
		s.bytesRead.Add(n)
	}
}

// ServeWindow describes one finished playback serve to the watched-progress
// bookkeeping below.
type ServeWindow struct {
	// StartOffset is the first byte the client asked for, which is where its
	// player resumed playing from. 0 when the request carried no usable range.
	StartOffset int64
	// MaxOffset is the furthest byte the serve delivered, which is where the
	// client's buffer reached — not necessarily where it played to.
	MaxOffset int64
	// TotalSize is the size of the file both offsets index into.
	TotalSize int64
	// Elapsed is how long the serve stayed open.
	Elapsed time.Duration
}

// maxPlaybackBytesPerSecond bounds how fast content can plausibly be played
// when its runtime is unknown. Nothing streamed here is a 100 Mbit/s video, so
// a serve open for t seconds cannot have played more than this many bytes.
const maxPlaybackBytesPerSecond = 100_000_000 / 8

// playbackRateSlack is the headroom the byte-per-second bound gets for
// variable bitrate: a high-bitrate stretch advances through the file faster
// than the title's average rate, and crediting only the average would leave
// the resume position drifting behind where the player actually is.
const playbackRateSlack = 1.25

// creditedServeOffset is the furthest byte position a serve proves playback
// reached. What the serve actually proves is that the player resumed at the
// range start and then held the request open for so long, so the position is
// the range start plus what could have been played in that time — never past
// the bytes the serve delivered. durationSec is the title's runtime, 0 when
// unknown, in which case the ceiling above stands in for its bitrate.
func creditedServeOffset(w ServeWindow, durationSec float64) int64 {
	bytesPerSecond := float64(maxPlaybackBytesPerSecond)
	if durationSec > 0 {
		if rate := float64(w.TotalSize) / durationSec; rate < bytesPerSecond {
			bytesPerSecond = rate
		}
	}
	credited := float64(w.StartOffset)
	if w.Elapsed > 0 {
		credited += w.Elapsed.Seconds() * bytesPerSecond * playbackRateSlack
	}
	if credited >= float64(w.MaxOffset) {
		return w.MaxOffset
	}
	if credited < 0 {
		return 0
	}
	return int64(credited)
}

// NoteServedWindow folds one finished serve into the watched high-water mark.
//
// The mark is a playback position, which is not the same thing as the furthest
// byte delivered: a player handed an open-ended range fills its buffer as fast
// as the connection allows, so a few milliseconds of transfer can reach the end
// of the file without a frame having been watched. The serve is therefore
// credited only as far as its elapsed time could have carried playback from its
// range start (see creditedServeOffset).
//
// Callers only report real playback serves — probe-like requests (players
// sampling the file tail for the moov atom) would otherwise read as "watched to
// the end".
func (s *Session) NoteServedWindow(w ServeWindow) {
	if s == nil || w.MaxOffset <= 0 || w.TotalSize <= 0 {
		return
	}
	s.servedTotal.Store(w.TotalSize)
	credited := creditedServeOffset(w, s.MediaDurationSeconds())
	if credited <= 0 {
		return
	}
	for {
		current := s.servedHighWater.Load()
		if credited <= current || s.servedHighWater.CompareAndSwap(current, credited) {
			return
		}
	}
}

// MediaDurationSeconds reports the runtime of the file being played: the
// ffprobe measurement when the release was probed, the duration the container
// header declared otherwise, and 0 when neither saw one.
func (s *Session) MediaDurationSeconds() float64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	caps := s.mediaCaps
	var startupInfo seek.StreamStartInfo
	if s.playback != nil {
		startupInfo = s.playback.startupInfo
	}
	s.mu.Unlock()

	if caps != nil && caps.DurationSeconds > 0 {
		return caps.DurationSeconds
	}
	if startupInfo.DurationKnown && startupInfo.DurationSec > 0 {
		return startupInfo.DurationSec
	}
	return 0
}

// ServedProgressPercent reports the watched high-water mark as 0–100, or 0
// while no real serve has been recorded.
func (s *Session) ServedProgressPercent() float64 {
	if s == nil {
		return 0
	}
	total := s.servedTotal.Load()
	high := s.servedHighWater.Load()
	if total <= 0 || high <= 0 {
		return 0
	}
	pct := float64(high) / float64(total) * 100
	if pct > 100 {
		pct = 100
	}
	return pct
}

// LastReportedProgress returns the progress percentage the layers above last
// reported externally for this session, 0 when none yet.
func (s *Session) LastReportedProgress() float64 {
	if s == nil {
		return 0
	}
	return float64(s.reportedProgressH.Load()) / 100
}

// SetLastReportedProgress records pct as reported.
func (s *Session) SetLastReportedProgress(pct float64) {
	if s == nil {
		return
	}
	s.reportedProgressH.Store(int64(pct * 100))
}

// CurrentActivePlays reports how many playback serves are currently open on
// this session.
func (s *Session) CurrentActivePlays() int32 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ActivePlays
}

// IsActivelyServing returns true if at least one goroutine is currently serving this session
// (i.e. http.ServeContent is running). Used by tryPlaySlot to avoid killing an active stream
// when a concurrent background request (e.g. Stremio's /next/ poll) re-enters the play handler.
func (s *Session) IsActivelyServing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ActivePlays > 0
}

// heldLocked reports whether a request is serving s or starting on it. s.mu
// must be held.
func (s *Session) heldLocked() bool {
	return s.ActivePlays > 0 || s.playbackStarting > 0
}

// HasPreviouslyServed returns true if this session has already validated its playback source.
// This is intentionally separate from PlaybackEndedAt: probe requests should still establish
// that the file is playable, but they should not be conflated with meaningful playback ending.
// Used by tryPlaySlot to skip IsFailed() for sessions that proved their file was good but whose
// ActivePlays is momentarily 0 between the client cancelling an initial probe and sending a
// follow-up range request.
// HasPreviouslyServed reports whether playback was ever validated for this
// session. It is the same condition as IsPlaybackValidated, named for the
// serve-path callers that ask "has this already worked once?".
func (s *Session) HasPreviouslyServed() bool {
	return s.IsPlaybackValidated()
}

func (s *Session) IsPlaybackValidated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.PlaybackValidatedAt.IsZero()
}

// MaxPlaybackDuration is the maximum time a session can stay in "active playback"
// before being evicted even if EndPlayback was never called (e.g. stuck connection).
const MaxPlaybackDuration = 6 * time.Hour

// FailoverOrderTTL is how long stream failover order entries are kept before expiry in cleanup().
const FailoverOrderTTL = 24 * time.Hour

// PostPlaybackEvictTTL is how long a session stays in memory after playback ends (ActivePlays=0)
// before being evicted. Long enough that pause/resume does not require a new stream from the catalog.
const PostPlaybackEvictTTL = 15 * time.Minute

// clientStaleTTL is how long a client is still counted after it was last
// seen, unless it has a serve open (see pruneStaleClients).
const clientStaleTTL = 60 * time.Second

// activeStreamMinBytes is how much a play must read before it counts as an
// active stream. Opening a file is not watching it: a media scanner or a
// probe opens, reads a header or nothing at all, and goes.
const activeStreamMinBytes = 8 << 20

// deferredSessionReplaceGrace is a short protection window after a session was last touched.
// It avoids replacing a slot that was just handed to playback while startup bookkeeping is still catching up.
const deferredSessionReplaceGrace = 5 * time.Second

type failoverOrderEntry struct {
	order     []string
	expiresAt time.Time
}

type Manager struct {
	sessions                 map[string]*Session
	usenetPool               *pool.Pool
	ttl                      time.Duration
	postPlaybackEvictTTL     time.Duration
	maxPlaybackDuration      time.Duration
	mu                       sync.RWMutex
	failoverOrder            sync.Map
	slotFailedDuringPlayback sync.Map // slotPath -> *failedSlotEntry (430 during streaming)
	slotCopyCursor           sync.Map // slotPath -> *slotCopyEntry (same-release variant failover)
	stopCh                   chan struct{}
	stopOnce                 sync.Once

	// lastActive is GetActiveSessions' previous answer by session id. A
	// session busy at the next call is reported from it instead of dropping
	// out of the list for that tick.
	lastActiveMu sync.Mutex
	lastActive   map[string]ActiveSessionInfo
}

type failedSlotEntry struct {
	expiresAt time.Time
}

// slotCopyEntry tracks which of a release's interchangeable copies a slot is
// currently playing. Merged results carry the other indexers' NZBs for the
// same release as variants, and a slot walks them before the failover walk
// gives up on the release and moves to a different one.
type slotCopyEntry struct {
	index     int
	total     int
	expiresAt time.Time
}

func (s *Session) SetBlueprint(bp unpack.Blueprint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blueprint = bp
}

// SetRelease attaches the release this session was created from.
func (s *Session) SetRelease(rel *release.Release) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rel = rel
}

func (s *Session) SetSelectedPlaybackFile(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.selectedPlaybackFile = name
}

func (s *Session) SelectedPlaybackFile() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.selectedPlaybackFile
}

// SetMediaCapabilities records codec/profile/HDR metadata captured during probing.
func (s *Session) SetMediaCapabilities(c *MediaCapabilities) {
	if s == nil || c == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mediaCaps = c
}

// MediaCapabilities returns the captured media capabilities, or nil if unprobed.
func (s *Session) MediaCapabilities() *MediaCapabilities {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mediaCaps
}

func (s *Session) ensurePlaybackStateLocked() *playbackStreamState {
	if s.playback == nil {
		s.playback = &playbackStreamState{}
		s.playback.cond = sync.NewCond(&s.mu)
	}
	return s.playback
}

func (s *Session) PlaybackStreamSnapshot() (PlaybackStreamSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.playback == nil || s.playback.spec.Key == "" {
		return PlaybackStreamSnapshot{}, false
	}
	return PlaybackStreamSnapshot{
		Spec:           s.playback.spec,
		StartupInfo:    s.playback.startupInfo,
		HasStartupInfo: s.playback.hasStartupInfo,
	}, true
}

func (s *Session) SetPlaybackStreamStartInfo(key string, info seek.StreamStartInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.playback == nil || s.playback.spec.Key == "" || s.playback.spec.Key != key {
		return
	}
	s.playback.startupInfo = info
	s.playback.hasStartupInfo = true
}

func (s *Session) CachePlaybackStreamSnapshot(spec PlaybackStreamSpec, info seek.StreamStartInfo, hasStartupInfo bool) {
	if spec.Key == "" {
		return
	}

	var oldStream io.ReadSeekCloser

	s.mu.Lock()
	state := s.ensurePlaybackStateLocked()
	if state.stream != nil && !state.inUse && !state.opening {
		oldStream = state.stream
		state.stream = nil
	}
	state.spec = spec
	if hasStartupInfo {
		state.startupInfo = info
		state.hasStartupInfo = true
	} else {
		state.startupInfo = seek.StreamStartInfo{}
		state.hasStartupInfo = false
	}
	s.LastAccess = time.Now()
	if state.cond != nil {
		state.cond.Broadcast()
	}
	s.mu.Unlock()

	if oldStream != nil {
		_ = oldStream.Close()
	}
}

func (s *Session) AcquirePlaybackStream(spec PlaybackStreamSpec, open func() (io.ReadSeekCloser, error)) (io.ReadSeekCloser, bool, error) {
	stream, reused, _, err := s.acquirePlaybackStream(spec, open, false)
	return stream, reused, err
}

func (s *Session) TryAcquirePlaybackStream(spec PlaybackStreamSpec, open func() (io.ReadSeekCloser, error)) (io.ReadSeekCloser, bool, bool, error) {
	return s.acquirePlaybackStream(spec, open, true)
}

func (s *Session) acquirePlaybackStream(spec PlaybackStreamSpec, open func() (io.ReadSeekCloser, error), allowBusySameKey bool) (io.ReadSeekCloser, bool, bool, error) {
	if spec.Key == "" {
		return nil, false, false, fmt.Errorf("playback stream key required")
	}

	s.mu.Lock()
	state := s.ensurePlaybackStateLocked()
	for {
		if state.stream != nil && state.spec.Key == spec.Key && !state.inUse && !state.opening {
			state.spec = spec
			state.inUse = true
			s.LastAccess = time.Now()
			s.mu.Unlock()
			return &playbackLease{session: s, state: state}, true, false, nil
		}
		if allowBusySameKey && state.spec.Key == spec.Key && (state.opening || state.inUse) {
			s.LastAccess = time.Now()
			s.mu.Unlock()
			return nil, false, true, nil
		}
		if state.opening || state.inUse {
			state.cond.Wait()
			continue
		}

		oldStream := state.stream
		oldKey := state.spec.Key
		state.stream = nil
		state.spec = spec
		state.opening = true
		state.inUse = false
		if oldKey != spec.Key {
			state.startupInfo = seek.StreamStartInfo{}
			state.hasStartupInfo = false
		}
		s.LastAccess = time.Now()
		s.mu.Unlock()

		if oldStream != nil {
			_ = oldStream.Close()
		}

		stream, err := open()

		s.mu.Lock()
		state.opening = false
		if err != nil {
			if state.stream == nil && state.spec.Key == spec.Key {
				state.spec = PlaybackStreamSpec{}
				state.startupInfo = seek.StreamStartInfo{}
				state.hasStartupInfo = false
			}
			state.cond.Broadcast()
			s.mu.Unlock()
			return nil, false, false, err
		}

		state.stream = stream
		state.spec = spec
		state.inUse = true
		s.LastAccess = time.Now()
		state.cond.Broadcast()
		s.mu.Unlock()
		return &playbackLease{session: s, state: state}, false, false, nil
	}
}

// resetLocked clears the cached playback stream state and returns the detached
// stream, which the caller must close OUTSIDE the lock - Close can touch the
// network on some stream types.
func (st *playbackStreamState) resetLocked() io.ReadSeekCloser {
	if st == nil {
		return nil
	}
	stream := st.stream
	st.stream = nil
	st.spec = PlaybackStreamSpec{}
	st.opening = false
	st.inUse = false
	st.startupInfo = seek.StreamStartInfo{}
	st.hasStartupInfo = false
	if st.cond != nil {
		st.cond.Broadcast()
	}
	return stream
}

// HoleFillPatches returns the session's container-repair cache, creating it on
// first use. Playback hands it to every stream it opens for this session.
func (s *Session) HoleFillPatches() *ebml.PatchCache {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holeFill == nil {
		s.holeFill = ebml.NewPatchCache()
	}
	return s.holeFill
}

func (s *Session) ResetPlaybackStream() {
	s.mu.Lock()
	s.holeFill = nil
	stream := s.playback.resetLocked()
	s.mu.Unlock()

	if stream != nil {
		_ = stream.Close()
	}
}

func (l *playbackLease) activeStream() io.ReadSeekCloser {
	if l == nil || l.session == nil || l.state == nil {
		return nil
	}
	l.session.mu.Lock()
	defer l.session.mu.Unlock()
	if l.closed || l.session.playback != l.state {
		return nil
	}
	return l.state.stream
}

func (l *playbackLease) Read(p []byte) (int, error) {
	stream := l.activeStream()
	if stream == nil {
		return 0, io.ErrClosedPipe
	}
	return stream.Read(p)
}

func (l *playbackLease) Seek(offset int64, whence int) (int64, error) {
	stream := l.activeStream()
	if stream == nil {
		return 0, io.ErrClosedPipe
	}
	return stream.Seek(offset, whence)
}

func (l *playbackLease) Close() error {
	if l == nil || l.session == nil || l.state == nil {
		return nil
	}
	l.session.mu.Lock()
	defer l.session.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	if l.session.playback == l.state {
		l.state.inUse = false
		l.session.LastAccess = time.Now()
		if l.state.cond != nil {
			l.state.cond.Broadcast()
		}
	}
	return nil
}

func NewManager(usenetPool *pool.Pool, ttl time.Duration) *Manager {
	m := &Manager{
		sessions:             make(map[string]*Session),
		usenetPool:           usenetPool,
		ttl:                  ttl,
		postPlaybackEvictTTL: 4 * time.Hour,
		maxPlaybackDuration:  MaxPlaybackDuration,
		stopCh:               make(chan struct{}),
	}

	go m.cleanupLoop()
	return m
}

func (m *Manager) SetTTL(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ttl = d
}

func (m *Manager) SetPostPlaybackEvictTTL(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.postPlaybackEvictTTL = d
}

// Shutdown stops the background cleanup goroutine and closes every live
// session. Call during application shutdown. Safe to call more than once.
//
// Closing the sessions is the part that matters on the way out: a session holds
// a playback stream, and that stream holds NNTP connections. Exiting without
// closing them drops the sockets instead of ending them, and a provider keeps
// counting a dropped socket against the account's connection limit until it
// notices — which can leave the next start short of connections it is entitled
// to.
func (m *Manager) Shutdown() {
	m.stopOnce.Do(func() {
		close(m.stopCh)

		m.mu.Lock()
		toClose := make([]*Session, 0, len(m.sessions))
		for id, session := range m.sessions {
			toClose = append(toClose, session)
			delete(m.sessions, id)
		}
		m.mu.Unlock()

		// Closed outside the lock: Close touches the network, and holding m.mu
		// across IO is exactly the deadlock this package avoids everywhere else.
		for _, s := range toClose {
			s.closeWithLogging(false, "shutdown")
		}
		if len(toClose) > 0 {
			logger.Info("Closed live sessions", "count", len(toClose))
		}
	})
}

type AvailReportMeta struct {
	ImdbID  string
	TmdbID  string
	TvdbID  string
	KitsuID string
	// Season is literal — 0 is Stremio's Specials season — so Seasonless is
	// what says the request named no season (an unmapped Kitsu entry), not
	// Season == 0.
	Season     int
	Seasonless bool
	Episode    int
	// AbsoluteEpisode is the anime absolute episode number for the requested
	// season/episode (0 when unknown or not applicable). Episode selection
	// accepts absolute-numbered files alongside season/episode matches.
	AbsoluteEpisode int
	// AirDate is the episode's air date (YYYY-MM-DD, "" when unknown), which
	// lets selection pick a daily show's file named only by its date.
	AirDate string
	// File pins one file set of the release by a file name in it; see
	// searchparser.EpisodeTarget.File.
	File string
}

// EpisodeTarget is the episode the request is after, as file selection
// understands it. A nil receiver targets nothing.
func (m *AvailReportMeta) EpisodeTarget() searchparser.EpisodeTarget {
	if m == nil {
		return searchparser.EpisodeTarget{}
	}
	return searchparser.EpisodeTarget{
		Season:     m.Season,
		Seasonless: m.Seasonless,
		Episode:    m.Episode,
		Absolute:   m.AbsoluteEpisode,
		AirDate:    m.AirDate,
		File:       m.File,
	}
}

func (m *Manager) CreateSession(sessionID string, nzbData *nzb.NZB, rel *release.Release, contentIDs *AvailReportMeta) (*Session, error) {
	return m.CreateSessionWithFetcher(sessionID, nzbData, rel, contentIDs, nil, nil)
}

func (m *Manager) CreateSessionWithFetcher(sessionID string, nzbData *nzb.NZB, rel *release.Release, contentIDs *AvailReportMeta, segmentFetcher loader.SegmentFetcher, providerHosts []string) (*Session, error) {
	logger.Trace("session CreateSession start", "id", sessionID)
	m.mu.Lock()
	if existing, ok := m.sessions[sessionID]; ok {
		existing.mu.Lock()
		existing.LastAccess = time.Now()
		existing.mu.Unlock()
		m.mu.Unlock()
		logger.Trace("session CreateSession existing", "id", sessionID)
		return existing, nil
	}
	m.mu.Unlock()

	logger.Trace("session CreateSession heavy work", "id", sessionID)
	contentFiles := selectSessionContentFiles(nzbData, contentIDs)
	if len(contentFiles) == 0 {
		if detail := nzbData.DescribeMissingContent(); detail != "" {
			return nil, fmt.Errorf("no content files found in NZB: %s", detail)
		}
		return nil, fmt.Errorf("no content files found in NZB")
	}
	m.mu.RLock()
	usenetPool := m.usenetPool
	m.mu.RUnlock()
	if segmentFetcher == nil && usenetPool != nil {
		segmentFetcher = usenetPool.Subset(nil)
	}

	ctx, cancel := context.WithCancel(context.Background())
	session := &Session{
		ID:             sessionID,
		estimator:      loader.NewSegmentSizeEstimator(),
		nzbData:        nzbData,
		rel:            rel,
		ContentIDs:     contentIDs,
		CreatedAt:      time.Now(),
		LastAccess:     time.Now(),
		clients:        make(map[string]time.Time),
		ctx:            ctx,
		cancel:         cancel,
		segmentFetcher: segmentFetcher,
		providerHosts:  append([]string(nil), providerHosts...),
	}
	session.segmentFetcher = attachProviderTracking(session, session.segmentFetcher)
	loaderFiles := buildLoaderFiles(ctx, sessionID, contentFiles, session.segmentFetcher, session.estimator)
	session.files = loaderFiles
	session.file = loaderFiles[0]

	logger.Debug("session CreateSession", "id", sessionID, "files", len(loaderFiles))
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.sessions[sessionID]; ok {
		existing.mu.Lock()
		existing.LastAccess = time.Now()
		existing.mu.Unlock()
		cancel()
		return existing, nil
	}
	m.sessions[sessionID] = session
	logger.Trace("session CreateSession done", "id", sessionID)
	return session, nil
}

func selectSessionContentFiles(nzbData *nzb.NZB, contentIDs *AvailReportMeta) []*nzb.FileInfo {
	if nzbData == nil {
		return nil
	}
	return nzbData.GetSessionContentFilesForEpisode(contentIDs.EpisodeTarget())
}

func buildLoaderFiles(ctx context.Context, ownerID string, contentFiles []*nzb.FileInfo, fetcher loader.SegmentFetcher, estimator *loader.SegmentSizeEstimator) []*loader.File {
	loaderFiles := make([]*loader.File, 0, len(contentFiles))
	for _, info := range contentFiles {
		lf := loader.NewFile(ctx, info.File, estimator, fetcher)
		lf.SetOwnerSessionID(ownerID)
		loaderFiles = append(loaderFiles, lf)
	}
	return loaderFiles
}

// VerifyLibraryNZB parses nzbBytes, builds a loader file for the first selected
// content file, and STATs its first segment — a cheap liveness check for a cached
// release, without creating a session. Used by the library freshness sweep to
// prune releases whose articles have expired. Returns (exists, err); a transient
// error (nil-pool, timeout) should leave the item untouched for the next sweep.
func (m *Manager) VerifyLibraryNZB(ctx context.Context, nzbBytes []byte, contentIDs *AvailReportMeta) (bool, error) {
	if m == nil {
		return false, fmt.Errorf("nil manager")
	}
	if len(nzbBytes) == 0 {
		return false, fmt.Errorf("empty nzb")
	}
	parsed, err := nzb.ParseWithContext(ctx, bytes.NewReader(nzbBytes))
	if err != nil {
		return false, fmt.Errorf("parse nzb: %w", err)
	}
	contentFiles := selectSessionContentFiles(parsed, contentIDs)
	if len(contentFiles) == 0 {
		return false, fmt.Errorf("no content files in nzb")
	}

	m.mu.RLock()
	usenetPool := m.usenetPool
	m.mu.RUnlock()

	var fetcher loader.SegmentFetcher
	if usenetPool != nil {
		fetcher = usenetPool.Subset(nil)
	}
	if fetcher == nil {
		return false, fmt.Errorf("no usenet providers available")
	}

	files := buildLoaderFiles(ctx, "library-verify", contentFiles[:1], fetcher, loader.NewSegmentSizeEstimator())
	if len(files) == 0 {
		return false, fmt.Errorf("no loader files built")
	}
	return files[0].CheckFirstSegmentExists(ctx)
}

type DeferredSessionCreateOutcome string

const (
	DeferredSessionCreateCreated  DeferredSessionCreateOutcome = "created"
	DeferredSessionCreateExisting DeferredSessionCreateOutcome = "existing"
	DeferredSessionCreateReplaced DeferredSessionCreateOutcome = "replaced"
)

func (m *Manager) CreateDeferredSession(sessionID, downloadURL string, rel *release.Release, idx indexer.Indexer, contentIDs *AvailReportMeta, contentType, contentID, contentTitle, streamName string) (*Session, error) {
	return m.CreateDeferredSessionWithFetcher(sessionID, downloadURL, rel, idx, contentIDs, contentType, contentID, contentTitle, streamName, nil, nil)
}

func (m *Manager) CreateDeferredSessionWithFetcher(sessionID, downloadURL string, rel *release.Release, idx indexer.Indexer, contentIDs *AvailReportMeta, contentType, contentID, contentTitle, streamName string, segmentFetcher loader.SegmentFetcher, providerHosts []string) (*Session, error) {
	session, _, err := m.CreateDeferredSessionWithFetcherOutcome(sessionID, downloadURL, rel, idx, contentIDs, contentType, contentID, contentTitle, streamName, segmentFetcher, providerHosts)
	return session, err
}

func (m *Manager) CreateDeferredSessionWithFetcherOutcome(sessionID, downloadURL string, rel *release.Release, idx indexer.Indexer, contentIDs *AvailReportMeta, contentType, contentID, contentTitle, streamName string, segmentFetcher loader.SegmentFetcher, providerHosts []string) (*Session, DeferredSessionCreateOutcome, error) {
	logger.Trace("session CreateDeferredSession start", "id", sessionID)
	m.mu.Lock()
	var replaced *Session
	defer func() {
		m.mu.Unlock()
		if replaced != nil {
			replaced.closeWithLogging(false, "replaced_stale_deferred_session")
		}
	}()

	if existing, ok := m.sessions[sessionID]; ok {
		now := time.Now()
		existing.mu.Lock()
		existingURL := existing.downloadURL
		lastAccess := existing.LastAccess
		replaceable := existing.ActivePlays == 0 &&
			existing.PlaybackValidatedAt.IsZero() &&
			!existing.nzbDownloadInFlight &&
			existing.playbackStarting == 0 &&
			now.Sub(lastAccess) >= deferredSessionReplaceGrace
		sameDownloadURL := existingURL == downloadURL
		if sameDownloadURL || !replaceable {
			existing.LastAccess = now
		}
		existing.mu.Unlock()
		if !sameDownloadURL && replaceable {
			logger.Trace("session CreateDeferredSession replacing stale deferred session",
				"id", sessionID,
				"old_download_url", existingURL,
				"new_download_url", downloadURL)
			delete(m.sessions, sessionID)
			replaced = existing
		} else {
			logger.Trace("session CreateDeferredSession existing", "id", sessionID)
			return existing, DeferredSessionCreateExisting, nil
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	trackedFetcher := segmentFetcher
	session := &Session{
		ID:             sessionID,
		StreamName:     streamName,
		estimator:      loader.NewSegmentSizeEstimator(),
		nzbData:        nil,
		rel:            rel,
		ContentIDs:     contentIDs,
		ContentType:    contentType,
		ContentID:      contentID,
		ContentTitle:   contentTitle,
		downloadURL:    downloadURL,
		indexer:        idx,
		CreatedAt:      time.Now(),
		LastAccess:     time.Now(),
		clients:        make(map[string]time.Time),
		ctx:            ctx,
		cancel:         cancel,
		segmentFetcher: trackedFetcher,
		providerHosts:  append([]string(nil), providerHosts...),
	}
	session.segmentFetcher = attachProviderTracking(session, trackedFetcher)
	if rel != nil && rel.SourceIndexer != nil {
		if libItem, ok := rel.SourceIndexer.(*persistence.LibraryItem); ok && libItem != nil {
			if len(libItem.NZBData) > 0 {
				if decompressed, err := persistence.DecompressNZB(libItem.NZBData); err == nil && len(decompressed) > 0 {
					session.NZBBytes = decompressed
				} else {
					session.NZBBytes = libItem.NZBData
				}
			}
			// Restore capabilities captured during the original pre-probe so a library
			// replay carries codec/HDR metadata without re-probing.
			if libItem.MediaCapsJSON != "" {
				var caps MediaCapabilities
				if err := json.Unmarshal([]byte(libItem.MediaCapsJSON), &caps); err == nil {
					session.mediaCaps = &caps
				}
			}
			// Stash the serialized archive blueprint; it is rehydrated onto Blueprint
			// once loader files exist (see GetOrDownloadNZBWithContext), letting a
			// library replay skip the expensive ScanArchive.
			session.libraryBlueprintJSON = libItem.BlueprintJSON
		}
	}
	m.sessions[sessionID] = session
	logger.Trace("session CreateDeferredSession done", "id", sessionID)
	if replaced != nil {
		return session, DeferredSessionCreateReplaced, nil
	}
	return session, DeferredSessionCreateCreated, nil
}

func (s *Session) GetOrDownloadNZB(manager *Manager) (*nzb.NZB, error) {
	return s.GetOrDownloadNZBWithContext(s.Context(), manager)
}

func (s *Session) GetOrDownloadNZBWithContext(ctx context.Context, manager *Manager) (*nzb.NZB, error) {
	for {
		s.mu.Lock()
		if s.nzbData != nil {
			nzb := s.nzbData
			s.mu.Unlock()
			return nzb, nil
		}
		if s.downloadURL == "" || s.indexer == nil {
			s.mu.Unlock()
			return nil, fmt.Errorf("session has no NZB and no deferred download info")
		}
		sessionCtx := s.ctx
		effectiveCtx, releaseEffectiveCtx := mergeCancellationContexts(ctx, sessionCtx)
		if err := effectiveCtx.Err(); err != nil {
			s.mu.Unlock()
			releaseEffectiveCtx()
			return nil, fmt.Errorf("failed to lazy download NZB: %w", err)
		}
		if s.nzbDownloadInFlight {
			done := s.nzbDownloadDone
			s.mu.Unlock()
			select {
			case <-done:
				releaseEffectiveCtx()
				s.mu.Lock()
				nzb := s.nzbData
				inFlightErr := s.nzbDownloadErr
				s.mu.Unlock()
				if nzb != nil {
					return nzb, nil
				}
				if inFlightErr != nil {
					return nil, inFlightErr
				}
				continue
			case <-effectiveCtx.Done():
				releaseEffectiveCtx()
				return nil, fmt.Errorf("failed to lazy download NZB: %w", effectiveCtx.Err())
			}
		}

		nzbURL := s.downloadURL
		idx := s.indexer
		contentIDs := s.ContentIDs
		sessionID := s.ID
		segmentFetcher := s.segmentFetcher
		if s.estimator == nil {
			s.estimator = loader.NewSegmentSizeEstimator()
		}
		estimator := s.estimator
		itemTitle := ""
		indexerName := ""
		if s.rel != nil {
			itemTitle = s.rel.Title
			indexerName = s.rel.Indexer
		}
		sessionFileCtx := sessionCtx
		if sessionFileCtx == nil {
			sessionFileCtx = context.Background()
		}
		s.nzbDownloadInFlight = true
		s.nzbDownloadErr = nil
		done := make(chan struct{})
		s.nzbDownloadDone = done
		s.mu.Unlock()

		go func() {
			downloadCtx, cancel := context.WithTimeout(sessionFileCtx, 60*time.Second)
			defer cancel()

			var data []byte
			var err error
			s.mu.Lock()
			cachedBytes := s.NZBBytes
			s.mu.Unlock()

			if len(cachedBytes) > 0 {
				data = cachedBytes
				logger.Trace("Using cached NZB bytes from SQLite library", "title", itemTitle)
			} else if idx == nil {
				err = fmt.Errorf("no indexer available for NZB download")
			} else {
				logger.Trace("Lazy Downloading NZB (direct)...", "title", itemTitle, "indexer", indexerName)
				data, err = idx.DownloadNZB(downloadCtx, nzbURL)
			}

			var parsedNZB *nzb.NZB
			var loaderFiles []*loader.File
			if err == nil {
				if len(data) == 0 {
					logger.Debug("NZB download returned empty body", "indexer", indexerName, "title", itemTitle)
					err = fmt.Errorf("NZB download returned empty body (indexer: %s)", indexerName)
				} else {
					parsedNZB, err = nzb.ParseWithContext(downloadCtx, bytes.NewReader(data))
					if err != nil {
						snippet := string(data)
						if len(snippet) > 200 {
							snippet = snippet[:200] + "..."
						}
						logger.Debug("Failed to parse NZB", "indexer", indexerName, "title", itemTitle, "len", len(data), "snippet", snippet, "err", err)
						err = fmt.Errorf("failed to parse lazy downloaded NZB: %w", err)
					}
				}
			}

			if err == nil {
				contentFiles := selectSessionContentFiles(parsedNZB, contentIDs)
				if len(contentFiles) == 0 {
					logger.Error("Lazy load: no content files in NZB",
						"title", itemTitle,
						"indexer", indexerName,
						"nzb_files", len(parsedNZB.Files),
						"details", "see DEBUG log GetContentFiles returned empty for file list")
					err = fmt.Errorf("no content files found in lazy NZB")
				} else {
					manager.mu.RLock()
					usenetPool := manager.usenetPool
					manager.mu.RUnlock()
					if segmentFetcher == nil && usenetPool != nil {
						segmentFetcher = usenetPool.Subset(nil)
					}
					loaderFiles = buildLoaderFiles(sessionFileCtx, sessionID, contentFiles, segmentFetcher, estimator)
				}
			}

			finalErr := err
			if finalErr != nil {
				if !(strings.Contains(finalErr.Error(), "failed to lazy download NZB") ||
					strings.Contains(finalErr.Error(), "no content files found in lazy NZB") ||
					strings.Contains(finalErr.Error(), "NZB download returned empty body")) {
					finalErr = fmt.Errorf("failed to lazy download NZB: %w", finalErr)
				}
			}

			s.mu.Lock()
			if finalErr == nil && sessionFileCtx.Err() != nil {
				finalErr = fmt.Errorf("failed to lazy download NZB: %w", sessionFileCtx.Err())
			}
			if finalErr == nil && s.nzbData == nil {
				s.nzbData = parsedNZB
				s.NZBBytes = data
				s.files = loaderFiles
				s.file = loaderFiles[0]
				logger.Debug("session GetOrDownloadNZB created loader files", "id", s.ID, "files", len(loaderFiles))
				// Best-effort: rehydrate a persisted library blueprint against the fresh
				// loader files so playback skips ScanArchive. Falls back silently to a
				// full scan (Blueprint stays nil) if the volume set no longer matches.
				if s.blueprint == nil && s.libraryBlueprintJSON != "" {
					unpackables := make([]unpack.UnpackableFile, len(loaderFiles))
					for i := range loaderFiles {
						unpackables[i] = loaderFiles[i]
					}
					if bp, ok := unpack.RehydrateBlueprint([]byte(s.libraryBlueprintJSON), unpackables); ok {
						s.blueprint = bp
						logger.Debug("Reused persisted blueprint from library (skipped rescan)", "id", s.ID, "kind", bp.Kind(), "target", bp.TargetEpisode())
					}
				}
			}
			s.nzbDownloadErr = finalErr
			s.nzbDownloadInFlight = false
			s.nzbDownloadDone = nil
			close(done)
			s.mu.Unlock()
		}()

		select {
		case <-done:
			releaseEffectiveCtx()
			s.mu.Lock()
			nzb := s.nzbData
			downloadErr := s.nzbDownloadErr
			s.mu.Unlock()
			if nzb != nil {
				return nzb, nil
			}
			return nil, downloadErr
		case <-effectiveCtx.Done():
			releaseEffectiveCtx()
			return nil, fmt.Errorf("failed to lazy download NZB: %w", effectiveCtx.Err())
		}
	}
}

func mergeCancellationContexts(callerCtx, sessionCtx context.Context) (context.Context, func()) {
	switch {
	case callerCtx == nil && sessionCtx == nil:
		return context.Background(), func() {}
	case callerCtx == nil:
		return sessionCtx, func() {}
	case sessionCtx == nil || callerCtx == sessionCtx:
		return callerCtx, func() {}
	default:
		mergedCtx, cancel := context.WithCancel(callerCtx)
		stopWatchingSession := context.AfterFunc(sessionCtx, cancel)
		return mergedCtx, func() {
			stopWatchingSession()
			cancel()
		}
	}
}

func failoverOrderMapKey(streamToken, streamKey string) string {
	if streamKey == "" {
		return streamToken
	}
	return streamToken + "|" + streamKey
}

func (m *Manager) SetStreamFailoverOrder(streamToken, streamKey string, order []string) {
	if len(order) == 0 {
		return
	}
	cp := make([]string, len(order))
	copy(cp, order)
	m.failoverOrder.Store(failoverOrderMapKey(streamToken, streamKey), &failoverOrderEntry{
		order:     cp,
		expiresAt: time.Now().Add(FailoverOrderTTL),
	})
}

// GetStreamFailoverOrder returns the stored failover order for this stream token and stream key.
// It tries key-specific storage first, then falls back to token-only (legacy) if streamKey is set.
// Returns nil if the entry is missing or expired.
func (m *Manager) GetStreamFailoverOrder(streamToken, streamKey string) []string {
	now := time.Now()
	if streamKey != "" {
		if val, ok := m.failoverOrder.Load(failoverOrderMapKey(streamToken, streamKey)); ok && val != nil {
			if ent, ok := val.(*failoverOrderEntry); ok && ent != nil && now.Before(ent.expiresAt) {
				return ent.order
			}
		}
	}
	val, ok := m.failoverOrder.Load(streamToken)
	if !ok || val == nil {
		return nil
	}
	ent, ok := val.(*failoverOrderEntry)
	if !ok || ent == nil || now.After(ent.expiresAt) {
		return nil
	}
	return ent.order
}

// SetSlotFailedDuringPlayback marks the slot as having failed with 430 during playback.
// Subsequent play requests for this slot should redirect to the next fallback.
func (m *Manager) SetSlotFailedDuringPlayback(slotPath string) {
	if slotPath == "" {
		return
	}
	expiresAt := time.Now().Add(m.ttl)
	m.slotFailedDuringPlayback.Store(slotPath, &failedSlotEntry{expiresAt: expiresAt})
}

// FailSlotUnlessReplaced marks sess's slot failed during playback unless
// another session now holds it, and reports whether it did. A failure on a
// session that left its slot is about the slot only while nothing replaced it:
// a late read error from the old session must not fail a healthy replacement.
// The check and the mark happen under the manager lock, which every change to
// the slot's session takes, so a replacement cannot slip in between them.
func (m *Manager) FailSlotUnlessReplaced(sess *Session) bool {
	if sess == nil || sess.ID == "" {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cur := m.sessions[sess.ID]; cur != nil && cur != sess {
		return false
	}
	m.SetSlotFailedDuringPlayback(sess.ID)
	return true
}

// GiveUpSlotUnlessReplaced parks sess's slot past its last copy and marks it
// failed, unless another session now holds it, and reports whether it did. It
// is for a request that could not build the next copy: a duplicate that did
// build it must keep both its slot and its cursor. Check and changes share the
// manager lock, so no replacement can land between them.
func (m *Manager) GiveUpSlotUnlessReplaced(sess *Session) bool {
	if sess == nil || sess.ID == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur := m.sessions[sess.ID]; cur != nil && cur != sess {
		return false
	}
	m.ExhaustSlotCopies(sess.ID)
	m.SetSlotFailedDuringPlayback(sess.ID)
	return true
}

// GetSlotFailedDuringPlayback returns true if this slot recently failed during playback (430).
func (m *Manager) GetSlotFailedDuringPlayback(slotPath string) bool {
	val, ok := m.slotFailedDuringPlayback.Load(slotPath)
	if !ok || val == nil {
		return false
	}
	ent, ok := val.(*failedSlotEntry)
	if !ok || ent == nil || time.Now().After(ent.expiresAt) {
		return false
	}
	return true
}

// NoteSlotCopies records how many copies of its release a slot has, refreshing
// the entry without disturbing which copy is current.
func (m *Manager) NoteSlotCopies(slotPath string, total int) {
	if slotPath == "" || total <= 0 {
		return
	}
	expiresAt := time.Now().Add(m.ttl)
	index := 0
	if val, ok := m.slotCopyCursor.Load(slotPath); ok {
		if ent, _ := val.(*slotCopyEntry); ent != nil && time.Now().Before(ent.expiresAt) {
			index = ent.index
		}
	}
	if index >= total {
		index = total - 1
	}
	m.slotCopyCursor.Store(slotPath, &slotCopyEntry{index: index, total: total, expiresAt: expiresAt})
}

// SlotCopyIndex is the copy the slot should play: 0 (the primary) until a
// failed attempt moves it on.
func (m *Manager) SlotCopyIndex(slotPath string) int {
	val, ok := m.slotCopyCursor.Load(slotPath)
	if !ok || val == nil {
		return 0
	}
	ent, ok := val.(*slotCopyEntry)
	if !ok || ent == nil || time.Now().After(ent.expiresAt) {
		return 0
	}
	return ent.index
}

// AdvanceSlotCopy moves the slot to the next copy of the same release and
// reports whether there was one. maxAttempts caps how many copies a slot may
// try in total, so a release with five copies does not turn one failure into a
// five-NZB startup.
func (m *Manager) AdvanceSlotCopy(slotPath string, maxAttempts int) bool {
	ent := m.nextSlotCopy(slotPath, maxAttempts)
	if ent == nil {
		return false
	}
	m.slotCopyCursor.Store(slotPath, &slotCopyEntry{index: ent.index + 1, total: ent.total, expiresAt: time.Now().Add(m.ttl)})
	return true
}

// nextSlotCopy returns the slot's cursor when AdvanceSlotCopy could move it on,
// and nil when there is no copy left to try.
func (m *Manager) nextSlotCopy(slotPath string, maxAttempts int) *slotCopyEntry {
	if slotPath == "" || maxAttempts <= 1 {
		return nil
	}
	val, ok := m.slotCopyCursor.Load(slotPath)
	if !ok || val == nil {
		return nil
	}
	ent, ok := val.(*slotCopyEntry)
	if !ok || ent == nil || time.Now().After(ent.expiresAt) {
		return nil
	}
	next := ent.index + 1
	if next >= ent.total || next >= maxAttempts {
		return nil
	}
	return ent
}

// SlotCopyRetirement is what RetireSlotCopy did with a failure report.
type SlotCopyRetirement int

const (
	// SlotCopyRetired: the slot moved on to the next copy and the session
	// left the slot.
	SlotCopyRetired SlotCopyRetirement = iota
	// SlotCopyLast: no copy is left to move to; the slot is untouched and the
	// slot-level verdict is the caller's.
	SlotCopyLast
	// SlotCopyBusy: the caller asked for an idle session and a play is using
	// this one; nothing changed.
	SlotCopyBusy
	// SlotCopyAlreadyRetired: another report about this session already
	// retired its copy and recorded the verdict.
	SlotCopyAlreadyRetired
	// SlotCopyGone: the session left the slot some other way — evicted,
	// deleted with a failed slot, or replaced — without a copy verdict.
	SlotCopyGone
)

// RetireSlotCopy acts on a failure report about sess: it moves the slot on to
// the next copy of the same release and takes sess out of the slot, so the slot
// is rebuilt against that copy. report runs once sess is out of the slot but
// before it is closed, because closing drops the release a verdict is recorded
// against.
//
// Several requests can hold one session — Stremio sends duplicate play
// requests, and parallel range requests share a stream — so one failed copy
// can be reported more than once. Only a report about the slot's current
// session counts: checking that and acting on it happen under the manager
// lock, so a later report finds the session out of the slot and changes
// nothing. Without that, every duplicate report moved the cursor again,
// skipping an untried copy and tearing down the session just built for the
// next one. Such a report is told apart as SlotCopyAlreadyRetired from a
// session that left the slot without a verdict (SlotCopyGone).
//
// ifIdle leaves a session alone while a play is starting on it or serving it,
// or once a play has validated it (SlotCopyBusy): a background caller must not
// close a session a request holds, which would end that request without a
// response. Validation counts because it is how a startup hands over to
// serving — the startup registration ends only after the session is validated,
// so one of the two always covers it.
//
// When there is no copy left to move to, the slot is left exactly as it was,
// for the caller's slot-level failure handling — busy or not, since that
// handling never closes the session.
func (m *Manager) RetireSlotCopy(sess *Session, maxAttempts int, ifIdle bool, report func()) SlotCopyRetirement {
	if sess == nil || sess.ID == "" {
		return SlotCopyGone
	}
	m.mu.Lock()
	if m.sessions[sess.ID] != sess {
		m.mu.Unlock()
		if sess.copyRetired.Load() {
			return SlotCopyAlreadyRetired
		}
		return SlotCopyGone
	}
	// No copy left comes before busy: the failure then condemns the release,
	// and that slot-level verdict must not be lost because a play holds the
	// session (with copy walking off, the default, this is every report).
	if m.nextSlotCopy(sess.ID, maxAttempts) == nil {
		m.mu.Unlock()
		return SlotCopyLast
	}
	if ifIdle {
		sess.mu.Lock()
		busy := sess.heldLocked() || !sess.PlaybackValidatedAt.IsZero()
		sess.mu.Unlock()
		if busy {
			m.mu.Unlock()
			return SlotCopyBusy
		}
	}
	if !m.AdvanceSlotCopy(sess.ID, maxAttempts) {
		m.mu.Unlock()
		return SlotCopyLast
	}
	delete(m.sessions, sess.ID)
	sess.copyRetired.Store(true)
	m.mu.Unlock()
	if report != nil {
		report()
	}
	m.closeRemovedSession(sess, "retire_slot_copy")
	return SlotCopyRetired
}

// StartupFailure is what SettleFailedStartup did with a failed startup.
type StartupFailure int

const (
	// StartupCopyRetired: the slot moved on to the next copy and the session
	// left the slot.
	StartupCopyRetired StartupFailure = iota
	// StartupSlotFailed: no copy was left to move to; the slot is marked
	// failed and the session left it.
	StartupSlotFailed
	// StartupHeld: another request is serving the session or starting on
	// it; nothing changed.
	StartupHeld
	// StartupAlreadyRetired: another report already retired this copy.
	StartupAlreadyRetired
	// StartupGone: the session left the slot some other way; whatever holds
	// the slot now is not this failure's to judge.
	StartupGone
)

// SettleFailedStartup acts on a request's failed playback startup on sess,
// after that request released its own startup hold. It is a verdict only when
// nobody else holds sess: a request serving it or starting on it shows the
// copy in use, and this request's failure to open its own stream (a timeout, a
// busy pool) must not close the session under it. Otherwise the slot moves on
// to the next copy, or — none left — is marked failed; either way sess leaves
// the slot.
//
// Identity, the hold check and the change happen under the manager lock,
// which BeginSessionStartup takes too: a startup either registers first and
// is seen, or finds sess already out of the slot. report runs after sess left
// the slot and before it is closed, with whether the slot moved to another
// copy.
func (m *Manager) SettleFailedStartup(sess *Session, maxAttempts int, report func(nextCopy bool)) StartupFailure {
	if sess == nil || sess.ID == "" {
		return StartupGone
	}
	m.mu.Lock()
	if m.sessions[sess.ID] != sess {
		m.mu.Unlock()
		if sess.copyRetired.Load() {
			return StartupAlreadyRetired
		}
		return StartupGone
	}
	sess.mu.Lock()
	held := sess.heldLocked()
	sess.mu.Unlock()
	if held {
		m.mu.Unlock()
		return StartupHeld
	}
	outcome := StartupSlotFailed
	if m.AdvanceSlotCopy(sess.ID, maxAttempts) {
		outcome = StartupCopyRetired
		sess.copyRetired.Store(true)
	} else {
		m.SetSlotFailedDuringPlayback(sess.ID)
	}
	delete(m.sessions, sess.ID)
	m.mu.Unlock()
	if report != nil {
		report(outcome == StartupCopyRetired)
	}
	m.closeRemovedSession(sess, "failed_startup")
	return outcome
}

// ExhaustSlotCopies parks the slot past its last copy, so a retry that could
// not be set up is not left looking like an untried copy.
func (m *Manager) ExhaustSlotCopies(slotPath string) {
	val, ok := m.slotCopyCursor.Load(slotPath)
	if !ok || val == nil {
		return
	}
	ent, ok := val.(*slotCopyEntry)
	if !ok || ent == nil {
		return
	}
	m.slotCopyCursor.Store(slotPath, &slotCopyEntry{index: ent.total, total: ent.total, expiresAt: ent.expiresAt})
}

func (m *Manager) ClearSlotFailedDuringPlayback(slotPath string) {
	if slotPath == "" {
		return
	}
	m.slotFailedDuringPlayback.Delete(slotPath)
}

// HasActiveSessionForContentID returns true if any session with the given content type
// and content ID exists in the session map (regardless of whether it is actively serving).
// Used to detect Stremio's next-episode preload: Stremio sends E04's play request within
// milliseconds of the user clicking E03, before E03 has incremented ActivePlays. Checking
// for session existence (not ActivePlays > 0) avoids the 2–3 second race window.
func (m *Manager) HasActiveSessionForContentID(contentType, contentID string) bool {
	if contentType == "" || contentID == "" {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, s := range m.sessions {
		s.mu.Lock()
		ct := s.ContentType
		cid := s.ContentID
		s.mu.Unlock()
		if ct == contentType && cid == contentID {
			return true
		}
	}
	return false
}

// PeekSession returns a session without marking it as accessed. Use it for
// questions *about* a session — has it committed, is it still around — rather
// than for work on one: GetSession stamps LastAccess, so asking through it
// keeps the session alive and defers the eviction that would otherwise follow.
func (m *Manager) PeekSession(sessionID string) *Session {
	if m == nil || sessionID == "" {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[sessionID]
}

func (m *Manager) GetSession(sessionID string) (*Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	session, ok := m.sessions[sessionID]
	if !ok {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}

	session.mu.Lock()
	session.LastAccess = time.Now()
	session.mu.Unlock()

	return session, nil
}

// freeOSMemory runs GC and returns unused memory to the OS so RSS drops after session close.
func freeOSMemory() {
	debug.FreeOSMemory()
}

func (m *Manager) traceTeardownSnapshot(trigger, sessionID string) {
	m.logTeardownSnapshot(trigger, sessionID, "immediate")
	for _, delay := range []time.Duration{5 * time.Second, 15 * time.Second} {
		d := delay
		time.AfterFunc(d, func() {
			select {
			case <-m.stopCh:
				return // a shut-down manager has nothing left to snapshot
			default:
			}
			m.logTeardownSnapshot(trigger, sessionID, d.String())
		})
	}
}

func (m *Manager) logTeardownSnapshot(trigger, sessionID, checkpoint string) {
	m.mu.RLock()
	sessionPresent := false
	if sessionID != "" {
		_, sessionPresent = m.sessions[sessionID]
	}
	sessionsTotal := len(m.sessions)
	sessionsWithFilesIDs := m.sessionsWithFilesIDs()
	sessionsWithFiles := len(sessionsWithFilesIDs)
	activePlays := 0
	activeClients := 0
	for _, sess := range m.sessions {
		sess.mu.Lock()
		activePlays += int(sess.ActivePlays)
		activeClients += len(sess.clients)
		sess.mu.Unlock()
	}
	usenetPool := m.usenetPool
	m.mu.RUnlock()

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	fields := []any{
		"trigger", trigger,
		"session", sessionID,
		"checkpoint", checkpoint,
		"session_present", sessionPresent,
		"sessions_total", sessionsTotal,
		"sessions_with_files", sessionsWithFiles,
		"sessions_with_files_ids", strings.Join(sessionsWithFilesIDs, ","),
		"active_plays", activePlays,
		"active_clients", activeClients,
		"live_segment_readers", loader.LiveSegmentReaders(),
		"live_segment_reader_details", strings.Join(loader.LiveSegmentReaderDetails(), "; "),
		"live_virtual_streams", unpack.LiveVirtualStreams(),
		"heap_alloc_bytes", mem.HeapAlloc,
		"heap_inuse_bytes", mem.HeapInuse,
		"heap_idle_bytes", mem.HeapIdle,
		"heap_released_bytes", mem.HeapReleased,
		"heap_objects", mem.HeapObjects,
		"num_gc", mem.NumGC,
	}
	if usenetPool != nil {
		snapshot := usenetPool.TraceSnapshot()
		fields = append(fields,
			"usenet_in_flight_fetches", snapshot.InFlightFetches,
			"usenet_cache", snapshot.CacheSummary(),
			"usenet_providers", snapshot.ProviderSummary(),
		)
	}
	logger.Trace("session teardown snapshot", fields...)
}

// hasSessionsWithFiles reports whether any session in m.sessions has loader files
// loaded (i.e. is actively streaming or has its NZB materialised).
// Caller must hold m.mu (read or write) before calling.
func (m *Manager) hasSessionsWithFiles() bool {
	return len(m.sessionsWithFilesIDs()) > 0
}

func (m *Manager) sessionsWithFilesIDs() []string {
	ids := make([]string, 0)
	for id, s := range m.sessions {
		s.mu.Lock()
		has := s.file != nil || len(s.files) > 0
		s.mu.Unlock()
		if has {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// maybePurgePoolCache purges the shared pool segment cache when no remaining
// session has active loader files.  Call after removing a session from the map
// and closing it, while NOT holding m.mu (it acquires a read lock internally).
func (m *Manager) maybePurgePoolCache() {
	m.mu.RLock()
	usenetPool := m.usenetPool
	active := m.hasSessionsWithFiles()
	m.mu.RUnlock()
	if usenetPool == nil {
		return
	}
	if !active {
		logger.Debug("session: no sessions with active files, purging segment cache")
		usenetPool.PurgeCache()
	}
}

func (m *Manager) DeleteSession(sessionID string) {
	m.mu.Lock()
	sess, ok := m.sessions[sessionID]
	if ok {
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()

	if sess != nil {
		m.closeRemovedSession(sess, "delete_session")
	} else {
		logger.Trace("session DeleteSession no session", "id", sessionID)
	}
}

// closeRemovedSession closes a session already taken out of m.sessions;
// reason names the path that removed it in the logs.
func (m *Manager) closeRemovedSession(sess *Session, reason string) {
	logger.Debug("session closing after removal", "id", sess.ID, "reason", reason)
	sess.Close()
	// Purge the shared pool segment cache if no remaining session still has
	// loader files — deferred (catalog) sessions never set Files, so this
	// correctly fires when streaming ends even though the map is non-empty.
	m.maybePurgePoolCache()
	m.traceTeardownSnapshot(reason, sess.ID)
	// Suggest returning freed memory to the OS so RSS drops (Go keeps heap by default).
	go freeOSMemory()
}

// ClearBlueprintCache clears cached playback blueprints from active sessions so
// subsequent playback opens rebuild unpack selection state.
func (m *Manager) ClearBlueprintCache() int {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	snapshot := make([]*Session, 0, len(m.sessions))
	for _, sess := range m.sessions {
		snapshot = append(snapshot, sess)
	}
	m.mu.RUnlock()

	cleared := 0
	for _, sess := range snapshot {
		if sess == nil {
			continue
		}
		sess.mu.Lock()
		if sess.blueprint != nil {
			sess.blueprint = nil
			cleared++
		}
		sess.mu.Unlock()
	}
	logger.Info("session blueprint cache cleared", "sessions", len(snapshot), "cleared", cleared)
	return cleared
}

func (s *Session) Close() {
	s.closeWithLogging(true, "")
}

func (s *Session) closeWithLogging(debugLog bool, reason string) {
	s.mu.Lock()
	if debugLog {
		logger.Debug("session Close", "id", s.ID)
	} else {
		logger.Trace("session Close", "id", s.ID, "reason", reason)
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	// Detach the playback stream under the lock but close it outside: Close may
	// touch the network on some stream types, and holding s.mu across IO is the
	// exact hazard the playback-lease code is careful to avoid.
	oldStream := s.playback.resetLocked()
	s.playback = nil
	s.selectedPlaybackFile = ""
	s.playbackStarting = 0

	// Release heavyweight references so a closed session cannot pin NZB / unpack /
	// loader graphs or deferred-download state after it has been removed.
	s.files = nil
	s.file = nil
	s.nzbData = nil
	s.blueprint = nil
	s.rel = nil
	s.ContentIDs = nil
	s.clients = nil
	s.servingClients = nil
	s.downloadURL = ""
	s.indexer = nil
	s.mu.Unlock()

	if oldStream != nil {
		_ = oldStream.Close()
	}
	logger.Trace("session Close released references", "id", s.ID)
}

func (m *Manager) cleanupLoop() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.cleanup()
		}
	}
}

func (m *Manager) cleanup() {
	m.mu.Lock()

	now := time.Now()
	var toClose []*Session
	var closedIDs []string
	var idleEvictions int
	var postPlaybackEvictions int
	var stuckPlaybackEvictions int
	for id, session := range m.sessions {
		session.mu.Lock()
		// Evict stale Clients entries before computing hasActivePlayback.
		// Without this, a disconnected client whose IP was never seen by GetActiveSessions
		// keeps len(session.clients) > 0, which blocks all eviction paths indefinitely.
		session.pruneStaleClients(now)
		hasActivePlayback := session.ActivePlays > 0 || len(session.clients) > 0
		evictIdle := !hasActivePlayback && session.PlaybackEndedAt.IsZero() && now.Sub(session.LastAccess) > m.ttl
		evictPostPlayback := !hasActivePlayback && !session.PlaybackEndedAt.IsZero() && now.Sub(session.PlaybackEndedAt) > m.postPlaybackEvictTTL
		evictStuckPlayback := hasActivePlayback && !session.PlaybackStartedAt.IsZero() && now.Sub(session.PlaybackStartedAt) > m.maxPlaybackDuration
		if evictIdle || evictPostPlayback || evictStuckPlayback {
			delete(m.sessions, id)
			toClose = append(toClose, session)
			closedIDs = append(closedIDs, id)
			switch {
			case evictStuckPlayback:
				stuckPlaybackEvictions++
			case evictPostPlayback:
				postPlaybackEvictions++
			default:
				idleEvictions++
			}
		}
		session.mu.Unlock()
	}
	shouldPurgeCache := len(toClose) > 0 && m.usenetPool != nil && !m.hasSessionsWithFiles()
	m.mu.Unlock()

	for _, s := range toClose {
		s.closeWithLogging(false, "cleanup")
	}
	if len(toClose) > 0 {
		logger.Debug(
			"session cleanup evicted sessions",
			"count", len(toClose),
			"idle", idleEvictions,
			"post_playback", postPlaybackEvictions,
			"stuck_playback", stuckPlaybackEvictions,
			"purge_segment_cache", shouldPurgeCache,
		)
	}
	if shouldPurgeCache {
		m.usenetPool.PurgeCache()
	}
	if len(toClose) > 0 {
		for _, id := range closedIDs {
			m.traceTeardownSnapshot("cleanup_evict", id)
		}
		go freeOSMemory()
	}

	m.slotFailedDuringPlayback.Range(func(key, val any) bool {
		if ent, ok := val.(*failedSlotEntry); ok && now.After(ent.expiresAt) {
			m.slotFailedDuringPlayback.Delete(key)
		}
		return true
	})

	m.slotCopyCursor.Range(func(key, val any) bool {
		if ent, ok := val.(*slotCopyEntry); ok && now.After(ent.expiresAt) {
			m.slotCopyCursor.Delete(key)
		}
		return true
	})

	m.failoverOrder.Range(func(key, val any) bool {
		if ent, ok := val.(*failoverOrderEntry); ok {
			if now.After(ent.expiresAt) {
				m.failoverOrder.Delete(key)
			}
			return true
		}
		// Legacy: value was stored as []string without TTL; remove so next store uses failoverOrderEntry
		m.failoverOrder.Delete(key)
		return true
	})

}

// withHeldSession runs fn against s with s.mu held, or does nothing when s is
// nil. It does NOT touch LastAccess, so callers that want the access time
// refreshed set it in fn - making that write visible rather than an accident
// of the helper.
//
// Playback accounting takes the session a request holds rather than its id: a
// slot id outlives its session (a copy retry, a deferred-session replacement
// or an eviction puts a new one behind the same id), so a lookup by id from a
// request still finishing on the old session lands on the new one, ending,
// starting or validating playback that is not its own. On the old session the
// update is harmless: it is out of the map, so neither cleanup nor a
// replacement check sees it, and Start/End stay balanced on it.
func withHeldSession(s *Session, fn func(*Session)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

// noteClient records ip as seen at now. Close drops the clients map, and a
// request can still hold the session after it closed.
func (s *Session) noteClient(ip string, now time.Time) {
	if s.clients != nil {
		s.clients[ip] = now
	}
}

// hasRecentClientLocked reports a client seen within clientStaleTTL of now.
// Caller holds s.mu.
func (s *Session) hasRecentClientLocked(now time.Time) bool {
	for _, lastSeen := range s.clients {
		if now.Sub(lastSeen) <= clientStaleTTL {
			return true
		}
	}
	return false
}

// pruneStaleClients drops clients not seen within clientStaleTTL of now,
// except those with a serve still open. Caller holds s.mu.
func (s *Session) pruneStaleClients(now time.Time) {
	for ip, lastSeen := range s.clients {
		if now.Sub(lastSeen) > clientStaleTTL && s.servingClients[ip] == 0 {
			delete(s.clients, ip)
		}
	}
}

func (m *Manager) StartPlayback(sess *Session, ip string) {
	withHeldSession(sess, func(s *Session) {
		now := time.Now()
		if s.ActivePlays == 0 {
			s.PlaybackStartedAt = now
			// A new play reads from zero; a player reopening after a seek
			// (a client seen within the stale window) is the same play.
			if !s.hasRecentClientLocked(now) {
				s.playBytesBase = s.bytesRead.Load()
			}
		}
		s.ActivePlays++
		s.noteClient(ip, now)
		if s.clients != nil {
			if s.servingClients == nil {
				s.servingClients = make(map[string]int32)
			}
			s.servingClients[ip]++
		}
		s.LastAccess = now
	})
}

func (m *Manager) MarkPlaybackValidated(sess *Session) {
	withHeldSession(sess, func(s *Session) {
		now := time.Now()
		if s.PlaybackValidatedAt.IsZero() {
			s.PlaybackValidatedAt = now
		}
		// Validation leaves startup holds alone: each belongs to its own
		// request, which releases it itself.
		s.LastAccess = now
	})
}

// StartupHold is one request's playback startup on a session. While any is
// held, the session is in use: background verdicts and other requests' failed
// startups leave it alone.
type StartupHold struct {
	sess *Session
	once sync.Once
}

// Release ends the startup. Only the first call counts, so every path that
// may end it can call it without releasing another request's hold.
func (h *StartupHold) Release() {
	if h == nil {
		return
	}
	h.once.Do(func() {
		s := h.sess
		s.mu.Lock()
		defer s.mu.Unlock()
		s.LastAccess = time.Now()
		if s.playbackStarting > 0 {
			s.playbackStarting--
			return
		}
		// Close drops every hold; anywhere else this is an accounting bug.
		if s.ctx != nil && s.ctx.Err() == nil {
			logger.Warn("Playback startup released with none registered", "session", s.ID)
		}
	})
}

// BeginSessionStartup registers a playback startup on sess itself, or returns
// nil when sess is no longer the session its slot holds. The check and the
// registration happen under the manager lock, so a retirement either sees the
// hold or has already taken sess out of the slot — which nil reports.
func (m *Manager) BeginSessionStartup(sess *Session) *StartupHold {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if sess == nil || m.sessions[sess.ID] != sess {
		return nil
	}
	sess.mu.Lock()
	sess.playbackStarting++
	sess.LastAccess = time.Now()
	sess.mu.Unlock()
	return &StartupHold{sess: sess}
}

func (m *Manager) EndPlayback(sess *Session, ip string) {
	if sess == nil {
		return
	}
	var plays int32
	withHeldSession(sess, func(s *Session) {
		now := time.Now()
		if s.ActivePlays > 0 {
			s.ActivePlays--
		}
		if s.ActivePlays == 0 {
			s.PlaybackStartedAt = time.Time{}
			s.PlaybackEndedAt = now // so cleanup can evict session after PostPlaybackEvictTTL
		}
		if n := s.servingClients[ip]; n > 1 {
			s.servingClients[ip] = n - 1
		} else {
			delete(s.servingClients, ip)
		}
		s.noteClient(ip, now)
		s.LastAccess = now
		plays = s.ActivePlays
	})
	// The snapshot reports on the slot; a session replaced in it says nothing about it.
	if cur := m.PeekSession(sess.ID); plays == 0 && (cur == nil || cur == sess) {
		m.traceTeardownSnapshot("playback_ended", sess.ID)
	}
}

func (m *Manager) KeepAlive(sess *Session, ip string) {
	withHeldSession(sess, func(s *Session) {
		now := time.Now()
		s.LastAccess = now
		s.noteClient(ip, now)
	})
}

type ActiveSessionInfo struct {
	ID         string   `json:"id"`
	StreamName string   `json:"stream_name"`
	Title      string   `json:"title"`
	Clients    []string `json:"clients"`
	StartTime  string   `json:"start_time"`
	// StartedAt is the same instant as StartTime in full, for consumers that
	// need a date to compute with rather than a clock face to show. Proxy
	// entries have no start, so it is left out for them.
	StartedAt time.Time `json:"started_at,omitzero"`
	BytesRead int64     `json:"bytes_read"`
}

func (m *Manager) GetActiveSessions() []ActiveSessionInfo {
	logger.Trace("session GetActiveSessions start")
	m.mu.RLock()
	snapshot := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		snapshot = append(snapshot, s)
	}
	m.mu.RUnlock()

	m.lastActiveMu.Lock()
	defer m.lastActiveMu.Unlock()
	prev := m.lastActive

	var result []ActiveSessionInfo
	createdAt := make(map[string]time.Time)
	now := time.Now()
	for _, s := range snapshot {

		// TryLock so a busy session never stalls the stats collector. It is
		// reported as it was last time rather than vanishing for a tick.
		if !s.mu.TryLock() {
			if info, ok := prev[s.ID]; ok {
				info.BytesRead = s.BytesRead()
				result = append(result, info)
				createdAt[s.ID] = info.StartedAt
			}
			continue
		}

		s.pruneStaleClients(now)
		isActive := len(s.clients) > 0 && s.bytesRead.Load()-s.playBytesBase >= activeStreamMinBytes
		if isActive {
			clients := make([]string, 0, len(s.clients))
			for ip := range s.clients {
				clients = append(clients, ip)
			}
			sort.Strings(clients)
			title := "Unknown"
			if s.rel != nil && s.rel.Title != "" {
				title = s.rel.Title
			} else if s.nzbData != nil && len(s.nzbData.Files) > 0 {
				parts := strings.Split(fileutil.ExtractFilename(s.nzbData.Files[0].Subject), ".")
				if len(parts) > 1 {
					title = strings.Join(parts[:len(parts)-1], ".")
				} else {
					title = parts[0]
				}
			}
			result = append(result, ActiveSessionInfo{
				ID:         s.ID,
				StreamName: s.StreamName,
				Title:      title,
				Clients:    clients,
				StartTime:  s.CreatedAt.Format(time.Kitchen),
				StartedAt:  s.CreatedAt,
				BytesRead:  s.BytesRead(),
			})
			createdAt[s.ID] = s.CreatedAt
		}
		s.mu.Unlock()
	}
	// Oldest-first so entries keep their position in the dashboard list as sessions come and go.
	sort.Slice(result, func(i, j int) bool {
		ti, tj := createdAt[result[i].ID], createdAt[result[j].ID]
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return result[i].ID < result[j].ID
	})
	m.lastActive = make(map[string]ActiveSessionInfo, len(result))
	for _, info := range result {
		m.lastActive[info.ID] = info
	}
	logger.Trace("session GetActiveSessions done", "sessions", len(snapshot), "active", len(result))
	return result
}

// UsenetPool returns the pool sessions are currently cut from.
func (m *Manager) UsenetPool() *pool.Pool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.usenetPool
}

func (m *Manager) UpdateUsenetPool(up *pool.Pool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.usenetPool = up
}

func (m *Manager) SegmentFetcherForProviders(providerIDs []string) loader.SegmentFetcher {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.usenetPool == nil {
		return nil
	}
	subset := m.usenetPool.Subset(providerIDs)
	if subset == nil {
		return m.usenetPool
	}
	return subset
}

// SegmentFetcherForLease is SegmentFetcherForProviders with the caller's
// per-provider connection caps applied. leaseKey identifies whose budget the
// connections come out of, so every fetcher handed to one stream shares a
// single cap rather than getting a fresh allowance per session. A lease with no
// caps still gets its own view: the key is what attributes fetched bytes to the
// stream, and that holds whether or not the stream limits its connections.
func (m *Manager) SegmentFetcherForLease(leaseKey string, providerIDs []string, limits map[string]int) loader.SegmentFetcher {
	if leaseKey == "" {
		return m.SegmentFetcherForProviders(providerIDs)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.usenetPool == nil {
		return nil
	}
	subset := m.usenetPool.SubsetForLease(leaseKey, providerIDs, limits)
	if subset == nil {
		return m.usenetPool
	}
	return subset
}

func (m *Manager) ProviderHostsForProviders(providerIDs []string) []string {
	fetcher := m.SegmentFetcherForProviders(providerIDs)
	if fetcher == nil {
		return nil
	}
	if p, ok := fetcher.(*pool.Pool); ok {
		return p.ProviderHosts()
	}
	return nil
}

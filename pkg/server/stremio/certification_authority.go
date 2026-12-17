package stremio

import (
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"streamnzb/pkg/services/metadata/certification"
	"streamnzb/pkg/services/metadata/tmdb"
	"streamnzb/pkg/services/metadata/tvdb"
)

// The certification authority answers one question for the requests that must
// not list a title they cannot vouch for (a person's filmography): what is this
// title's certification, as (age, known)? It is owned by the Server, outside
// the runtime a settings reload replaces, and lives in memory only.
//
// What it guarantees, and how:
//
//   - One decision point. Reading the cache, joining a fetch and starting one
//     all happen under one lock, so a request that misses cannot start a second
//     fetch for a key another has just published, and a fetch publishes its
//     result under the same lock that its waiters re-read it under. A waiter
//     never uses the fetch's own answer: it uses whatever the authority holds
//     for the key when it wakes, and fails if that is nothing (removed,
//     expired, evicted, or retired with its source). A decision is therefore
//     never based on an entry the authority no longer stands behind.
//   - One fetch per key. Waiters for a key join one flight; flights for
//     different keys run side by side, up to certMaxFlights in all. At that
//     ceiling a new key fails closed (errCertificationBusy) rather than queue;
//     a key already in flight can still be joined. A caller whose context has
//     ended is refused inside the same lock, before it can join or start
//     anything, so cancellation can never leave a detached fetch behind.
//   - No ordering by time. Fetches of one key never overlap, so no response can
//     overwrite a newer one; nothing here compares timestamps or versions, and
//     a clock that moves cannot change which answer stands. Expiry reads the
//     monotonic clock.
//   - One source epoch. The authority numbers the sources the server has read
//     from, TMDB's together with TVDB's (whose anime ratings a filmography can
//     rest on, see sourceIdentity): its epoch advances at every actual change
//     of either (another account or endpoint, none at all, and back again), and is never reused, so a source
//     that left and came back is a new epoch, not the old one. Entries and
//     flights belong to the epoch they were read in. A request takes the epoch
//     together with its runtime snapshot and presents it at every step that
//     matters; a retired epoch is an error at each of them, and a request is
//     never moved onto a newer epoch, even one with the same account and
//     endpoint. A reload that keeps the source (a profile edit, an equivalent
//     client) keeps the epoch. The provider caches follow it: the TMDB and
//     TVDB answers a decision reads through them are kept under the epoch's
//     scope (scope), so an answer of a retired epoch, one that arrives after
//     the retirement included, is never read in another.
//   - Bounded work. A fetch has its own deadline (catalogRequestTimeout) and is
//     detached from every waiter: cancelling one does not stop the others, and
//     cancelling all leaves it to finish or time out. A fetch whose own
//     context has ended by the time it answers publishes nothing, whatever it
//     answered. Shutdown cancels every fetch and admits none.
//   - Only the answer is kept: (age, known) and when it expires, never a
//     stream's decision about it, so each stream applies its own cap and
//     AllowUnrated to the same entry. A failed or invalid answer is shared with
//     the waiters of its flight and kept by no one; "could not tell" is never
//     "unrated".
//
// The zero value is ready to use, which keeps the package's struct-literal
// Servers working.
type certAuthority struct {
	mu sync.Mutex

	life   context.Context // flights derive from it; cancelled by close
	stop   context.CancelFunc
	closed bool

	// sourceSet is true once a source has been registered (or adopted from the
	// first request). identity is the digest of the current source (""
	// when there is none) and epoch counts the sources: it advances at every
	// change of identity and never goes back.
	sourceSet bool
	identity  string
	epoch     uint64
	// nonce is random per authority, so an epoch's scope (see scope) is never
	// another's, in this process or after a restart.
	nonce string

	entries map[certKey]certEntry
	flights map[certKey]*certFlight
	active  int // fetches still running, retired ones included

	// Seams for tests; the zero values are the production ones.
	now           func() time.Time
	fetch         func(ctx context.Context, client *tmdb.Client, media string, id int) (age int, known bool, err error)
	maxEntries    int
	maxFlights    int
	timeout       time.Duration // a fetch's deadline; catalogRequestTimeout when zero
	afterWake     func()        // runs when a waiter has seen its flight finish, before it re-reads
	afterPrecheck func()        // runs after a lookup's first look at its context, before it asks for admission
}

// certKey is everything a title's normalized certification depends on: the
// source epoch it was read in, whether it is a movie or a series (the two
// number their ids separately), and the id. The endpoints take no other
// parameter, and the normalization (certification.Resolve) reads no
// configuration.
type certKey struct {
	epoch uint64
	media string // "movie" or "tv"
	id    int
}

type certEntry struct {
	age     int
	known   bool
	expires time.Time // monotonic
}

// certFlight is one fetch in progress. done is closed after err is set, under
// the authority's lock.
type certFlight struct {
	done     chan struct{}
	err      error
	cancel   context.CancelFunc
	retired  bool
	finished bool
}

// finish ends the flight for its waiters, once; the caller holds the lock. A
// flight retired by a source change or shutdown is finished at that moment,
// before its fetch has returned, so no waiter depends on the fetch noticing
// its cancellation.
func (f *certFlight) finish(err error) {
	if f.finished {
		return
	}
	f.finished, f.err = true, err
	close(f.done)
}

const (
	// certMaxFlights is the most certification fetches in flight in the
	// process: four requests' worth of the eight workers one filmography runs
	// (externalIDConcurrency). A home server has a few clients, and TMDB is
	// polite to a handful of parallel reads; the ceiling is what keeps a flood
	// of requests from becoming a flood of TMDB calls, and a miss over it fails
	// closed.
	certMaxFlights = 4 * externalIDConcurrency
	// certMaxEntries bounds memory: an entry is under a hundred bytes.
	certMaxEntries = 20000
	// certTTLKnown is how long a rating is kept. A rating of a released title
	// almost never changes, but a parental control should not lean on an hours-
	// old read longer than a working day, so it is not the day the generic
	// metadata cache keeps things.
	certTTLKnown = 12 * time.Hour
	// certTTLUnrated is how long "TMDB has no rating" is kept. That is the
	// answer that becomes wrong when a rating is added, and the one that lets a
	// title through where unrated ones are allowed, so it is re-asked sooner.
	certTTLUnrated = time.Hour
)

var (
	// errNoCertificationSource: the request has no TMDB client to read from.
	errNoCertificationSource = errors.New("no TMDB client to read a certification from")
	// errCertificationRetired: the TMDB source the request began under is gone.
	errCertificationRetired = errors.New("the TMDB source changed while a certification was being read")
	// errCertificationUnavailable: the answer a flight published is no longer
	// the authority's (expired, evicted) by the time its waiter looked.
	errCertificationUnavailable = errors.New("the certification read is no longer current")
	// errCertificationBusy: too many certification reads are in flight.
	errCertificationBusy = errors.New("too many certification reads in flight")
	// errCertificationClosed: the server is shutting down.
	errCertificationClosed = errors.New("the server is shutting down")
)

// epochFor is the epoch of the source client belongs to, for a request that is
// beginning with that client as its runtime snapshot. A server that nothing
// registered a source with (a bare Server literal) adopts the first client it
// is asked about.
func (a *certAuthority) epochFor(client *tmdb.Client, tv *tvdb.Client) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ensure()
	if !a.sourceSet {
		a.sourceSet, a.identity, a.epoch = true, sourceIdentity(client, tv), 1
	}
	return a.epoch
}

// check is nil while epoch is the authority's current epoch and the server is
// running, and says why not otherwise. A request calls it between its steps.
func (a *certAuthority) check(epoch uint64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.currentLocked(epoch)
}

func (a *certAuthority) currentLocked(epoch uint64) error {
	switch {
	case a.closed:
		return errCertificationClosed
	case epoch != a.epoch:
		return errCertificationRetired
	}
	return nil
}

// lookup is the certification of a title of the given media type ("movie" or
// "tv") from client's TMDB source, for a request that began in epoch: err is
// nil only for an answer the authority stands behind, and known is false then
// only for a title TMDB has no rating for. Anything else, a cancelled ctx or a
// retired epoch included, is an error with known false.
func (a *certAuthority) lookup(ctx context.Context, epoch uint64, client *tmdb.Client, media string, id int) (age int, known bool, err error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	if client == nil {
		return 0, false, errNoCertificationSource
	}
	if a.afterPrecheck != nil {
		a.afterPrecheck()
	}
	key, hit, flight, err := a.admit(ctx, epoch, client, media, id)
	if err != nil {
		return 0, false, err
	}
	if flight == nil {
		return hit.age, hit.known, nil
	}
	select {
	case <-flight.done:
	case <-ctx.Done():
		return 0, false, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	if flight.err != nil {
		return 0, false, flight.err
	}
	if a.afterWake != nil {
		a.afterWake()
	}
	// Not the flight's result: what the authority holds now.
	a.mu.Lock()
	defer a.mu.Unlock()
	entry, ok := a.entries[key]
	if !ok || a.currentLocked(key.epoch) != nil || !a.clock().Before(entry.expires) {
		return 0, false, errCertificationUnavailable
	}
	return entry.age, entry.known, nil
}

// admit is the decision point: under the lock it refuses a caller whose
// context has ended or whose epoch is retired, then answers from a live entry,
// joins the key's flight or starts one.
func (a *certAuthority) admit(ctx context.Context, epoch uint64, client *tmdb.Client, media string, id int) (key certKey, hit certEntry, flight *certFlight, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil { // checked where the flight would be reserved, not before it
		return key, hit, nil, err
	}
	if err := a.currentLocked(epoch); err != nil {
		return key, hit, nil, err
	}
	a.ensure()
	if !strings.HasPrefix(a.identity, client.Source()+"\x00") { // the TMDB part of sourceIdentity
		return key, hit, nil, errCertificationRetired
	}
	key = certKey{epoch: epoch, media: media, id: id}
	if entry, ok := a.entries[key]; ok {
		if a.clock().Before(entry.expires) {
			return key, entry, nil, nil
		}
		delete(a.entries, key)
	}
	if f, ok := a.flights[key]; ok {
		return key, hit, f, nil
	}
	if a.active >= a.flightLimit() {
		return key, hit, nil, errCertificationBusy
	}
	timeout := a.timeout
	if timeout <= 0 {
		timeout = catalogRequestTimeout
	}
	fctx, cancel := context.WithTimeout(a.life, timeout)
	f := &certFlight{done: make(chan struct{}), cancel: cancel}
	a.flights[key] = f
	a.active++
	go a.run(fctx, f, key, client)
	return key, hit, f, nil
}

// run is one flight: fetch, then publish and wake the waiters under one lock.
// Its slot is released here, once, whatever the outcome.
func (a *certAuthority) run(ctx context.Context, f *certFlight, key certKey, client *tmdb.Client) {
	defer f.cancel()
	fetch := a.fetch
	if fetch == nil {
		fetch = fetchCertification
	}
	age, known, err := fetch(ctx, client, key.media, key.id)

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.flights[key] == f {
		delete(a.flights, key)
	}
	a.active--
	switch {
	case f.retired || a.currentLocked(key.epoch) == errCertificationRetired:
		err = errCertificationRetired
	case a.closed:
		err = errCertificationClosed
	case ctx.Err() != nil:
		// The fetch's own deadline (or a cancellation) came before it was
		// published: whatever it answered, it answered too late to stand.
		err = ctx.Err()
	case err == nil:
		now := a.clock()
		ttl := certTTLKnown
		if !known {
			ttl = certTTLUnrated
		}
		a.store(key, certEntry{age: age, known: known, expires: now.Add(ttl)}, now)
	}
	f.finish(err)
}

// store inserts an entry within the bound: expired entries go first, then
// others (arbitrary ones, a tenth of the table, so the cost is amortized).
// Whatever is removed is simply asked for again; a removed entry authorizes
// nothing, since waiters re-read the map.
func (a *certAuthority) store(key certKey, entry certEntry, now time.Time) {
	limit := a.entryLimit()
	if _, replacing := a.entries[key]; !replacing && len(a.entries) >= limit {
		for k, e := range a.entries {
			if !now.Before(e.expires) {
				delete(a.entries, k)
			}
		}
		target := limit - max(1, limit/10) // room for this entry, and some slack
		for k := range a.entries {
			if len(a.entries) <= target {
				break
			}
			delete(a.entries, k)
		}
	}
	a.entries[key] = entry
}

// setSource tells the authority which TMDB source the server now reads from.
// The same source (an equivalent client, whatever else the reload changed)
// changes nothing; any other, or none, starts a new epoch: whatever was read in
// the old one is dropped, a read of it still running is cancelled and its
// waiters told, and no request of the old epoch can be answered again, even if
// the source later returns.
func (a *certAuthority) setSource(client *tmdb.Client, tv *tvdb.Client) {
	identity := sourceIdentity(client, tv)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ensure()
	if !a.sourceSet {
		a.sourceSet, a.identity, a.epoch = true, identity, 1
		return
	}
	if identity == a.identity {
		return
	}
	a.epoch++
	a.identity = identity
	clear(a.entries)
	for key, f := range a.flights {
		f.retired = true
		f.cancel()
		f.finish(errCertificationRetired)
		delete(a.flights, key)
	}
}

// close admits nothing more and cancels every fetch in progress; their
// waiters are told the server is shutting down.
func (a *certAuthority) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	if a.stop != nil {
		a.stop()
	}
	clear(a.entries)
	for key, f := range a.flights {
		f.finish(errCertificationClosed)
		delete(a.flights, key)
	}
}

// ensure makes the zero value usable. Callers hold the lock.
func (a *certAuthority) ensure() {
	if a.life == nil {
		a.life, a.stop = context.WithCancel(context.Background())
		a.nonce = rand.Text()
		a.entries = make(map[certKey]certEntry)
		a.flights = make(map[certKey]*certFlight)
	}
}

func (a *certAuthority) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *certAuthority) flightLimit() int {
	if a.maxFlights > 0 {
		return a.maxFlights
	}
	return certMaxFlights
}

func (a *certAuthority) entryLimit() int {
	if a.maxEntries > 0 {
		return a.maxEntries
	}
	return certMaxEntries
}

// fetchCertification reads one title's rating from TMDB, strictly and uncached,
// and normalizes it.
func fetchCertification(ctx context.Context, client *tmdb.Client, media string, id int) (age int, known bool, err error) {
	if media == "movie" {
		rd, err := client.FetchMovieCertifications(ctx, id)
		if err != nil {
			return 0, false, err
		}
		age, known = certification.Resolve(tmdbMovieCertEntries(rd))
		return age, known, nil
	}
	cr, err := client.FetchTVCertifications(ctx, id)
	if err != nil {
		return 0, false, err
	}
	age, known = certification.Resolve(tmdbTVCertEntries(cr))
	return age, known, nil
}

// sourceIdentity is the digest of the sources a decision can rest on: the
// TMDB source of every certification and the TVDB source of the anime ratings
// read when TVDB serves an anime's page. Either changing is a new epoch.
func sourceIdentity(client *tmdb.Client, tv *tvdb.Client) string {
	return client.Source() + "\x00" + tv.Source()
}

// scope is what the provider caches key the reads of epoch by
// (metacache.WithScope): what a request of one epoch read, or wrote after its
// epoch was retired, no request of another epoch reads, even with the same
// account and endpoint.
func (a *certAuthority) scope(epoch uint64) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ensure()
	return "/epoch-" + a.nonce + "-" + strconv.FormatUint(epoch, 10)
}

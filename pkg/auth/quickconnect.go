package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"
)

// Quick Connect lets a Jellyfin client sign in without typing a credential: the
// client asks for a six-digit code, shows it, and the dashboard admin enters it
// to hand that client one stream's sign-in. Everything here is in memory and
// short-lived — a request that is not redeemed within QuickConnectTTL of being
// made is gone, and a restart drops them all.
//
// The approving side and the redeeming side are different HTTP servers
// (pkg/server/api and pkg/server/jellyfin) that cannot import each other, so
// they share one *QuickConnect.
const (
	// QuickConnectTTL is how long a request lives, counted from the moment it
	// was made. Neither a lookup nor an approval extends it.
	QuickConnectTTL = 10 * time.Minute

	quickConnectMaxPending   = 256
	quickConnectCodeAttempts = 20
	// quickConnectFieldMax bounds each client-reported field, which comes from
	// an anonymous caller.
	quickConnectFieldMax = 128
	// Initiation is anonymous, so it is metered: per observed address and
	// across all of them, over a sliding minute.
	quickConnectPerSource = 10
	quickConnectPerMinute = 60
)

var (
	// ErrQuickConnectRate means initiations are arriving too fast.
	ErrQuickConnectRate = errors.New("too many Quick Connect requests")
	// ErrQuickConnectFull means no more requests can be held right now.
	ErrQuickConnectFull = errors.New("too many pending Quick Connect requests")
	// ErrQuickConnectNotPending means the request named is gone, was already
	// approved, or is not the request the caller looked at.
	ErrQuickConnectNotPending = errors.New("quick connect request is not pending")
)

// QuickConnectDevice is what a client says about itself in its authorization
// header. None of it is verified, so it is shown to the admin as a hint and
// never relied on.
type QuickConnectDevice struct {
	Client, Device, DeviceID, Version string
}

// QuickConnectRequest is a request as either side may see it. It holds neither
// the secret that redeems it nor the token it was approved for.
type QuickConnectRequest struct {
	// ID is random and independent of the secret. Approval names it, so a code
	// that expired and was handed to another device — or a request from before
	// a restart — cannot be approved by an admin who looked at the first one.
	ID       string
	Code     string
	Device   QuickConnectDevice
	Added    time.Time
	Approved bool
}

// Expires is when the request stops being usable.
func (r QuickConnectRequest) Expires() time.Time { return r.Added.Add(QuickConnectTTL) }

type quickConnectEntry struct {
	QuickConnectRequest
	secret string
	// token is the stream token as it was when the admin approved. Redeeming
	// hands it back to be checked again, so a token regenerated or a stream
	// deleted since cannot be signed in with.
	token string
}

type quickConnectInitiation struct {
	at     time.Time
	source string
}

// QuickConnect holds the pending requests. The zero value is ready to use.
type QuickConnect struct {
	mu      sync.Mutex
	now     func() time.Time
	newCode func() (string, error)
	// pending is keyed by code, which is what the admin types.
	pending map[string]*quickConnectEntry
	// recent is the initiations of the last minute; admission stops at
	// quickConnectPerMinute, so it never holds more.
	recent []quickConnectInitiation
}

func (q *QuickConnect) clock() time.Time {
	if q.now != nil {
		return q.now()
	}
	return time.Now()
}

func randomCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// clip bounds a client-reported field in bytes without leaving half a rune. The
// result is a copy: a substring would keep the whole header it was cut from alive.
func clip(s string) string {
	if len(s) > quickConnectFieldMax {
		s = s[:quickConnectFieldMax]
	}
	return strings.Clone(strings.ToValidUTF8(s, ""))
}

// pruneLocked forgets what has expired, so a stale request is never found.
func (q *QuickConnect) pruneLocked(now time.Time) {
	for code, e := range q.pending {
		if !now.Before(e.Expires()) {
			delete(q.pending, code)
		}
	}
	kept := q.recent[:0]
	for _, in := range q.recent {
		if now.Sub(in.at) < time.Minute {
			kept = append(kept, in)
		}
	}
	q.recent = kept
}

// bySecretLocked finds the request a secret belongs to. Every entry is
// compared, in constant time, so how long it takes says nothing about which
// one matched.
func (q *QuickConnect) bySecretLocked(secret string) *quickConnectEntry {
	var found *quickConnectEntry
	for _, e := range q.pending {
		if subtle.ConstantTimeCompare([]byte(e.secret), []byte(secret)) == 1 {
			found = e
		}
	}
	return found
}

// Initiate records a request from a client and returns the secret only that
// client holds. source is where the call came from, for the per-address limit.
func (q *QuickConnect) Initiate(device QuickConnectDevice, source string) (string, QuickConnectRequest, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.clock()
	q.pruneLocked(now)

	perSource := 0
	for _, in := range q.recent {
		if in.source == source {
			perSource++
		}
	}
	if perSource >= quickConnectPerSource || len(q.recent) >= quickConnectPerMinute {
		return "", QuickConnectRequest{}, ErrQuickConnectRate
	}
	q.recent = append(q.recent, quickConnectInitiation{at: now, source: source})
	if len(q.pending) >= quickConnectMaxPending {
		return "", QuickConnectRequest{}, ErrQuickConnectFull
	}

	newCode := q.newCode
	if newCode == nil {
		newCode = randomCode
	}
	code := ""
	for range quickConnectCodeAttempts {
		candidate, err := newCode()
		if err != nil {
			return "", QuickConnectRequest{}, fmt.Errorf("generate code: %w", err)
		}
		if _, taken := q.pending[candidate]; !taken {
			code = candidate
			break
		}
	}
	if code == "" {
		return "", QuickConnectRequest{}, ErrQuickConnectFull
	}
	secret, err := GenerateToken()
	if err != nil {
		return "", QuickConnectRequest{}, fmt.Errorf("generate secret: %w", err)
	}

	id, err := GenerateToken()
	if err != nil {
		return "", QuickConnectRequest{}, fmt.Errorf("generate request id: %w", err)
	}
	e := &quickConnectEntry{
		QuickConnectRequest: QuickConnectRequest{
			ID:   id,
			Code: code,
			Device: QuickConnectDevice{
				Client: clip(device.Client), Device: clip(device.Device),
				DeviceID: clip(device.DeviceID), Version: clip(device.Version),
			},
			Added: now,
		},
		secret: secret,
	}
	if q.pending == nil {
		q.pending = make(map[string]*quickConnectEntry)
	}
	q.pending[code] = e
	return secret, e.QuickConnectRequest, nil
}

// Status is the request a secret belongs to, for the client's poll. It
// changes nothing.
func (q *QuickConnect) Status(secret string) (QuickConnectRequest, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(q.clock())
	if e := q.bySecretLocked(secret); e != nil {
		return e.QuickConnectRequest, true
	}
	return QuickConnectRequest{}, false
}

// Pending is the request a code names, if it is still waiting for approval.
func (q *QuickConnect) Pending(code string) (QuickConnectRequest, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(q.clock())
	if e := q.pending[code]; e != nil && !e.Approved {
		return e.QuickConnectRequest, true
	}
	return QuickConnectRequest{}, false
}

// Approve hands the request the code names, and only if it is still the one
// with this id, the stream token. Of any number of concurrent approvals of one
// request, exactly one succeeds.
func (q *QuickConnect) Approve(code, id, token string) (QuickConnectRequest, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(q.clock())
	e := q.pending[code]
	if e == nil || e.ID != id || e.Approved || token == "" {
		return QuickConnectRequest{}, ErrQuickConnectNotPending
	}
	e.Approved, e.token = true, token
	return e.QuickConnectRequest, nil
}

// Redeem exchanges the secret of an approved request for the token it was
// approved with, once. A secret whose request is not approved yet is refused
// without touching it, so a client that asks too early can ask again.
func (q *QuickConnect) Redeem(secret string) (string, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(q.clock())
	e := q.bySecretLocked(secret)
	if e == nil || !e.Approved {
		return "", false
	}
	delete(q.pending, e.Code)
	return e.token, true
}

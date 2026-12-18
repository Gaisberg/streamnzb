package auth

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"
)

// clockedQuickConnect is a store on a clock the test moves.
func clockedQuickConnect() (*QuickConnect, *time.Time) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	return &QuickConnect{now: func() time.Time { return now }}, &now
}

func initiate(t *testing.T, q *QuickConnect, source string) (string, QuickConnectRequest) {
	t.Helper()
	secret, req, err := q.Initiate(QuickConnectDevice{Client: "Swiftfin", Device: "iPhone", DeviceID: "d1", Version: "1.0"}, source)
	if err != nil {
		t.Fatalf("Initiate: %v", err)
	}
	return secret, req
}

func TestQuickConnectIssuesCodeAndIndependentSecret(t *testing.T) {
	q, _ := clockedQuickConnect()
	secrets := map[string]bool{}
	ids := map[string]bool{}
	for i := range 20 {
		secret, req := initiate(t, q, fmt.Sprint("src", i))
		if len(req.Code) != 6 || strings.Trim(req.Code, "0123456789") != "" {
			t.Fatalf("code %q is not six digits", req.Code)
		}
		if len(secret) != 64 || strings.Trim(secret, "0123456789abcdef") != "" {
			t.Fatalf("secret %q is not 256 bits of hex", secret)
		}
		if secrets[secret] {
			t.Fatalf("secret %q repeats", secret)
		}
		secrets[secret] = true
		if ids[req.ID] {
			t.Fatalf("request id %q repeats", req.ID)
		}
		ids[req.ID] = true
		if req.Approved || len(req.ID) != 64 || req.ID == secret {
			t.Fatalf("fresh request: %+v", req)
		}
	}
	for range 2000 {
		code, err := randomCode()
		if err != nil || len(code) != 6 || strings.Trim(code, "0123456789") != "" {
			t.Fatalf("randomCode = %q, %v", code, err)
		}
	}
}

func TestQuickConnectCodeCollisionNeverOverwrites(t *testing.T) {
	q, _ := clockedQuickConnect()
	codes := []string{"111111", "111111", "111111", "222222"}
	q.newCode = func() (string, error) { c := codes[0]; codes = codes[1:]; return c, nil }

	firstSecret, first := initiate(t, q, "a")
	secondSecret, second := initiate(t, q, "b")
	if first.Code != "111111" || second.Code != "222222" {
		t.Fatalf("codes %q, %q", first.Code, second.Code)
	}
	if got, ok := q.Status(firstSecret); !ok || got.ID != first.ID {
		t.Fatalf("the first request was disturbed: %+v %v", got, ok)
	}
	if got, ok := q.Status(secondSecret); !ok || got.ID != second.ID {
		t.Fatalf("the second request is missing: %+v %v", got, ok)
	}

	// A code space that keeps colliding gives up after its attempts rather
	// than overwriting or looping.
	calls := 0
	q.newCode = func() (string, error) { calls++; return "222222", nil }
	if _, _, err := q.Initiate(QuickConnectDevice{}, "c"); !errors.Is(err, ErrQuickConnectFull) {
		t.Fatalf("exhausted code space: %v", err)
	}
	if calls != quickConnectCodeAttempts {
		t.Fatalf("tried %d codes, want %d", calls, quickConnectCodeAttempts)
	}
	if _, ok := q.Status(secondSecret); !ok {
		t.Fatal("a failed allocation removed a pending request")
	}
}

func TestQuickConnectExpiryIsFixedFromInitiation(t *testing.T) {
	q, now := clockedQuickConnect()
	secret, req := initiate(t, q, "a")
	if want := now.Add(QuickConnectTTL); !req.Expires().Equal(want) {
		t.Fatalf("expires %v, want %v", req.Expires(), want)
	}

	// Looking up and approving late in the window do not buy more time.
	*now = now.Add(QuickConnectTTL - 2*time.Minute)
	if _, ok := q.Pending(req.Code); !ok {
		t.Fatal("pending request not found inside its window")
	}
	if _, err := q.Approve(req.Code, req.ID, "tok"); err != nil {
		t.Fatalf("Approve inside the window: %v", err)
	}
	if _, ok := q.Status(secret); !ok {
		t.Fatal("status lost inside the window")
	}

	*now = now.Add(2*time.Minute - time.Nanosecond)
	if _, ok := q.Status(secret); !ok {
		t.Fatal("request expired a nanosecond early")
	}
	*now = now.Add(time.Nanosecond)
	if _, ok := q.Status(secret); ok {
		t.Fatal("request still there at its expiry")
	}
	if tok, ok := q.Redeem(secret); ok || tok != "" {
		t.Fatalf("an approved request was redeemed after it expired: %q", tok)
	}
	if _, ok := q.Pending(req.Code); ok {
		t.Fatal("expired code still pending")
	}
	if len(q.pending) != 0 {
		t.Fatalf("expired request kept in memory: %d", len(q.pending))
	}
}

func TestQuickConnectPendingIsBounded(t *testing.T) {
	q, now := clockedQuickConnect()
	// 256 requests spread over 8.5 minutes stay inside both rate limits.
	for i := range quickConnectMaxPending {
		initiate(t, q, fmt.Sprint("src", i))
		*now = now.Add(2 * time.Second)
	}
	if _, _, err := q.Initiate(QuickConnectDevice{}, "late"); !errors.Is(err, ErrQuickConnectFull) {
		t.Fatalf("257th request: %v", err)
	}
	if len(q.pending) != quickConnectMaxPending {
		t.Fatalf("%d pending", len(q.pending))
	}
	// Room comes back as the oldest expire.
	*now = now.Add(2 * time.Minute)
	if _, _, err := q.Initiate(QuickConnectDevice{}, "later"); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
	if len(q.pending) > quickConnectMaxPending {
		t.Fatalf("%d pending", len(q.pending))
	}
}

func TestQuickConnectInitiationRateLimits(t *testing.T) {
	q, now := clockedQuickConnect()
	for range quickConnectPerSource {
		initiate(t, q, "10.0.0.1")
	}
	if _, _, err := q.Initiate(QuickConnectDevice{}, "10.0.0.1"); !errors.Is(err, ErrQuickConnectRate) {
		t.Fatalf("11th request from one address: %v", err)
	}
	// Another address is unaffected, until the whole server is at its limit.
	for i := range quickConnectPerMinute - quickConnectPerSource {
		initiate(t, q, fmt.Sprint("10.0.1.", i))
	}
	if _, _, err := q.Initiate(QuickConnectDevice{}, "10.0.2.1"); !errors.Is(err, ErrQuickConnectRate) {
		t.Fatalf("61st request in a minute: %v", err)
	}
	if len(q.recent) > quickConnectPerMinute {
		t.Fatalf("rate window holds %d entries", len(q.recent))
	}
	// A refused request leaves nothing pending.
	if len(q.pending) != quickConnectPerMinute {
		t.Fatalf("%d pending, want %d", len(q.pending), quickConnectPerMinute)
	}

	*now = now.Add(time.Minute)
	initiate(t, q, "10.0.0.1")
	if len(q.recent) != 1 {
		t.Fatalf("the window did not slide: %d entries", len(q.recent))
	}
}

func TestQuickConnectApprovalIsBoundToTheRequestLookedAt(t *testing.T) {
	q, now := clockedQuickConnect()
	codes := []string{"123456", "123456"}
	q.newCode = func() (string, error) { c := codes[0]; codes = codes[1:]; return c, nil }

	_, a := initiate(t, q, "a")
	// a expires; the same code goes to another device.
	*now = now.Add(QuickConnectTTL)
	secretB, b := initiate(t, q, "b")
	if a.Code != b.Code || a.ID == b.ID {
		t.Fatalf("setup: %+v %+v", a, b)
	}

	if _, err := q.Approve(a.Code, a.ID, "tok"); !errors.Is(err, ErrQuickConnectNotPending) {
		t.Fatalf("approving the expired request's id: %v", err)
	}
	if _, err := q.Approve(b.Code, b.ID+"0", "tok"); !errors.Is(err, ErrQuickConnectNotPending) {
		t.Fatalf("approving with a wrong id: %v", err)
	}
	if _, err := q.Approve(b.Code, b.ID, ""); !errors.Is(err, ErrQuickConnectNotPending) {
		t.Fatalf("approving with no token: %v", err)
	}
	if tok, ok := q.Redeem(secretB); ok {
		t.Fatalf("device b redeemed a request nobody approved: %q", tok)
	}
	if _, err := q.Approve(b.Code, b.ID, "tok-b"); err != nil {
		t.Fatalf("approving b: %v", err)
	}
	// Once approved it is no longer pending, so it cannot be re-pointed.
	if _, ok := q.Pending(b.Code); ok {
		t.Fatal("an approved request is still offered for approval")
	}
	if _, err := q.Approve(b.Code, b.ID, "tok-other"); !errors.Is(err, ErrQuickConnectNotPending) {
		t.Fatalf("second approval: %v", err)
	}
	if tok, ok := q.Redeem(secretB); !ok || tok != "tok-b" {
		t.Fatalf("redeem = %q, %v", tok, ok)
	}
}

func TestQuickConnectConcurrentApprovalsHaveOneWinner(t *testing.T) {
	q, _ := clockedQuickConnect()
	_, req := initiate(t, q, "a")
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			if _, err := q.Approve(req.Code, req.ID, fmt.Sprint("tok", i)); err == nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d approvals succeeded", wins.Load())
	}
}

func TestQuickConnectRedeemIsSingleUse(t *testing.T) {
	q, _ := clockedQuickConnect()
	secret, req := initiate(t, q, "a")

	// Asking before approval neither succeeds nor spends the request.
	for range 3 {
		if tok, ok := q.Redeem(secret); ok || tok != "" {
			t.Fatalf("unapproved redeem: %q %v", tok, ok)
		}
	}
	if _, ok := q.Status(secret); !ok {
		t.Fatal("an unapproved redeem consumed the request")
	}
	if _, err := q.Approve(req.Code, req.ID, "tok"); err != nil {
		t.Fatal(err)
	}
	if st, _ := q.Status(secret); !st.Approved {
		t.Fatal("status does not show the approval")
	}

	var got atomic.Int32
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			if tok, ok := q.Redeem(secret); ok && tok == "tok" {
				got.Add(1)
			}
		})
	}
	wg.Wait()
	if got.Load() != 1 {
		t.Fatalf("%d redeems succeeded", got.Load())
	}
	if _, ok := q.Redeem(secret); ok {
		t.Fatal("replay succeeded")
	}
	if _, ok := q.Status(secret); ok {
		t.Fatal("a redeemed request is still there")
	}
}

func TestQuickConnectUnknownSecretsAreRefused(t *testing.T) {
	q, _ := clockedQuickConnect()
	secret, req := initiate(t, q, "a")
	if _, err := q.Approve(req.Code, req.ID, "tok"); err != nil {
		t.Fatal(err)
	}
	// The code is not the secret, and neither a prefix of the secret nor
	// nothing at all is.
	for _, guess := range []string{"", req.Code, secret[:63], secret + "0", strings.ToUpper(secret)} {
		if tok, ok := q.Redeem(guess); ok {
			t.Fatalf("redeemed with %q: %q", guess, tok)
		}
		if _, ok := q.Status(guess); ok {
			t.Fatalf("status for %q", guess)
		}
	}
	if _, ok := q.Redeem(secret); !ok {
		t.Fatal("the real secret stopped working after bad guesses")
	}
}

func TestQuickConnectBoundsDeviceMetadata(t *testing.T) {
	q, _ := clockedQuickConnect()
	long := strings.Repeat("é", 500) // two bytes a rune: 128 cuts mid-rune only if odd
	_, req, err := q.Initiate(QuickConnectDevice{
		Client: strings.Repeat("a", 5000), Device: long + "x", DeviceID: "\xff\xfe" + long, Version: "1.0",
	}, "a")
	if err != nil {
		t.Fatal(err)
	}
	for name, field := range map[string]string{"client": req.Device.Client, "device": req.Device.Device, "id": req.Device.DeviceID, "version": req.Device.Version} {
		if len(field) > quickConnectFieldMax || !utf8.ValidString(field) {
			t.Fatalf("%s: %d bytes, valid=%v", name, len(field), utf8.ValidString(field))
		}
	}
	if req.Device.Version != "1.0" || len(req.Device.Client) != quickConnectFieldMax {
		t.Fatalf("short and exact-bound fields changed: %+v", req.Device)
	}
	// The stored copy is bounded too, not just the returned one.
	if got, _ := q.Pending(req.Code); len(got.Device.Client) != quickConnectFieldMax {
		t.Fatalf("stored client is %d bytes", len(got.Device.Client))
	}
}

// The bound is on memory, not only on length: a clipped field must not be a
// substring of the header it came from.
func TestQuickConnectClipDoesNotPinTheOriginal(t *testing.T) {
	big := strings.Repeat("a", 1<<20)
	got := clip(big)
	if len(got) != quickConnectFieldMax || unsafe.StringData(got) == unsafe.StringData(big) {
		t.Fatalf("clip kept %d bytes, sharing the original's memory: %v", len(got), unsafe.StringData(got) == unsafe.StringData(big))
	}
}

// Request ids are random, not counted from one: a restart empties the store,
// and an id the admin was shown before it must not match the first request of
// the new run, even when the code comes up again.
func TestQuickConnectRequestIDsDoNotRepeatAfterARestart(t *testing.T) {
	sameCode := func() (string, error) { return "123456", nil }
	before, _ := clockedQuickConnect()
	before.newCode = sameCode
	_, shown := initiate(t, before, "a")

	after, _ := clockedQuickConnect() // the process restarted
	after.newCode = sameCode
	secret, fresh := initiate(t, after, "b")
	if shown.Code != fresh.Code || shown.ID == fresh.ID {
		t.Fatalf("setup: %+v %+v", shown, fresh)
	}
	if _, err := after.Approve(fresh.Code, shown.ID, "tok"); !errors.Is(err, ErrQuickConnectNotPending) {
		t.Fatalf("a request id from before the restart approved the new request: %v", err)
	}
	if _, ok := after.Redeem(secret); ok {
		t.Fatal("the new request was approved")
	}
	if _, err := after.Approve(fresh.Code, fresh.ID, "tok"); err != nil {
		t.Fatalf("its own id: %v", err)
	}
}

package nntp

import (
	"errors"
	"testing"
	"time"
)

func TestSaturationBackoffDoublesAndResets(t *testing.T) {
	p := &ClientPool{}
	if p.saturated() {
		t.Fatal("fresh pool must not be saturated")
	}
	p.noteConnectionLimit()
	if !p.saturated() || p.saturationBackoff != saturationBackoffMin {
		t.Fatalf("first refusal: saturated=%v backoff=%v", p.saturated(), p.saturationBackoff)
	}
	for i := 0; i < 10; i++ {
		p.noteConnectionLimit()
	}
	if p.saturationBackoff != saturationBackoffMax {
		t.Fatalf("backoff must cap at %v, got %v", saturationBackoffMax, p.saturationBackoff)
	}
	p.noteDialOK()
	if p.saturated() || p.saturationBackoff != 0 {
		t.Fatal("a successful dial must clear the backoff")
	}
	p.satMu.Lock()
	p.saturatedUntil = time.Now().Add(-time.Second)
	p.satMu.Unlock()
	if p.saturated() {
		t.Fatal("an elapsed backoff is over")
	}
}

func TestIPAddressCapIsAConnectionLimit(t *testing.T) {
	err := errors.New("502 (max number of simultaneous IP addresses reached: 2)")
	if !IsConnectionLimit(err) {
		t.Fatal("an IP-address cap must count as a connection limit")
	}
}

func TestSlowWaitLogIsRateLimited(t *testing.T) {
	p := &ClientPool{}
	p.logSlowWait("h", time.Second, "idle_client")
	for i := 0; i < 99; i++ {
		p.logSlowWait("h", time.Second, "idle_client")
	}
	if p.waitLogSuppressed != 99 {
		t.Fatalf("expected 99 suppressed within the window, got %d", p.waitLogSuppressed)
	}
	p.waitLogMu.Lock()
	p.waitLogAt = time.Now().Add(-slowWaitLogEvery)
	p.waitLogMu.Unlock()
	p.logSlowWait("h", time.Second, "idle_client")
	if p.waitLogSuppressed != 0 {
		t.Fatal("the next line after the window resets the count")
	}
}

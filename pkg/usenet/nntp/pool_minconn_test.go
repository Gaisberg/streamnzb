package nntp

import "testing"

// A non-positive connection count from a hand-edited config used to panic in
// make(chan, n) on every start; it becomes one connection instead.
func TestNewClientPoolClampsNonPositiveConnections(t *testing.T) {
	for _, n := range []int{-5, 0} {
		p := NewClientPool("news.example", 563, true, "u", "p", n)
		if p.maxConn != 1 {
			t.Errorf("maxConn %d became %d, want 1", n, p.maxConn)
		}
		p.Shutdown()
	}
}

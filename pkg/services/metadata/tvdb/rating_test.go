package tvdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"streamnzb/pkg/services/metadata/metacache"
)

// ratingStub serves /series/121361/extended with the body and status it is
// given, counting requests.
type ratingStub struct {
	body   atomic.Value
	status atomic.Int32
	calls  atomic.Int32
}

func (s *ratingStub) handler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/series/121361/extended" {
		http.NotFound(w, r)
		return
	}
	s.calls.Add(1)
	w.WriteHeader(int(s.status.Load()))
	_, _ = io.WriteString(w, s.body.Load().(string))
}

func series(fields string) string {
	return `{"status":"success","data":{"id":121361,"name":"Show"` + fields + `}}`
}

// A rating decision reads only complete records of the series asked for: no
// ratings (null or an empty list) is TVDB's "unrated", a 404 is "no such
// series", and every other way the answer can be missing, damaged or another
// record's is an error that is never cached.
func TestSeriesRatingIsReadStrictly(t *testing.T) {
	valid := map[string][]ContentRating{
		series(`,"contentRatings":[{"country":"usa","name":"TV-MA"}]`):                                        {{Name: "TV-MA", Country: "usa"}},
		series(`,"contentRatings":[{"country":"usa","name":"TV-14","id":1},{"country":"jpn","name":"R15+"}]`): {{Name: "TV-14", Country: "usa"}, {Name: "R15+", Country: "jpn"}},
		series(`,"contentRatings":[]`):   {},
		series(`,"contentRatings":null`): nil,
	}
	invalid := map[string]string{
		"no contentRatings":       series(``),
		"contentRatings object":   series(`,"contentRatings":{}`),
		"contentRatings string":   series(`,"contentRatings":"TV-MA"`),
		"rating not an object":    series(`,"contentRatings":["TV-MA"]`),
		"rating without name":     series(`,"contentRatings":[{"country":"usa"}]`),
		"rating without country":  series(`,"contentRatings":[{"name":"TV-MA"}]`),
		"rating name null":        series(`,"contentRatings":[{"country":"usa","name":null}]`),
		"rating name number":      series(`,"contentRatings":[{"country":"usa","name":17}]`),
		"another series":          `{"status":"success","data":{"id":5,"contentRatings":[]}}`,
		"id as string":            `{"status":"success","data":{"id":"121361","contentRatings":[]}}`,
		"no id":                   `{"status":"success","data":{"contentRatings":[]}}`,
		"status failure":          `{"status":"failure","data":{"id":121361,"contentRatings":[]}}`,
		"no status":               `{"data":{"id":121361,"contentRatings":[]}}`,
		"data null":               `{"status":"success","data":null}`,
		"no data":                 `{"status":"success"}`,
		"empty object":            `{}`,
		"duplicate contentRating": series(`,"contentRatings":[],"contentRatings":[{"country":"usa","name":"TV-MA"}]`),
		"invalid UTF-8":           series(",\"contentRatings\":[{\"country\":\"usa\",\"name\":\"TV-\xffMA\"}]"),
		"truncated":               series(`,"contentRatings":[{"country":"usa","name":"TV-MA"}]`)[:40],
		"trailing data":           series(`,"contentRatings":[]`) + `x`,
		"not an object":           `[]`,
		"empty body":              ``,
	}
	stub := &ratingStub{}
	stub.status.Store(http.StatusOK)
	c := newStubClient(t, stub.handler)
	ctx := context.Background()

	for name, raw := range invalid {
		stub.body.Store(raw)
		before := stub.calls.Load()
		if got, found, err := c.GetSeriesRating(ctx, "121361"); err == nil {
			t.Errorf("%s: answered %v (found %v)", name, got, found)
		}
		if stub.calls.Load() != before+1 {
			t.Fatalf("%s: %d requests (an invalid answer was cached)", name, stub.calls.Load()-before)
		}
	}
	for raw, want := range valid {
		stub.body.Store(raw)
		fresh := NewClient("test-key", c.dataDir)
		fresh.BaseURL = c.BaseURL
		got, found, err := fresh.GetSeriesRating(ctx, "121361")
		if err != nil || !found || !reflect.DeepEqual(got, want) && len(got)+len(want) != 0 {
			t.Errorf("%s: %v, %v, %v, want %v", raw, got, found, err, want)
		}
	}

	// TVDB answering that it has no such series is an answer, not a rating.
	stub.status.Store(http.StatusNotFound)
	if got, found, err := c.GetSeriesRating(ctx, "121361"); err != nil || found || got != nil {
		t.Fatalf("404: %v, %v, %v", got, found, err)
	}
	for _, code := range []int{http.StatusInternalServerError, http.StatusTooManyRequests} {
		stub.status.Store(int32(code))
		if got, _, err := c.GetSeriesRating(ctx, "121361"); err == nil {
			t.Errorf("status %d: answered %v", code, got)
		}
	}
	stub.status.Store(http.StatusOK)
	stub.body.Store(series(`,"contentRatings":[]`))
	ended, cancel := context.WithCancel(ctx)
	cancel()
	before := stub.calls.Load()
	if _, _, err := c.GetSeriesRating(ended, "121361"); err == nil || stub.calls.Load() != before {
		t.Fatal("an ended context was answered")
	}
	if _, _, err := NewClient("", c.dataDir).GetSeriesRating(ctx, "121361"); err == nil {
		t.Fatal("a client without a key answered")
	}
}

// The rating lives under its own key, bound to the client's source: the
// display read of the same record neither serves it nor, answering later,
// replaces it, and a client with another key or endpoint asks TVDB itself.
func TestSeriesRatingIsKeptApart(t *testing.T) {
	stub := &ratingStub{}
	stub.status.Store(http.StatusOK)
	base := newStubClient(t, stub.handler)
	cache := metacache.New(nil, "tvdb")
	client := func(key string) *Client {
		c := NewClientWithCache(key, base.dataDir, cache)
		c.BaseURL = base.BaseURL
		return c
	}
	c := client("test-key")
	ctx := context.Background()

	// A display read cached first does not answer the rating.
	stub.body.Store(series(`,"contentRatings":[{"country":"usa","name":"TV-G"}]`))
	if _, err := c.GetSeriesExtended("121361"); err != nil {
		t.Fatal(err)
	}
	stub.body.Store(series(`,"contentRatings":[{"country":"usa","name":"TV-MA"}]`))
	if got, _, err := c.GetSeriesRating(ctx, "121361"); err != nil || len(got) != 1 || got[0].Name != "TV-MA" || stub.calls.Load() != 2 {
		t.Fatalf("rating %v, %v, %d requests", got, err, stub.calls.Load())
	}
	// A display read written afterwards does not replace it.
	cache.Put("/series/121361/extended", []byte(series(`,"contentRatings":[{"country":"usa","name":"TV-G"}]`)), metadataCacheTTL)
	if got, _, err := c.GetSeriesRating(ctx, "121361"); err != nil || got[0].Name != "TV-MA" || stub.calls.Load() != 2 {
		t.Fatalf("after a display write: %v, %v, %d requests", got, err, stub.calls.Load())
	}
	// A damaged copy under the rating's own key is a miss: TVDB is asked.
	sum := sha256.Sum256([]byte(c.BaseURL + "\x00test-key"))
	cache.Put("rating/"+hex.EncodeToString(sum[:])+"/series/121361/extended", []byte(series(``)), metadataCacheTTL)
	if got, _, err := c.GetSeriesRating(ctx, "121361"); err != nil || got[0].Name != "TV-MA" || stub.calls.Load() != 3 {
		t.Fatalf("damaged cached copy: %v, %v, %d requests", got, err, stub.calls.Load())
	}
	// Another key is another source; the same one, rebuilt, is not.
	if _, _, err := client("other-key").GetSeriesRating(ctx, "121361"); err != nil || stub.calls.Load() != 4 {
		t.Fatalf("another key: %v, %d requests", err, stub.calls.Load())
	}
	if _, _, err := client("test-key").GetSeriesRating(ctx, "121361"); err != nil || stub.calls.Load() != 4 {
		t.Fatalf("same source rebuilt: %v, %d requests", err, stub.calls.Load())
	}
}

// loginStub is a TVDB stub whose /login runs hold first (with the request's
// context), counting logins; series 121361 is rated TV-PG.
func loginStub(t *testing.T, key string, hold func(ctx context.Context)) (*Client, *atomic.Int32) {
	t.Helper()
	var logins atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		logins.Add(1)
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a client that left only once the body is read
		if hold != nil {
			hold(r.Context())
		}
		_, _ = io.WriteString(w, `{"status":"success","data":{"token":"t"}}`)
	})
	mux.HandleFunc("/series/121361/extended", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, series(`,"contentRatings":[{"country":"usa","name":"TV-PG"}]`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	// A key of its own: no token another test persisted speaks for it.
	c := NewClient(key, newStubClient(t, http.NotFound).dataDir)
	c.BaseURL = server.URL
	return c, &logins
}

// A rating read's context bounds the login it needs: a login that does not
// answer ends with the request, which gets the context's error.
func TestSeriesRatingLoginEndsWithItsContext(t *testing.T) {
	var ended atomic.Bool
	c, logins := loginStub(t, fmt.Sprintf("login-ends-%d", time.Now().UnixNano()), func(ctx context.Context) {
		<-ctx.Done()
		ended.Store(true)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := c.GetSeriesRating(ctx, "121361"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want the deadline", err)
	}
	if time.Since(start) > 5*time.Second || logins.Load() != 1 {
		t.Fatalf("took %v, %d logins", time.Since(start), logins.Load())
	}
	deadline := time.Now().Add(5 * time.Second)
	for !ended.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !ended.Load() {
		t.Fatal("the login request outlived the context")
	}
}

// A request waiting for another's login gives up when its context ends,
// sending nothing; the login it waited for still serves everyone after, one
// token shared by the ctx-bound reads and the legacy reads alike.
func TestTokenWaitEndsWithItsContext(t *testing.T) {
	release := make(chan struct{})
	arrived := make(chan struct{}, 4)
	c, logins := loginStub(t, fmt.Sprintf("token-wait-%d", time.Now().UnixNano()), func(context.Context) {
		arrived <- struct{}{}
		<-release
	})
	first := make(chan error, 1)
	go func() {
		_, _, err := c.GetSeriesRating(context.Background(), "121361")
		first <- err
	}()
	<-arrived // the first read is logging in, holding the token lock
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	// Another series: its rating has its own key lock, so the wait is the token's.
	if _, _, err := c.GetSeriesRating(ctx, "999"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting read: %v, want the deadline", err)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetSeriesExtended("121361"); err != nil {
		t.Fatal(err)
	}
	if logins.Load() != 1 {
		t.Fatalf("%d logins, want 1 shared token", logins.Load())
	}
}

package indexer

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ErrRateLimited marks a failure caused by an indexer refusing to serve us
// right now — a local quota that is already exhausted, a newznab 201 quota
// error, or an HTTP 429/503 from the indexer itself. It says nothing about the
// release that was being fetched, so callers must treat it as temporary:
// failing over is fine, recording a durable bad-release verdict is not.
//
// Callers check this with errors.Is rather than matching on message text,
// because the same condition arrives phrased half a dozen different ways
// depending on which layer noticed it.
var ErrRateLimited = errors.New("indexer rate limited")

// ErrAuthFailed marks an indexer refusing us for who we are rather than for
// what we asked: a rejected API key, a revoked login, an account whose
// subscription ended. Unlike ErrRateLimited it does not pass with time, so it
// is the one indexer failure allowed to park the indexer until a human or a
// probe says otherwise.
//
// Only definitive rejections may carry it. A timeout or a 5xx says nothing
// about the account and must stay unwrapped, or one bad afternoon on the
// indexer's side would retire a perfectly good API key.
var ErrAuthFailed = errors.New("indexer authentication failed")

// ErrFunctionUnsupported marks an API function a backend has no equivalent for.
var ErrFunctionUnsupported = errors.New("indexer does not support this function")

// errIndexerBlocked marks an indexer sitting out because its credentials were
// already rejected. It carries ErrAuthFailed, the reason it is blocked.
var errIndexerBlocked = fmt.Errorf("indexer blocked by health state: %w", ErrAuthFailed)

// UpstreamError keeps how an indexer refused a request — its HTTP status, its
// newznab error code and how long it asked us to wait — for callers that relay
// the refusal rather than only react to it. Err still carries the sentinels
// above.
type UpstreamError struct {
	StatusCode int
	Code       int
	RetryAfter time.Duration
	Err        error
}

func (e *UpstreamError) Error() string { return e.Err.Error() }
func (e *UpstreamError) Unwrap() error { return e.Err }

// NewUpstreamError wraps err with the HTTP status and headers it arrived with,
// keeping a newznab error code err already carries.
func NewUpstreamError(status int, h http.Header, err error) error {
	wrapped := &UpstreamError{StatusCode: status, Err: err}
	var inner *UpstreamError
	if errors.As(err, &inner) {
		wrapped.Code = inner.Code
	}
	if d, ok := parseRetryAfter(h.Get("Retry-After"), time.Now()); ok {
		wrapped.RetryAfter = d
	}
	return wrapped
}

// FanOutError reports that every indexer asked failed. A partial failure is
// not one: the others' results still stand.
type FanOutError struct {
	Failures []IndexerFailure
}

type IndexerFailure struct {
	Indexer string
	Err     error
}

func (e *FanOutError) Error() string {
	parts := make([]string, len(e.Failures))
	for i, f := range e.Failures {
		parts[i] = f.Indexer + ": " + f.Err.Error()
	}
	return "all indexers failed: " + strings.Join(parts, "; ")
}

func (e *FanOutError) Unwrap() []error {
	errs := make([]error, len(e.Failures))
	for i, f := range e.Failures {
		errs[i] = f.Err
	}
	return errs
}

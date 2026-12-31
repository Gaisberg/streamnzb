package newznab

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"streamnzb/pkg/indexer"
)

// requestKind is what a failed request was after, which decides how much of the
// indexer's refusal means anything to the client.
type requestKind int

const (
	searchRequest requestKind = iota
	itemRequest
	grabRequest
)

// failure is an indexer's refusal in the terms this endpoint answers with.
type failure struct {
	status      int
	code        int
	description string
	retryAfter  time.Duration
}

// classifyFailure relays what a client can act on — come back later, or gone
// for good — and folds the rest into a bad gateway. The error's own text never
// reaches the client: it can quote an upstream URL with an API key in it.
func classifyFailure(err error, kind requestKind) failure {
	var fanOut *indexer.FanOutError
	if errors.As(err, &fanOut) {
		return classifyFanOut(fanOut, kind)
	}

	var upstream indexer.UpstreamError
	var typed *indexer.UpstreamError
	if errors.As(err, &typed) {
		upstream = *typed
	}
	limited := errors.Is(err, indexer.ErrRateLimited)
	unsupported := errors.Is(err, indexer.ErrFunctionUnsupported) ||
		upstream.Code == errNoSuchFunction || upstream.Code == errFunctionUnavailable
	switch {
	// The app reads a 201 as a spent quota (see newznab.Client); 500 and 501
	// are the codes the spec gives for one.
	case upstream.StatusCode == http.StatusTooManyRequests,
		limited && upstream.Code != 0,
		upstream.Code == errRequestLimit, upstream.Code == errDownloadLimit,
		limited && upstream.StatusCode == 0:
		if kind == grabRequest {
			return failure{http.StatusTooManyRequests, errDownloadLimit, "Download limit reached", upstream.RetryAfter}
		}
		return failure{http.StatusTooManyRequests, errRequestLimit, "Request limit reached", upstream.RetryAfter}
	case unsupported:
		return failure{status: http.StatusBadRequest, code: errNoSuchFunction, description: "Function not supported by the indexer"}
	// A search names no item that could be missing: a 404 there is a wrong
	// indexer URL.
	case kind == searchRequest && upstream.StatusCode != http.StatusServiceUnavailable:
		return failure{status: http.StatusBadGateway, code: errUnknownError, description: "Indexer request failed"}
	case upstream.StatusCode == http.StatusGone:
		return failure{status: http.StatusGone, code: errNoSuchItem, description: "No such item"}
	case upstream.StatusCode == http.StatusNotFound, upstream.Code >= 300 && upstream.Code <= 399:
		return failure{status: http.StatusNotFound, code: errNoSuchItem, description: "No such item"}
	case upstream.StatusCode == http.StatusServiceUnavailable:
		return failure{http.StatusServiceUnavailable, errUnknownError, "Indexer unavailable", upstream.RetryAfter}
	default:
		return failure{status: http.StatusBadGateway, code: errUnknownError, description: "Indexer request failed"}
	}
}

// classifyFanOut answers for a whole fan-out: with the shared reason when every
// indexer refused alike, and as a plain failure when they did not. An indexer
// that lacks the function has no say if another one has it.
func classifyFanOut(err *indexer.FanOutError, kind requestKind) failure {
	var shared failure
	var names []string
	mixed := false
	for _, f := range err.Failures {
		names = append(names, f.Indexer)
		next := classifyFailure(f.Err, kind)
		switch {
		case shared.status == 0 || shared.code == errNoSuchFunction:
			shared = next
		case next.code == errNoSuchFunction:
		case next.status != shared.status:
			mixed = true
		case next.retryAfter > 0 && (shared.retryAfter == 0 || next.retryAfter < shared.retryAfter):
			// The first one back is worth asking again.
			shared.retryAfter = next.retryAfter
		}
	}
	if mixed || shared.status == 0 {
		shared = failure{status: http.StatusBadGateway, code: errUnknownError, description: "Indexer request failed"}
	}
	if len(names) > 0 && shared.code == errUnknownError {
		shared.description += " (" + strings.Join(names, ", ") + ")"
	}
	return shared
}

func (s *Server) writeFailure(w http.ResponseWriter, r *http.Request, f failure) {
	if f.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(f.retryAfter.Seconds()))))
	}
	s.writeError(w, r, f.status, f.code, f.description)
}

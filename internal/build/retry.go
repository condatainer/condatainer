package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
)

// retryWaits is the pause before each retry of a failed download, replaceable by tests.
//   - A fetch ends after this many retries in a row that got no body byte.
var retryWaits = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second}

// retryJitter is the share of a wait added or taken at random, so machines that failed together do not return together.
const retryJitter = 0.25

// errShortBody marks a body that ended before the length the server advertised.
var errShortBody = errors.New("body ended early")

// httpStatusError is an HTTP answer that is not a success.
type httpStatusError struct {
	Code int
	// RetryAfter is the wait the server asked for, or 0 when it gave none or gave a date.
	RetryAfter time.Duration
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("HTTP %d", e.Code) }

// statusError is the httpStatusError of resp.
func statusError(resp *http.Response) *httpStatusError {
	e := &httpStatusError{Code: resp.StatusCode}
	if seconds, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && seconds > 0 {
		e.RetryAfter = time.Duration(seconds) * time.Second
	}
	return e
}

// transient reports whether a further try of the same download may pass.
//   - It is a refused or reset connection, a timeout, a temporary DNS failure, a body that ended early, an idle stall, HTTP 429 and 5xx.
//   - Any other HTTP status, a bad link and a failed write are not.
func transient(err error) bool {
	var status *httpStatusError
	var dns *net.DNSError
	var netErr net.Error
	switch {
	case err == nil:
		return false
	case errors.As(err, &status):
		return status.Code == http.StatusTooManyRequests || status.Code >= 500
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.ECONNABORTED),
		errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF),
		errors.Is(err, utils.ErrIdleTimeout), errors.Is(err, utils.ErrConnectTimeout), errors.Is(err, errShortBody):
		return true
	case errors.As(err, &dns):
		return dns.IsTemporary || dns.IsTimeout
	case errors.As(err, &netErr):
		return netErr.Timeout()
	}
	return false
}

// retrying is what a retry callback is told: the failure, the wait before the next attempt, and where that stands.
type retrying struct {
	Err  error
	Wait time.Duration
	// Retry is the number of this retry, out of Of, counting only retries in a row that got no byte.
	Retry, Of int
	// Progressed reports that the failed attempt got at least one body byte.
	Progressed bool
}

// retry runs attempt until it succeeds, fails in a way that transient refuses, or fails retryWaits times in a row.
//   - attempt reports whether it got at least one body byte. That attempt does not count against the retries, and the next wait is the first again.
//   - A wait is the next of retryWaits, jittered, or the Retry-After of a 429 or 503 when it is no longer than the longest wait.
//   - A fetch that gave up after more than one attempt says how many were made.
//   - Cancelling ctx ends a wait and returns its error.
//   - onRetry, when set, is called before each wait.
func retry(ctx context.Context, attempt func() (progressed bool, err error), onRetry func(retrying)) error {
	waits := retryWaits
	failed := 0 // retries in a row that got no byte
	for n := 1; ; n++ {
		progressed, err := attempt()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || !transient(err) || len(waits) == 0 || (!progressed && failed >= len(waits)) {
			if n > 1 && ctx.Err() == nil && transient(err) {
				err = fmt.Errorf("%w (after %d attempts)", err, n)
			}
			return err
		}
		base := waits[0]
		if progressed {
			failed = 0
		} else {
			base = waits[failed]
			failed++
		}
		wait := jitter(base)
		var status *httpStatusError
		if errors.As(err, &status) && status.RetryAfter > 0 && status.RetryAfter <= waits[len(waits)-1] {
			wait = status.RetryAfter
		}
		if onRetry != nil {
			onRetry(retrying{Err: err, Wait: wait, Retry: max(failed, 1), Of: len(waits), Progressed: progressed})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// jitter is d with up to retryJitter of it added or taken.
func jitter(d time.Duration) time.Duration {
	return d + time.Duration((rand.Float64()*2-1)*retryJitter*float64(d))
}

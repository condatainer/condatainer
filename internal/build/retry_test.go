package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
)

// setRetryWaits sets the waits of the test, restored when it ends.
func setRetryWaits(t *testing.T, waits ...time.Duration) {
	t.Helper()
	old := retryWaits
	retryWaits = waits
	t.Cleanup(func() { retryWaits = old })
}

func noWaits(n int) []time.Duration { return make([]time.Duration, n) }

func TestTransient(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"refused", fmt.Errorf("dial: %w", syscall.ECONNREFUSED), true},
		{"reset", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, true},
		{"body ended", fmt.Errorf("failed to write file: %w", io.ErrUnexpectedEOF), true},
		{"stalled", fmt.Errorf("%w for 1m0s", utils.ErrIdleTimeout), true},
		{"no connection", fmt.Errorf("%w within 10s", utils.ErrConnectTimeout), true},
		{"short", fmt.Errorf("%w: received 1 bytes, expected 2", errShortBody), true},
		{"temporary DNS", &net.DNSError{IsTemporary: true}, true},
		{"missing host", &net.DNSError{IsNotFound: true}, false},
		{"429", &httpStatusError{Code: 429}, true},
		{"503", fmt.Errorf("failed to download: %w", &httpStatusError{Code: 503}), true},
		{"404", &httpStatusError{Code: 404}, false},
		{"403", &httpStatusError{Code: 403}, false},
		{"no space", syscall.ENOSPC, false},
		{"nil", nil, false},
	} {
		if got := transient(tc.err); got != tc.want {
			t.Errorf("%s: Transient = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Six attempts, the last failure named with their number.
func TestRetryGivesUpAfterTheWaits(t *testing.T) {
	setRetryWaits(t, noWaits(5)...)
	var tries, told int
	err := retry(context.Background(), func() (bool, error) {
		tries++
		return false, syscall.ECONNREFUSED
	}, func(r retrying) {
		told++
		if r.Retry != told || r.Of != 5 {
			t.Errorf("retry %d told as %d of %d", told, r.Retry, r.Of)
		}
	})
	if tries != 6 || told != 5 {
		t.Errorf("%d attempts and %d retries, want 6 and 5", tries, told)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) || !strings.HasSuffix(err.Error(), "(after 6 attempts)") {
		t.Errorf("error = %v", err)
	}
}

// An attempt that got a byte does not use up a retry, and the wait is the first again.
func TestRetryProgressDoesNotCount(t *testing.T) {
	setRetryWaits(t, 10*time.Millisecond, 20*time.Millisecond)
	tries := 0
	var waits []time.Duration
	err := retry(context.Background(), func() (bool, error) {
		tries++
		if tries < 8 {
			return true, io.ErrUnexpectedEOF
		}
		return false, nil
	}, func(r retrying) { waits = append(waits, r.Wait) })
	if err != nil || tries != 8 {
		t.Fatalf("Retry = %v after %d attempts, want success after 8", err, tries)
	}
	for _, w := range waits {
		if w > 13*time.Millisecond {
			t.Errorf("a wait after progress was %s, want the first wait", w)
		}
	}
}

func TestRetryDoesNotRepeatAnAnswerThatWillNotChange(t *testing.T) {
	setRetryWaits(t, noWaits(5)...)
	for _, code := range []int{403, 404} {
		tries := 0
		err := retry(context.Background(), func() (bool, error) {
			tries++
			return false, &httpStatusError{Code: code}
		}, nil)
		if tries != 1 || err == nil || strings.Contains(err.Error(), "attempts") {
			t.Errorf("HTTP %d: %d attempts, error %v; want one attempt", code, tries, err)
		}
	}
}

// Retry-After is the wait when it is no longer than the longest wait, and a longer one is ignored.
func TestRetryHonorsRetryAfter(t *testing.T) {
	setRetryWaits(t, time.Millisecond, 2*time.Second)
	for _, tc := range []struct {
		after time.Duration
		want  func(time.Duration) bool
	}{
		{time.Second, func(w time.Duration) bool { return w == time.Second }},
		{time.Minute, func(w time.Duration) bool { return w < 100*time.Millisecond }},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		var got time.Duration
		retry(ctx, func() (bool, error) { //nolint:errcheck
			return false, &httpStatusError{Code: 429, RetryAfter: tc.after}
		}, func(r retrying) { got = r.Wait; cancel() })
		if !tc.want(got) {
			t.Errorf("Retry-After %s: waited %s", tc.after, got)
		}
	}
}

func TestRetryEndsAWaitWhenCancelled(t *testing.T) {
	setRetryWaits(t, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	err := retry(ctx, func() (bool, error) { return false, syscall.ECONNREFUSED },
		func(retrying) { cancel() })
	if !errors.Is(err, context.Canceled) || time.Since(start) > time.Minute {
		t.Errorf("Retry = %v after %s, want the context error at once", err, time.Since(start))
	}
}

func TestStatusErrorReadsRetryAfterSeconds(t *testing.T) {
	for header, want := range map[string]time.Duration{"7": 7 * time.Second, "Wed, 21 Oct 2026 07:28:00 GMT": 0, "": 0, "-3": 0} {
		resp := &http.Response{StatusCode: 503, Header: http.Header{"Retry-After": {header}}}
		if got := statusError(resp).RetryAfter; got != want {
			t.Errorf("Retry-After %q = %s, want %s", header, got, want)
		}
	}
}

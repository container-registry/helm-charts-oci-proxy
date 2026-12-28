package prewarm

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	// maxRetryAfter is the longest wait a worker sits out. A registry that
	// asks for more is left alone until a chart names the image again.
	maxRetryAfter = time.Minute
	// throttleAttempts bounds the requests sent for one that is throttled.
	throttleAttempts = 3
)

// retryStatusCodes are retried by the registry client, which knows nothing of
// Retry-After. 429 and 503 are left to throttleTransport.
var retryStatusCodes = []int{
	http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout,
	499, 522,
}

// throttleTransport repeats a request answered 429 or 503 after the time the
// registry asks for in Retry-After. It serves the requests of one image.
type throttleTransport struct {
	next   http.RoundTripper
	sleep  func(context.Context, time.Duration) error
	jitter func(time.Duration) time.Duration

	mu sync.Mutex
	// stopped are the hosts that asked for a longer wait than maxRetryAfter.
	stopped map[string]time.Duration
}

func newThrottleTransport(next http.RoundTripper) *throttleTransport {
	return &throttleTransport{next: next, sleep: sleepContext, jitter: func(d time.Duration) time.Duration {
		return rand.N(d/10 + 1)
	}}
}

func (t *throttleTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	wait, stopped := t.stopped[r.URL.Host]
	t.mu.Unlock()
	if stopped {
		return nil, fmt.Errorf("not requested, %s asked to wait %s (Retry-After)", r.URL.Host, wait.Round(time.Second))
	}
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		res, err := t.next.RoundTrip(r)
		if err != nil || res.StatusCode != http.StatusTooManyRequests && res.StatusCode != http.StatusServiceUnavailable {
			return res, err
		}
		wait := retryAfter(res.Header.Get("Retry-After"), time.Now())
		if wait > maxRetryAfter {
			t.mu.Lock()
			if t.stopped == nil {
				t.stopped = map[string]time.Duration{}
			}
			t.stopped[r.URL.Host] = wait
			t.mu.Unlock()
			return res, nil
		}
		if attempt == throttleAttempts || r.Method != http.MethodGet && r.Method != http.MethodHead {
			return res, nil
		}
		// Read to its end, the connection is used again.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		_ = res.Body.Close()
		wait = max(wait, backoff)
		if err := t.sleep(r.Context(), min(wait+t.jitter(wait), maxRetryAfter)); err != nil {
			return nil, err
		}
		backoff *= 3
	}
}

// retryAfter reads the header, seconds or an HTTP date, and returns 0 when it
// is missing, unreadable or in the past.
func retryAfter(header string, now time.Time) time.Duration {
	if at, err := http.ParseTime(header); err == nil {
		return max(at.Sub(now), 0)
	}
	// ParseInt returns the maximum for a number that is too large.
	const most = int64(24 * time.Hour / time.Second)
	s, _ := strconv.ParseInt(header, 10, 64)
	return time.Duration(max(min(s, most), 0)) * time.Second
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

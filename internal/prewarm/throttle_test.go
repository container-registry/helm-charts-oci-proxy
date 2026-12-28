package prewarm

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
)

type answer struct {
	status     int
	retryAfter string
}

// throttled runs one request against the answers and returns the final status,
// the number of requests sent and the waits between them.
func throttled(t *testing.T, tr *throttleTransport, method string, answers ...answer) (status, sent int, waits []time.Duration, err error) {
	t.Helper()
	tr.jitter = func(time.Duration) time.Duration { return 0 }
	tr.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	tr.next = roundTrip(func(*http.Request) (*http.Response, error) {
		a := answers[min(sent, len(answers)-1)]
		sent++
		h := http.Header{}
		if a.retryAfter != "" {
			h.Set("Retry-After", a.retryAfter)
		}
		return &http.Response{StatusCode: a.status, Header: h, Body: http.NoBody}, nil
	})
	res, err := tr.RoundTrip(httptest.NewRequest(method, "https://r.example.com/v2/x", nil))
	if res != nil {
		status = res.StatusCode
	}
	return status, sent, waits, err
}

func TestThrottle(t *testing.T) {
	ok := answer{status: 200}
	for _, tc := range []struct {
		name    string
		method  string
		answers []answer
		status  int
		waits   []time.Duration
	}{
		{"seconds", "GET", []answer{{429, "7"}, ok}, 200, []time.Duration{7 * time.Second}},
		{"503", "HEAD", []answer{{503, "7"}, ok}, 200, []time.Duration{7 * time.Second}},
		{"no header", "GET", []answer{{429, ""}}, 429, []time.Duration{time.Second, 3 * time.Second}},
		{"shorter than the backoff", "GET", []answer{{429, "0"}, {429, "1"}, ok}, 200, []time.Duration{time.Second, 3 * time.Second}},
		{"unreadable", "GET", []answer{{429, "soon"}, {429, "-5"}, ok}, 200, []time.Duration{time.Second, 3 * time.Second}},
		{"date in the past", "GET", []answer{{429, "Wed, 21 Oct 2015 07:28:00 GMT"}, ok}, 200, []time.Duration{time.Second}},
		{"always", "GET", []answer{{429, "60"}}, 429, []time.Duration{time.Minute, time.Minute}},
		{"too long", "GET", []answer{{429, "61"}}, 429, nil},
		{"overflowing", "GET", []answer{{429, "99999999999999999999999"}}, 429, nil},
		{"not a retry status", "GET", []answer{{500, "7"}}, 500, nil},
		{"POST", "POST", []answer{{429, "7"}}, 429, nil},
	} {
		status, sent, waits, err := throttled(t, &throttleTransport{}, tc.method, tc.answers...)
		if err != nil || status != tc.status || !slices.Equal(waits, tc.waits) || sent != len(tc.waits)+1 {
			t.Errorf("%s: status %d, %d requests, waits %v, %v; want %d, %v", tc.name, status, sent, waits, err, tc.status, tc.waits)
		}
	}
}

func TestThrottle_Date(t *testing.T) {
	at := time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)
	_, _, waits, _ := throttled(t, &throttleTransport{}, "GET", answer{429, at}, answer{status: 200})
	if len(waits) != 1 || waits[0] < 25*time.Second || waits[0] > 30*time.Second {
		t.Errorf("waits %v", waits)
	}
}

// A date less than a second ahead of a whole one is not cut to it.
func TestRetryAfter_DateIsNotRoundedDown(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if got := retryAfter(at.Format(http.TimeFormat), at.Add(-1400*time.Millisecond)); got < 1400*time.Millisecond {
		t.Errorf("waits %v, want at least 1.4s", got)
	}
}

func TestThrottle_JitterStaysWithinTheLimit(t *testing.T) {
	var waits []time.Duration
	tr := newThrottleTransport(roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"60"}}, Body: http.NoBody}, nil
	}))
	tr.jitter = func(d time.Duration) time.Duration { return d / 10 }
	tr.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	if _, err := tr.RoundTrip(httptest.NewRequest("GET", "https://r.example.com/v2/x", nil)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(waits, []time.Duration{maxRetryAfter, maxRetryAfter}) {
		t.Errorf("waits %v, want at most %v", waits, maxRetryAfter)
	}
}

// After a wait that is too long to sit out, the rest of the image is not
// requested from the host either.
func TestThrottle_StopsAfterALongWait(t *testing.T) {
	tr := &throttleTransport{}
	_, _, _, _ = throttled(t, tr, "GET", answer{429, "3600"})
	_, sent, _, err := throttled(t, tr, "GET", answer{status: 200})
	if sent != 0 || err == nil || !strings.Contains(err.Error(), "Retry-After") {
		t.Errorf("%d requests, %v", sent, err)
	}
}

func TestThrottle_EndsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	start := time.Now()
	if err := sleepContext(ctx, time.Minute); !errors.Is(err, context.Canceled) || time.Since(start) > 10*time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
}

// The registry client retries on its own; the two must not multiply.
func TestPrewarmThrottled(t *testing.T) {
	for _, tc := range []struct {
		status, requests int
		header           string
	}{{429, 1, "3600"}, {503, 3, ""}} {
		reg, host := newTestRegistry(t)
		seedImage(t, host+"/proxy/app:1", 1)
		reg.status = map[string]int{"/v2/proxy/app/manifests/1": tc.status}
		reg.retryAfter = tc.header
		reg.reset()
		if !warmWith(t, Config{Log: log.New(io.Discard, "", 0)}, images.Rewritten{To: host + "/proxy/app:1"}) {
			t.Errorf("%d: pre-warming succeeded", tc.status)
		}
		if got := len(reg.requests()); got != tc.requests {
			t.Errorf("%d: %d requests, want %d", tc.status, got, tc.requests)
		}
	}
}

package manifest

import (
	"net/http"
	"testing"
	"time"
)

// An expired version is prepared again on the next request. When the upstream
// fails, the version keeps being served from its expired record until the
// cleanup removes it, as before versions were prepared again on expiry, and
// the upstream is asked again only after INDEX_ERROR_CACHE_TTL.
func TestExpiredVersion_UpstreamErrorServesStale(t *testing.T) {
	f := newStreamFixture(t)
	f.m.config.CacheTTL = 20 * time.Millisecond
	f.m.config.IndexErrorCacheTTL = time.Hour
	first, _ := f.manifest(t, "")
	f.status.Store(http.StatusInternalServerError)
	time.Sleep(30 * time.Millisecond)
	for i := range 3 {
		rec, err := getManifest(t, f.m, f.repo)
		if err != nil {
			t.Fatalf("request %d after a failed refresh: %v", i, err)
		}
		if got := rec.Header().Get("Docker-Content-Digest"); got != first {
			t.Fatalf("request %d served %s, want the expired %s", i, got, first)
		}
	}
	if n := f.downloads.Load(); n != 2 {
		t.Errorf("%d downloads, want 2: one refresh, then none until INDEX_ERROR_CACHE_TTL", n)
	}

	// The upstream recovers: after the retry delay the version is refreshed.
	f.m.config.IndexErrorCacheTTL = 0
	f.status.Store(0)
	f.m.mu.Lock()
	for _, r := range f.m.records[f.repo] {
		r.retry = time.Time{}
	}
	f.m.mu.Unlock()
	if _, err := getManifest(t, f.m, f.repo); err != nil {
		t.Fatal(err)
	}
	if n := f.downloads.Load(); n != 3 {
		t.Errorf("%d downloads after the retry delay, want 3", n)
	}
}

// Without INDEX_ERROR_CACHE_TTL every request after a failed refresh tries
// the upstream again, but is still served the expired record.
func TestExpiredVersion_UpstreamErrorServesStaleWithoutErrorCache(t *testing.T) {
	f := newStreamFixture(t)
	f.m.config.CacheTTL = 20 * time.Millisecond
	f.m.config.IndexErrorCacheTTL = 0
	first, _ := f.manifest(t, "")
	f.status.Store(http.StatusBadGateway)
	time.Sleep(30 * time.Millisecond)
	rec, err := getManifest(t, f.m, f.repo)
	if err != nil {
		t.Fatalf("after a failed refresh: %v", err)
	}
	if got := rec.Header().Get("Docker-Content-Digest"); got != first {
		t.Fatalf("served %s, want the expired %s", got, first)
	}
}

// A version the upstream no longer has is gone: the 404 replaces the expired
// record instead of serving it.
func TestExpiredVersion_UpstreamNotFoundIsNotFound(t *testing.T) {
	f := newStreamFixture(t)
	f.m.config.CacheTTL = 20 * time.Millisecond
	f.m.config.IndexErrorCacheTTL = time.Hour
	f.manifest(t, "")
	f.status.Store(http.StatusNotFound)
	time.Sleep(30 * time.Millisecond)
	for i := range 2 {
		_, err := getManifest(t, f.m, f.repo)
		if err == nil || regStatus(t, err) != http.StatusNotFound {
			t.Fatalf("request %d: %v, want 404", i, err)
		}
	}
	if n := f.downloads.Load(); n != 2 {
		t.Errorf("%d downloads, want 2: the 404 is cached", n)
	}
}

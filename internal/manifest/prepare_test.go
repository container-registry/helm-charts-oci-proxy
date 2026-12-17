package manifest

import (
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
)

type syncMapCache struct {
	mu sync.Mutex
	m  map[interface{}]interface{}
}

func (c *syncMapCache) SetWithTTL(k, v interface{}, _ int64, _ time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[k] = v
	return true
}

func (c *syncMapCache) Get(k interface{}) (interface{}, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	return v, ok
}

// twoVersionServer serves an index with demo 1.0.0 and 2.0.0; tgz handles
// every tarball request.
func twoVersionServer(t *testing.T, cache Cache, tgz http.HandlerFunc) (*Manifests, string) {
	t.Helper()
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/index.yaml", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `apiVersion: v1
entries:
  demo:
    - apiVersion: v2
      name: demo
      version: 2.0.0
      urls: [%[1]s/demo-2.0.0.tgz]
    - apiVersion: v2
      name: demo
      version: 1.0.0
      urls: [%[1]s/demo-1.0.0.tgz]
`, srv.URL)
	})
	mux.HandleFunc("/demo-1.0.0.tgz", tgz)
	mux.HandleFunc("/demo-2.0.0.tgz", tgz)
	srv = httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	m := NewManifests(t.Context(), Config{IndexErrorCacheTTL: time.Minute}, cache, log.New(os.Stdout, "test-", log.LstdFlags))
	m.httpClient = srv.Client()
	return m, strings.TrimPrefix(srv.URL, "https://") + "/demo"
}

func getVersion(t *testing.T, m *Manifests, repo, version string) error {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v2/"+repo+"/manifests/"+version, nil)
	return m.Handle(rec, req)
}

// A sweep sends many requests for the same version at once; they must share
// one upstream download instead of each preparing the chart.
func TestPrepare_ConcurrentSameVersionDownloadsOnce(t *testing.T) {
	tgz := chartTarball(t, "demo", "1.0.0")
	var downloads atomic.Int32
	m, repo := twoVersionServer(t, nopCache{}, func(w http.ResponseWriter, _ *http.Request) {
		downloads.Add(1)
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write(tgz)
	})
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := getVersion(t, m, repo, "1.0.0"); err != nil {
				t.Errorf("GET: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := downloads.Load(); n != 1 {
		t.Errorf("%d tarball downloads for 20 concurrent requests, want 1", n)
	}
}

// Before, one global lock serialised every manifest request, so a slow
// upstream for one version stalled all others.
func TestPrepare_DifferentVersionsRunInParallel(t *testing.T) {
	tgz := chartTarball(t, "demo", "1.0.0")
	var arrived atomic.Int32
	both := make(chan struct{})
	m, repo := twoVersionServer(t, nopCache{}, func(w http.ResponseWriter, _ *http.Request) {
		if arrived.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
			_, _ = w.Write(tgz)
		case <-time.After(2 * time.Second):
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	var wg sync.WaitGroup
	for _, v := range []string{"1.0.0", "2.0.0"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := getVersion(t, m, repo, v); err != nil {
				t.Errorf("GET %s: %v (versions were not prepared in parallel)", v, err)
			}
		}()
	}
	wg.Wait()
}

// A missing version is answered from the error cache instead of reaching the
// upstream on every request of a sweep.
func TestPrepare_FailureIsCached(t *testing.T) {
	var downloads atomic.Int32
	m, repo := twoVersionServer(t, &syncMapCache{m: map[interface{}]interface{}{}}, func(w http.ResponseWriter, _ *http.Request) {
		downloads.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	for range 3 {
		if err := getVersion(t, m, repo, "1.0.0"); err == nil {
			t.Fatal("expected 404")
		}
	}
	if n := downloads.Load(); n != 1 {
		t.Errorf("%d tarball downloads for 3 requests of a missing version, want 1", n)
	}
}

// Only a definitive 404 or 403 is remembered; an upstream that failed once
// must be asked again on the next request.
func TestPrepare_TransientFailureIsRetried(t *testing.T) {
	tgz := chartTarball(t, "demo", "1.0.0")
	var downloads atomic.Int32
	m, repo := twoVersionServer(t, &syncMapCache{m: map[interface{}]interface{}{}}, func(w http.ResponseWriter, _ *http.Request) {
		if downloads.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(tgz)
	})
	if err := getVersion(t, m, repo, "1.0.0"); err == nil {
		t.Fatal("expected the first request to fail")
	}
	if err := getVersion(t, m, repo, "1.0.0"); err != nil {
		t.Fatalf("second request: %v (a transient failure was cached)", err)
	}
}

// Each preparation holds an upstream connection, so a sweep over many versions must not
// start them all at once.
func TestPrepare_ConcurrencyIsBounded(t *testing.T) {
	tgz := chartTarball(t, "demo", "1.0.0")
	var inflight, peak atomic.Int32
	m, repo := twoVersionServer(t, nopCache{}, func(w http.ResponseWriter, _ *http.Request) {
		n := inflight.Add(1)
		defer inflight.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(100 * time.Millisecond)
		_, _ = w.Write(tgz)
	})
	m.slots = make(chan struct{}, 1)
	var wg sync.WaitGroup
	for _, v := range []string{"1.0.0", "2.0.0"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := getVersion(t, m, repo, v); err != nil {
				t.Errorf("GET %s: %v", v, err)
			}
		}()
	}
	wg.Wait()
	if p := peak.Load(); p != 1 {
		t.Errorf("%d tarball downloads ran at once, want 1", p)
	}
}

// A version constraint resolves to a concrete version that is stored under
// that version, so the requested name never appears; the 404 must be cached
// instead of downloading the chart on every request.
func TestPrepare_ConstraintTargetIsNotRedownloaded(t *testing.T) {
	tgz := chartTarball(t, "demo", "1.0.0")
	var downloads atomic.Int32
	m, repo := twoVersionServer(t, nopCache{}, func(w http.ResponseWriter, _ *http.Request) {
		downloads.Add(1)
		_, _ = w.Write(tgz)
	})
	for range 3 {
		_ = getVersion(t, m, repo, "1.0")
	}
	if n := downloads.Load(); n != 1 {
		t.Errorf("%d tarball downloads for 3 requests of a constraint, want 1", n)
	}
}

// panickingCache panics on the flight goroutine, where index lookups run.
type panickingCache struct{}

func (panickingCache) SetWithTTL(_, _ interface{}, _ int64, _ time.Duration) bool { return false }
func (panickingCache) Get(_ interface{}) (interface{}, bool)                      { panic("cache failure") }

// singleflight re-panics on a goroutine of its own, which would take down the
// whole process instead of failing one request.
func TestPrepare_PanicFailsTheRequestOnly(t *testing.T) {
	m, repo := twoVersionServer(t, panickingCache{}, func(w http.ResponseWriter, _ *http.Request) {})
	if err := getVersion(t, m, repo, "1.0.0"); err == nil {
		t.Fatal("expected an error from a panicking preparation")
	}
}

// Versions of a repository that publish the same tarball share its layer;
// expiring one of them must not stop serving the layer for the other.
func TestCleanup_KeepsBlobsOfLiveManifests(t *testing.T) {
	m := newTestManifests(t, Config{CacheTTL: time.Minute})
	data := []byte("chart layer")
	d := digest.FromBytes(data)
	layer := func() *blob { return &blob{digest: d, size: int64(len(data)), urls: []string{"https://u/x.tgz"}} }
	old := time.Now().Add(-time.Second)
	m.insert("r/demo", &record{layer: layer(), expires: old}, "sha256:abc", "1.0.0")
	m.insert("r/demo", &record{layer: layer(), expires: time.Now().Add(time.Minute)}, "sha256:def", "1.0.1")

	m.cleanup()
	if _, ok := m.findBlob("r/demo", d); !ok {
		t.Fatal("layer of a live manifest is no longer served")
	}
	if names := m.names("r/demo"); len(names) != 2 {
		t.Errorf("names after the first cleanup = %v, want the live version's two keys", names)
	}

	m.mu.Lock()
	m.records["r/demo"]["1.0.1"].expires = old
	m.mu.Unlock()
	m.cleanup()
	if _, ok := m.findBlob("r/demo", d); ok {
		t.Error("layer still served after every manifest referencing it expired")
	}
	if names := m.names("r/demo"); len(names) != 0 {
		t.Errorf("expired manifests still listed: %v", names)
	}
}

// A sweep of missing versions with the failure cache full must not scan every
// record on each insert, and a manifest insert never scans.
func TestStore_ExpiryScanIsAmortised(t *testing.T) {
	m := newTestManifests(t, Config{IndexErrorCacheTTL: time.Hour})
	for i := range maxFailures {
		m.fail("r/demo", fmt.Sprint("f", i), resultNotFound("r/demo", "x"))
	}
	before := recordExpireScans.Value()
	start := time.Now()
	for i := range 1000 {
		m.fail("r/demo", fmt.Sprint("g", i), resultNotFound("r/demo", "x"))
		m.insert("r/demo", &record{expires: time.Now().Add(time.Hour)}, fmt.Sprint("v", i))
	}
	if limit := 1 + int64(time.Since(start)/expireInterval); recordExpireScans.Value()-before > limit {
		t.Errorf("%d expiry scans for 2000 inserts, want at most %d", recordExpireScans.Value()-before, limit)
	}
	if m.failures > maxFailures {
		t.Errorf("%d failures cached, bound is %d", m.failures, maxFailures)
	}
}

// A failure for a key that already holds a prepared chart is dropped; the
// digest must not answer 404 for a chart that was stored under it.
func TestStore_FailureNeverReplacesManifest(t *testing.T) {
	m := newTestManifests(t, Config{IndexErrorCacheTTL: time.Hour})
	m.insert("r/demo", &record{digest: "sha256:abc", expires: time.Now().Add(time.Hour)}, "sha256:abc", "1.0.0")
	m.fail("r/demo", "sha256:abc", resultNotFound("r/demo", "sha256:abc"))
	if r := m.lookup("r/demo", "sha256:abc"); r == nil || r.err != nil {
		t.Fatalf("lookup after a failure for a stored digest = %+v, want the manifest", r)
	}
	if m.failures != 0 {
		t.Errorf("%d failures counted, want 0", m.failures)
	}
}

// A version whose record expired is prepared again; when that answers 404,
// the failure must be cached, or every request repeats the upstream work
// until the cleanup removes the expired record. A digest keeps resolving.
func TestStore_FailureReplacesExpiredVersion(t *testing.T) {
	m := newTestManifests(t, Config{IndexErrorCacheTTL: time.Hour})
	m.insert("r/demo", &record{digest: "sha256:abc", expires: time.Now().Add(-time.Second)}, "sha256:abc", "1.0.0")
	m.fail("r/demo", "1.0.0", resultNotFound("r/demo", "1.0.0"))
	m.fail("r/demo", "sha256:abc", resultNotFound("r/demo", "sha256:abc"))
	if rerr := m.failed("r/demo", "1.0.0"); rerr == nil {
		t.Error("the 404 for an expired version was not cached")
	}
	if r := m.lookup("r/demo", "sha256:abc"); r == nil || r.err != nil {
		t.Errorf("digest lookup = %+v, want the expired manifest until cleanup", r)
	}
	if m.failures != 1 {
		t.Errorf("%d failures counted, want 1", m.failures)
	}
}

// Prepared charts do not count against the failure budget: with the map full
// of manifests, a 404 is still remembered and a sweep does not reach the
// upstream on every request.
func TestStore_FailuresStayCachedUnderManifestLoad(t *testing.T) {
	m := newTestManifests(t, Config{IndexErrorCacheTTL: time.Hour})
	for i := range maxFailures {
		m.insert("r/demo", &record{expires: time.Now().Add(time.Hour)}, fmt.Sprint("sha256:", i), fmt.Sprint("v", i))
	}
	m.fail("r/demo", "missing", resultNotFound("r/demo", "missing"))
	if m.failed("r/demo", "missing") == nil {
		t.Fatal("a 404 was not cached while prepared charts fill the map")
	}
}

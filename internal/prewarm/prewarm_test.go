package prewarm

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// testRegistry records requests to an in-memory registry. With user set it
// demands basic auth, the way a registry without a token service does.
type testRegistry struct {
	backend http.Handler
	user    string
	delay   time.Duration
	// notFound paths are answered 404 and still recorded.
	notFound map[string]bool
	// status paths are answered with that status and still recorded.
	status map[string]int
	// retryAfter is the Retry-After header of a status answer.
	retryAfter string

	mu       sync.Mutex
	reqs     []string
	auths    []string
	inflight int
	peak     int
}

func (r *testRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if r.user != "" {
		if u, _, ok := req.BasicAuth(); !ok || u != r.user {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	r.mu.Lock()
	r.inflight++
	r.peak = max(r.peak, r.inflight)
	r.mu.Unlock()
	time.Sleep(r.delay)
	if s := r.status[req.URL.Path]; s != 0 {
		if r.retryAfter != "" {
			w.Header().Set("Retry-After", r.retryAfter)
		}
		w.WriteHeader(s)
	} else if r.notFound[req.URL.Path] {
		w.WriteHeader(http.StatusNotFound)
	} else {
		r.backend.ServeHTTP(w, req)
	}
	r.mu.Lock()
	r.inflight--
	if req.URL.Path != "/v2/" {
		r.reqs = append(r.reqs, req.Method+" "+req.URL.Path)
		r.auths = append(r.auths, req.Header.Get("Authorization"))
	}
	r.mu.Unlock()
}

func (r *testRegistry) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.reqs...)
}

func (r *testRegistry) reset() {
	r.mu.Lock()
	r.reqs, r.auths, r.peak = nil, nil, 0
	r.mu.Unlock()
}

func newTestRegistry(t *testing.T) (*testRegistry, string) {
	r := &testRegistry{backend: registry.New(registry.Logger(log.New(io.Discard, "", 0)))}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return r, strings.TrimPrefix(srv.URL, "http://")
}

// seedImage pushes an image, or an index of platforms images, and returns the
// digests of the manifest, the platform manifests and all blobs.
func seedImage(t *testing.T, ref string, platforms int) (top string, children, blobs []string) {
	t.Helper()
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	imgBlobs := func(img v1.Image) {
		cfg, _ := img.ConfigName()
		blobs = append(blobs, cfg.String())
		layers, _ := img.Layers()
		for _, l := range layers {
			d, _ := l.Digest()
			blobs = append(blobs, d.String())
		}
	}
	if platforms <= 1 {
		img, _ := random.Image(64, 1)
		imgBlobs(img)
		if err := remote.Write(r, img); err != nil {
			t.Fatal(err)
		}
		d, _ := img.Digest()
		return d.String(), nil, blobs
	}
	var idx v1.ImageIndex = mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
	for range platforms {
		img, _ := random.Image(64, 1)
		imgBlobs(img)
		d, _ := img.Digest()
		children = append(children, d.String())
		idx = mutate.AppendManifests(idx, mutate.IndexAddendum{Add: img})
	}
	if err := remote.WriteIndex(r, idx); err != nil {
		t.Fatal(err)
	}
	d, _ := idx.Digest()
	return d.String(), children, blobs
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func contains(reqs []string, want ...string) bool {
	set := map[string]bool{}
	for _, r := range reqs {
		set[r] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

func TestPrewarmIndexPlatformsNoBlobsAnonymous(t *testing.T) {
	reg, host := newTestRegistry(t)
	_, children, blobs := seedImage(t, host+"/proxy/app:v1", 2)
	reg.reset()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := New(ctx, Config{Concurrency: 2, Log: log.New(io.Discard, "", 0)})
	before := prewarmRequests.Value()
	p.Enqueue([]images.Rewritten{{From: "quay.io/app:v1", To: host + "/proxy/app:v1"}, {From: "quay.io/app:v1", To: host + "/proxy/app:v1"}})
	want := []string{"GET /v2/proxy/app/manifests/v1"}
	for _, c := range children {
		want = append(want, "GET /v2/proxy/app/manifests/"+c)
	}
	waitFor(t, "manifest requests", func() bool { return contains(reg.requests(), want...) })
	time.Sleep(100 * time.Millisecond)
	n := 0
	for _, r := range reg.requests() {
		if r == "GET /v2/proxy/app/manifests/v1" {
			n++
		}
		for _, b := range blobs {
			if strings.HasSuffix(r, b) {
				t.Errorf("blob requested without PREWARM_BLOBS: %s", r)
			}
		}
	}
	if n != 1 {
		t.Errorf("tag requested %d times, want 1", n)
	}
	for _, a := range reg.auths {
		if a != "" {
			t.Errorf("anonymous target got Authorization %q", a)
		}
	}
	if got := prewarmRequests.Value() - before; got != 1 {
		t.Errorf("prewarm_requests grew by %d, want 1", got)
	}
}

func TestPrewarmBlobsAuthAndDigest(t *testing.T) {
	reg, host := newTestRegistry(t)
	_, _, blobs := seedImage(t, host+"/proxy/app:v1", 1)
	digestOnly, _, _ := seedImage(t, host+"/proxy/pinned:x", 1)
	reg.user = "robot$x"
	reg.reset()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := New(ctx, Config{Concurrency: 1, Blobs: true, Log: log.New(io.Discard, "", 0),
		Registry: func(h string) Access {
			if h == host {
				return Access{Auth: &authn.Basic{Username: "robot$x", Password: "s"}}
			}
			return Access{Auth: authn.Anonymous}
		}})
	p.Enqueue([]images.Rewritten{
		{To: host + "/proxy/app:v1"},
		{To: host + "/proxy/pinned@" + digestOnly},
	})
	want := []string{"GET /v2/proxy/app/manifests/v1", "GET /v2/proxy/pinned/manifests/" + digestOnly}
	for _, b := range blobs {
		want = append(want, "GET /v2/proxy/app/blobs/"+b)
	}
	waitFor(t, "manifest and blob requests", func() bool { return contains(reg.requests(), want...) })
}

func TestPrewarmConcurrencyAndFailures(t *testing.T) {
	reg, host := newTestRegistry(t)
	var refs []images.Rewritten
	for i := range 6 {
		seedImage(t, fmt.Sprintf("%s/proxy/app%d:v1", host, i), 1)
		refs = append(refs, images.Rewritten{To: fmt.Sprintf("%s/proxy/app%d:v1", host, i)})
	}
	refs = append(refs, images.Rewritten{To: host + "/proxy/missing:v1"})
	reg.delay = 50 * time.Millisecond
	reg.reset()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := New(ctx, Config{Concurrency: 2, Log: log.New(io.Discard, "", 0)})
	failures := prewarmFailures.Value()
	p.Enqueue(refs)
	waitFor(t, "all references", func() bool { return prewarmFailures.Value() == failures+1 && len(reg.requests()) >= 7 })
	reg.mu.Lock()
	peak := reg.peak
	reg.mu.Unlock()
	if peak > 2 {
		t.Errorf("%d requests at once, want at most 2", peak)
	}
}

// A platform that fails must not keep the others of the index from being
// warmed.
func TestPrewarmFailingPlatformDoesNotStopTheOthers(t *testing.T) {
	reg, host := newTestRegistry(t)
	_, children, blobs := seedImage(t, host+"/proxy/app:v1", 3)
	reg.notFound = map[string]bool{"/v2/proxy/app/manifests/" + children[0]: true}
	reg.reset()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := New(ctx, Config{Concurrency: 1, Blobs: true, Log: log.New(io.Discard, "", 0)})
	failures := prewarmFailures.Value()
	p.Enqueue([]images.Rewritten{{To: host + "/proxy/app:v1"}})
	waitFor(t, "the failure", func() bool { return prewarmFailures.Value() == failures+1 })
	want := []string{"GET /v2/proxy/app/manifests/" + children[1], "GET /v2/proxy/app/manifests/" + children[2]}
	// seedImage lists two blobs per image: config, then its one layer.
	for _, b := range blobs[2:] {
		want = append(want, "GET /v2/proxy/app/blobs/"+b)
	}
	waitFor(t, "the other platforms", func() bool { return contains(reg.requests(), want...) })
}

// A failed reference is not recorded as warmed, so the next Enqueue retries
// it instead of skipping it for warmedFor.
func TestPrewarmFailureIsRetried(t *testing.T) {
	reg, host := newTestRegistry(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := New(ctx, Config{Concurrency: 1, Log: log.New(io.Discard, "", 0)})
	failures := prewarmFailures.Value()
	missing := []images.Rewritten{{To: host + "/proxy/missing:v1"}}
	p.Enqueue(missing)
	waitFor(t, "the first failure", func() bool { return prewarmFailures.Value() == failures+1 })
	waitFor(t, "the reference to leave pending", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.pending[missing[0].To]
	})
	p.Enqueue(missing)
	waitFor(t, "the retry", func() bool {
		n := 0
		for _, r := range reg.requests() {
			if r == "GET /v2/proxy/missing/manifests/v1" {
				n++
			}
		}
		return n == 2
	})
}

func TestPrewarmDropsWhenQueueIsFull(t *testing.T) {
	// No worker reads the queue: the Prewarmer is built without starting them.
	p := &Prewarmer{cfg: Config{Log: log.New(io.Discard, "", 0)}, queue: make(chan images.Rewritten, prewarmQueue),
		pending: map[string]bool{}, warmed: map[string]time.Time{}}
	before := prewarmDropped.Value()
	var refs []images.Rewritten
	for i := range prewarmQueue + 3 {
		refs = append(refs, images.Rewritten{To: fmt.Sprintf("example.com/r%d:1", i)})
	}
	p.Enqueue(refs)
	if got := prewarmDropped.Value() - before; got != 3 {
		t.Errorf("dropped %d, want 3", got)
	}
}

func TestWarmRefs(t *testing.T) {
	const both = "h.example.com/a/b:1.2@sha256:abc"
	for _, tc := range []struct {
		in   string
		mode Reference
		want []string
	}{
		{both, ReferenceDigest, []string{"h.example.com/a/b@sha256:abc"}},
		{both, "", []string{"h.example.com/a/b@sha256:abc"}},
		{both, ReferenceTag, []string{"h.example.com/a/b:1.2"}},
		{both, ReferenceBoth, []string{"h.example.com/a/b:1.2", "h.example.com/a/b@sha256:abc"}},
		{"h.example.com:5000/a:1", ReferenceDigest, []string{"h.example.com:5000/a:1"}},
		{"h.example.com:5000/a@sha256:abc", ReferenceTag, []string{"h.example.com:5000/a@sha256:abc"}},
		{"h.example.com:5000/a@sha256:abc", ReferenceBoth, []string{"h.example.com:5000/a@sha256:abc"}},
		{"h.example.com:5000/a", ReferenceBoth, []string{"h.example.com:5000/a:latest"}},
	} {
		if got := warmRefs(tc.in, tc.mode); !slices.Equal(got, tc.want) {
			t.Errorf("warmRefs(%q, %q) = %q, want %q", tc.in, tc.mode, got, tc.want)
		}
	}
}

// After the tag moved, the digest still names the image the runtime pulls.
func TestPrewarmReferenceWithMovedTag(t *testing.T) {
	for _, tc := range []struct {
		mode      Reference
		tag, dgst bool
	}{
		{"", false, true},
		{ReferenceDigest, false, true},
		{ReferenceTag, true, false},
		{ReferenceBoth, true, true},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			reg, host := newTestRegistry(t)
			pinned, _, _ := seedImage(t, host+"/proxy/app:v1", 1)
			seedImage(t, host+"/proxy/app:v1", 1)
			reg.reset()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p := New(ctx, Config{Concurrency: 1, Reference: tc.mode, Log: log.New(io.Discard, "", 0)})
			before := prewarmRequests.Value()
			p.Enqueue([]images.Rewritten{{To: host + "/proxy/app:v1@" + pinned}})
			tagReq, digestReq := "GET /v2/proxy/app/manifests/v1", "GET /v2/proxy/app/manifests/"+pinned
			var want []string
			if tc.tag {
				want = append(want, tagReq)
			}
			if tc.dgst {
				want = append(want, digestReq)
			}
			waitFor(t, "manifest requests", func() bool { return contains(reg.requests(), want...) })
			time.Sleep(100 * time.Millisecond)
			reqs := reg.requests()
			if !tc.tag && contains(reqs, tagReq) {
				t.Errorf("tag requested: %q", reqs)
			}
			if !tc.dgst && contains(reqs, digestReq) {
				t.Errorf("digest requested: %q", reqs)
			}
			if got := prewarmRequests.Value() - before; got != 1 {
				t.Errorf("prewarm_requests grew by %d, want 1", got)
			}
		})
	}
}

func TestParseReference(t *testing.T) {
	for _, s := range []string{"tag", "digest", "both"} {
		if r, err := ParseReference(s); err != nil || string(r) != s {
			t.Errorf("ParseReference(%q) = %q, %v", s, r, err)
		}
	}
	for _, s := range []string{"", "Digest", "latest", "tag,digest"} {
		if _, err := ParseReference(s); err == nil {
			t.Errorf("ParseReference(%q) accepted", s)
		}
	}
}

// Every preparation of a chart hands its references over again, so repeated
// Enqueues of a pending or recently warmed reference must not turn into
// repeated requests.
func TestPrewarmRepeatedEnqueueRequestsOnce(t *testing.T) {
	reg, host := newTestRegistry(t)
	seedImage(t, host+"/proxy/app:v1", 1)
	reg.delay = 50 * time.Millisecond
	reg.reset()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := New(ctx, Config{Concurrency: 4, Log: log.New(io.Discard, "", 0)})
	ref := []images.Rewritten{{To: host + "/proxy/app:v1"}}
	before := prewarmRequests.Value()
	for range 50 {
		p.Enqueue(ref)
	}
	waitFor(t, "the reference to be warmed", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.warmed[ref[0].To].IsZero()
	})
	for range 50 {
		p.Enqueue(ref)
	}
	time.Sleep(100 * time.Millisecond)
	if got := prewarmRequests.Value() - before; got != 1 {
		t.Errorf("prewarm_requests grew by %d, want 1", got)
	}
}

// A reference without tag or digest is what a chart renders when neither
// values nor appVersion name a tag; the runtime pulls latest.
func TestPrewarmWithoutTagRequestsLatest(t *testing.T) {
	reg, host := newTestRegistry(t)
	seedImage(t, host+"/proxy/app:latest", 1)
	reg.reset()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := New(ctx, Config{Concurrency: 1, Log: log.New(io.Discard, "", 0)})
	failures := prewarmFailures.Value()
	ref := host + "/proxy/app"
	p.Enqueue([]images.Rewritten{{To: ref}})
	waitFor(t, "the reference to be warmed", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.warmed[ref].IsZero()
	})
	if !contains(reg.requests(), "GET /v2/proxy/app/manifests/latest") {
		t.Errorf("requests %q", reg.requests())
	}
	if got := prewarmFailures.Value() - failures; got != 0 {
		t.Errorf("prewarm_failures grew by %d, want 0", got)
	}
}

// A partial entry, such as a registry from a registry-only key or a
// reference whose tag is a template, names nothing a runtime pulls.
func TestPrewarmSkipsPartialReferences(t *testing.T) {
	p := &Prewarmer{cfg: Config{Log: log.New(io.Discard, "", 0)}, queue: make(chan images.Rewritten, prewarmQueue),
		pending: map[string]bool{}, warmed: map[string]time.Time{}}
	p.Enqueue([]images.Rewritten{
		{From: "quay.io", To: "harbor.example.com/quay-proxy", Partial: true},
		{From: "docker.io/grafana/grafana", To: "harbor.example.com/dockerhub-proxy/grafana/grafana", Partial: true},
		{From: "quay.io/x/y:1", To: "harbor.example.com/quay-proxy/x/y:1"},
	})
	if got := len(p.queue); got != 1 {
		t.Fatalf("queued %d references, want 1", got)
	}
	if r := <-p.queue; r.Partial {
		t.Errorf("queued the partial reference %+v", r)
	}
}

func TestPrewarmNestedIndex(t *testing.T) {
	reg, host := newTestRegistry(t)
	img, _ := random.Image(64, 1)
	imgDigest, _ := img.Digest()
	layers, _ := img.Layers()
	layer, _ := layers[0].Digest()
	inner := mutate.AppendManifests(mutate.IndexMediaType(empty.Index, types.OCIImageIndex), mutate.IndexAddendum{Add: img})
	innerDigest, _ := inner.Digest()
	outer := mutate.AppendManifests(mutate.IndexMediaType(empty.Index, types.OCIImageIndex), mutate.IndexAddendum{Add: inner})
	r, _ := name.ParseReference(host + "/proxy/app:v1")
	if err := remote.WriteIndex(r, outer); err != nil {
		t.Fatal(err)
	}
	reg.reset()
	p := New(t.Context(), Config{Concurrency: 1, Blobs: true, Log: log.New(io.Discard, "", 0)})
	p.Enqueue([]images.Rewritten{{From: "quay.io/app:v1", To: host + "/proxy/app:v1"}})
	waitFor(t, "the image of the inner index", func() bool {
		return contains(reg.requests(), "GET /v2/proxy/app/manifests/"+innerDigest.String(),
			"GET /v2/proxy/app/manifests/"+imgDigest.String(), "GET /v2/proxy/app/blobs/"+layer.String())
	})
}

func TestPrewarmNestedIndexDepthAndSharedChildren(t *testing.T) {
	reg, host := newTestRegistry(t)
	img, _ := random.Image(64, 1)
	imgDigest, _ := img.Digest()
	shared := mutate.AppendManifests(mutate.IndexMediaType(empty.Index, types.OCIImageIndex), mutate.IndexAddendum{Add: img})
	sharedDigest, _ := shared.Digest()
	twice := mutate.AppendManifests(mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
		mutate.IndexAddendum{Add: shared, Descriptor: v1.Descriptor{Annotations: map[string]string{"n": "1"}}},
		mutate.IndexAddendum{Add: shared, Descriptor: v1.Descriptor{Annotations: map[string]string{"n": "2"}}})
	deep := shared
	for range maxIndexDepth {
		deep = mutate.AppendManifests(mutate.IndexMediaType(empty.Index, types.OCIImageIndex), mutate.IndexAddendum{Add: deep})
	}
	for tag, idx := range map[string]v1.ImageIndex{"twice": twice, "deep": deep} {
		r, _ := name.ParseReference(host + "/proxy/app:" + tag)
		if err := remote.WriteIndex(r, idx); err != nil {
			t.Fatal(err)
		}
	}
	reg.reset()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := New(ctx, Config{Concurrency: 1, Log: log.New(io.Discard, "", 0)})
	puller, _ := remote.NewPuller()
	r, _ := name.ParseReference(host + "/proxy/app:twice")
	if err := p.warmRef(ctx, puller, r); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, req := range reg.requests() {
		if req == "GET /v2/proxy/app/manifests/"+sharedDigest.String() {
			n++
		}
	}
	if n != 1 || !contains(reg.requests(), "GET /v2/proxy/app/manifests/"+imgDigest.String()) {
		t.Errorf("shared child index requested %d times, want 1; requests %v", n, reg.requests())
	}
	r, _ = name.ParseReference(host + "/proxy/app:deep")
	if err := p.warmRef(ctx, puller, r); err == nil || !strings.Contains(err.Error(), "nested deeper") {
		t.Errorf("index nested %d levels: %v, want a depth error", maxIndexDepth+1, err)
	}
}

func TestPrewarmSkipsDisabledComponents(t *testing.T) {
	for _, skip := range []bool{false, true} {
		reg, host := newTestRegistry(t)
		seedImage(t, host+"/proxy/on:1", 1)
		seedImage(t, host+"/proxy/off:1", 1)
		reg.reset()
		p := New(t.Context(), Config{Concurrency: 1, SkipDisabled: skip, Log: log.New(io.Discard, "", 0)})
		p.Enqueue([]images.Rewritten{{To: host + "/proxy/off:1", Disabled: true}, {To: host + "/proxy/on:1"}})
		waitFor(t, "the enabled image", func() bool { return contains(reg.requests(), "GET /v2/proxy/on/manifests/1") })
		if got := contains(reg.requests(), "GET /v2/proxy/off/manifests/1"); got == skip {
			t.Errorf("SkipDisabled=%v: disabled image requested: %v", skip, got)
		}
	}
}

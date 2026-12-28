//go:build acceptance

package acceptance

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

type recordedRequest struct {
	Method, Path, Authorization string
	Status                      int
}

// recordingRegistry is an in-memory OCI registry that records every request
// it answers, optionally slowly. Images are seeded through a separate plain
// HTTP listener that is not recorded.
type recordingRegistry struct {
	backend http.Handler
	seedSrv *httptest.Server

	mu          sync.Mutex
	requests    []recordedRequest
	delay       time.Duration
	inflight    int
	maxInflight int
	seeded      map[string]seededImage // "<repository>:<tag>"
	// user and password are demanded with basic auth when set.
	user, password string
	// throttled is how many requests are still answered 429, with retryAfter.
	throttled  int
	retryAfter string
}

type seededImage struct {
	platformManifests []string
	blobs             []string
}

func newRecordingRegistry() *recordingRegistry {
	r := &recordingRegistry{
		backend: registry.New(registry.Logger(log.New(io.Discard, "", 0))),
		seeded:  map[string]seededImage{},
	}
	r.seedSrv = httptest.NewServer(r.backend)
	return r
}

func (r *recordingRegistry) close() { r.seedSrv.Close() }

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (r *recordingRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.inflight++
	if r.inflight > r.maxInflight {
		r.maxInflight = r.inflight
	}
	delay, user, password, retryAfter := r.delay, r.user, r.password, r.retryAfter
	throttle := r.throttled > 0 && req.URL.Path != "/v2/"
	if throttle {
		r.throttled--
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.inflight--
		r.mu.Unlock()
	}()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-req.Context().Done():
			return
		}
	}
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	if throttle {
		rec.Header().Set("Retry-After", retryAfter)
		rec.WriteHeader(http.StatusTooManyRequests)
	} else if u, p, _ := req.BasicAuth(); u != user || p != password {
		rec.Header().Set("WWW-Authenticate", `Basic realm="mirror"`)
		rec.WriteHeader(http.StatusUnauthorized)
	} else {
		r.backend.ServeHTTP(rec, req)
	}
	r.mu.Lock()
	r.requests = append(r.requests, recordedRequest{req.Method, req.URL.Path, req.Header.Get("Authorization"), rec.status})
	r.mu.Unlock()
}

func (r *recordingRegistry) snapshot() []recordedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedRequest(nil), r.requests...)
}

func (r *recordingRegistry) setDelay(d time.Duration) {
	r.mu.Lock()
	r.delay = d
	r.mu.Unlock()
}

func (r *recordingRegistry) throttle(n int, retryAfter string) {
	r.mu.Lock()
	r.throttled, r.retryAfter = n, retryAfter
	r.mu.Unlock()
}

func (r *recordingRegistry) requireLogin(user, password string) {
	r.mu.Lock()
	r.user, r.password = user, password
	r.mu.Unlock()
}

func (r *recordingRegistry) peakInflight() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.maxInflight
}

var platformArchs = []string{"amd64", "arm64", "s390x", "ppc64le"}

// seed stores a random image, or an index of random images when platforms > 1.
func (r *recordingRegistry) seed(repository, tag string, platforms int) error {
	host := strings.TrimPrefix(r.seedSrv.URL, "http://")
	ref, err := name.ParseReference(fmt.Sprintf("%s/%s:%s", host, repository, tag), name.Insecure)
	if err != nil {
		return err
	}
	var s seededImage
	if platforms <= 1 {
		img, err := random.Image(256, 2)
		if err != nil {
			return err
		}
		if s.blobs, err = imageBlobs(img); err != nil {
			return err
		}
		if err := remote.Write(ref, img); err != nil {
			return err
		}
	} else {
		var idx v1.ImageIndex = mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
		for i := 0; i < platforms && i < len(platformArchs); i++ {
			img, err := random.Image(256, 1)
			if err != nil {
				return err
			}
			d, err := img.Digest()
			if err != nil {
				return err
			}
			blobs, err := imageBlobs(img)
			if err != nil {
				return err
			}
			s.platformManifests = append(s.platformManifests, d.String())
			s.blobs = append(s.blobs, blobs...)
			idx = mutate.AppendManifests(idx, mutate.IndexAddendum{
				Add:        img,
				Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: platformArchs[i]}},
			})
		}
		if err := remote.WriteIndex(ref, idx); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.seeded[repository+":"+tag] = s
	r.mu.Unlock()
	return nil
}

func imageBlobs(img v1.Image) ([]string, error) {
	cfg, err := img.ConfigName()
	if err != nil {
		return nil, err
	}
	blobs := []string{cfg.String()}
	layers, err := img.Layers()
	if err != nil {
		return nil, err
	}
	for _, l := range layers {
		d, err := l.Digest()
		if err != nil {
			return nil, err
		}
		blobs = append(blobs, d.String())
	}
	return blobs, nil
}

func (r *recordingRegistry) seededImage(ref string) (seededImage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.seeded[ref]
	if !ok {
		return s, fmt.Errorf("%s was not seeded", ref)
	}
	return s, nil
}

// missingGETs lists the paths that have not been requested with GET yet. With
// answered, only a successful answer counts; a 401 before the token handshake
// or a 404 does not.
func (r *recordingRegistry) missingGETs(paths []string, answered bool) []string {
	got := map[string]bool{}
	for _, q := range r.snapshot() {
		if q.Method == http.MethodGet && (!answered || q.Status < 400) {
			got[q.Path] = true
		}
	}
	var missing []string
	for _, p := range paths {
		if !got[p] {
			missing = append(missing, p)
		}
	}
	return missing
}

func (r *recordingRegistry) describe() string {
	var b strings.Builder
	for _, q := range r.snapshot() {
		fmt.Fprintf(&b, "  %s %s -> %d\n", q.Method, q.Path, q.Status)
	}
	if b.Len() == 0 {
		return "  (no requests)\n"
	}
	return b.String()
}

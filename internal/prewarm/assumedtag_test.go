package prewarm

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
)

func TestAlternativeTag(t *testing.T) {
	for in, want := range map[string]string{
		"0.9.0": "v0.9.0", "v0.95.2": "0.95.2", "latest": "", "v": "", "version-1": "", "": "",
	} {
		if got := alternativeTag(in); got != want {
			t.Errorf("alternativeTag(%q) = %q, want %q", in, got, want)
		}
	}
}

func warmOne(t *testing.T, r images.Rewritten, out io.Writer) (failed bool) {
	t.Helper()
	return warmWith(t, Config{Log: log.New(out, "", 0)}, r)
}

func warmWith(t *testing.T, cfg Config, r images.Rewritten) (failed bool) {
	t.Helper()
	p := New(t.Context(), cfg)
	failures := prewarmFailures.Value()
	p.Enqueue([]images.Rewritten{r})
	waitFor(t, "the reference to be handled", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.pending[r.To]
	})
	return prewarmFailures.Value() != failures
}

// metrics-server's appVersion is 0.9.0 and its image is tagged v0.9.0.
func TestPrewarmAssumedTagFallsBackToTheOtherForm(t *testing.T) {
	for _, tc := range []struct{ assumed, real string }{{"0.9.0", "v0.9.0"}, {"v1.2.3", "1.2.3"}} {
		reg, host := newTestRegistry(t)
		_, children, _ := seedImage(t, host+"/proxy/app:"+tc.real, 2)
		reg.reset()
		if warmOne(t, images.Rewritten{To: host + "/proxy/app:" + tc.assumed, TagAssumed: true}, io.Discard) {
			t.Errorf("%s: pre-warming failed although %s exists", tc.assumed, tc.real)
		}
		want := []string{"GET /v2/proxy/app/manifests/" + tc.assumed, "GET /v2/proxy/app/manifests/" + tc.real, "GET /v2/proxy/app/manifests/" + children[1]}
		if !contains(reg.requests(), want...) {
			t.Errorf("requests %q, want %q", reg.requests(), want)
		}
	}
}

func TestPrewarmAssumedTagThatExistsIsNotRetried(t *testing.T) {
	reg, host := newTestRegistry(t)
	seedImage(t, host+"/proxy/app:v1.17.1", 1)
	reg.reset()
	if warmOne(t, images.Rewritten{To: host + "/proxy/app:v1.17.1", TagAssumed: true}, io.Discard) {
		t.Error("pre-warming failed")
	}
	if contains(reg.requests(), "GET /v2/proxy/app/manifests/1.17.1") {
		t.Errorf("requested another tag: %q", reg.requests())
	}
}

// A stated tag is what the chart renders; another one would be another image.
func TestPrewarmStatedTagHasNoFallback(t *testing.T) {
	reg, host := newTestRegistry(t)
	seedImage(t, host+"/proxy/app:v0.9.0", 1)
	reg.reset()
	if !warmOne(t, images.Rewritten{To: host + "/proxy/app:0.9.0"}, io.Discard) {
		t.Error("a missing stated tag must be a failure")
	}
	if contains(reg.requests(), "GET /v2/proxy/app/manifests/v0.9.0") {
		t.Errorf("requested another tag: %q", reg.requests())
	}
}

// Any answer but 404 says nothing about the tag. A 404 for a platform of an
// index does not either: the tag exists.
func TestPrewarmAssumedTagFallsBackOnlyOn404OfTheTag(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		reg, host := newTestRegistry(t)
		seedImage(t, host+"/proxy/app:v0.9.0", 1)
		reg.reset()
		reg.status = map[string]int{"/v2/proxy/app/manifests/0.9.0": status}
		if !warmOne(t, images.Rewritten{To: host + "/proxy/app:0.9.0", TagAssumed: true}, io.Discard) {
			t.Errorf("%d: want a failure", status)
		}
		if contains(reg.requests(), "GET /v2/proxy/app/manifests/v0.9.0") {
			t.Errorf("%d: requested another tag: %q", status, reg.requests())
		}
	}
	reg, host := newTestRegistry(t)
	seedImage(t, host+"/proxy/app:v0.9.0", 1)
	_, children, _ := seedImage(t, host+"/proxy/app:0.9.0", 2)
	reg.reset()
	reg.status = map[string]int{"/v2/proxy/app/manifests/" + children[0]: http.StatusNotFound}
	if !warmOne(t, images.Rewritten{To: host + "/proxy/app:0.9.0", TagAssumed: true}, io.Discard) {
		t.Error("a missing platform must be a failure")
	}
	if contains(reg.requests(), "GET /v2/proxy/app/manifests/v0.9.0") {
		t.Errorf("a missing platform changed the tag: %q", reg.requests())
	}
	// A registry whose ping answers 404 is no registry, whatever the tag.
	reg.status = map[string]int{"/v2/": http.StatusNotFound}
	reg.reset()
	warmOne(t, images.Rewritten{To: host + "/proxy/other:0.9.0", TagAssumed: true}, io.Discard)
	if slices.ContainsFunc(reg.requests(), func(r string) bool { return strings.HasSuffix(r, "/v0.9.0") }) {
		t.Errorf("a failing ping changed the tag: %q", reg.requests())
	}
}

func TestPrewarmAssumedTagMissingInBothFormsSaysSo(t *testing.T) {
	_, host := newTestRegistry(t)
	var out bytes.Buffer
	if !warmOne(t, images.Rewritten{To: host + "/proxy/kubectl:v0.95.2", TagAssumed: true}, &out) {
		t.Error("want a failure")
	}
	for _, s := range []string{"assumed from appVersion", ":0.95.2"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("log %q does not contain %q", out.String(), s)
		}
	}
}

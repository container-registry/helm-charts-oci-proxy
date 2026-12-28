package prewarm

import (
	"io"
	"log"
	"slices"
	"strings"
	"testing"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestParsePlatforms(t *testing.T) {
	got, err := ParsePlatforms("linux/amd64, linux/arm/v7,")
	if err != nil || !slices.Equal(got, []Platform{{"linux", "amd64", ""}, {"linux", "arm", "v7"}}) {
		t.Errorf("%v, %v", got, err)
	}
	if got, err := ParsePlatforms(""); err != nil || got != nil {
		t.Errorf("empty: %v, %v", got, err)
	}
	for _, s := range []string{"linux", "linux/", "/amd64", "Linux/amd64", "linux/arm/v7/x", "linux/amd64:1", "linux amd64"} {
		if _, err := ParsePlatforms(s); err == nil || !strings.Contains(err.Error(), s) {
			t.Errorf("%q: %v", s, err)
		}
	}
}

// seedPlatforms pushes an index with one image per platform ("" for an entry
// without one) and returns the digests of the images by platform.
func seedPlatforms(t *testing.T, ref string, platforms ...string) map[string]string {
	t.Helper()
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	digests := map[string]string{}
	idx := mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
	for _, p := range platforms {
		img, _ := random.Image(64, 1)
		d, _ := img.Digest()
		digests[p] = d.String()
		add := mutate.IndexAddendum{Add: img}
		if p != "" {
			if add.Platform, err = v1.ParsePlatform(p); err != nil {
				t.Fatal(err)
			}
		}
		idx = mutate.AppendManifests(idx, add)
	}
	if err := remote.WriteIndex(r, idx); err != nil {
		t.Fatal(err)
	}
	return digests
}

func TestPrewarmPlatforms(t *testing.T) {
	all := []string{"linux/amd64", "linux/arm64/v8", "linux/arm/v6", "linux/arm/v7", "unknown/unknown", ""}
	for _, tc := range []struct {
		filter string
		want   []string
	}{
		{"", all},
		{"linux/amd64", []string{"linux/amd64", ""}},
		// Without a variant every variant matches.
		{"linux/arm64,linux/arm", []string{"linux/arm64/v8", "linux/arm/v6", "linux/arm/v7", ""}},
		{"linux/arm/v7", []string{"linux/arm/v7", ""}},
	} {
		reg, host := newTestRegistry(t)
		digests := seedPlatforms(t, host+"/proxy/app:1", all...)
		reg.reset()
		platforms, err := ParsePlatforms(tc.filter)
		if err != nil {
			t.Fatal(err)
		}
		if warmWith(t, Config{Platforms: platforms, Log: log.New(io.Discard, "", 0)}, images.Rewritten{To: host + "/proxy/app:1"}) {
			t.Errorf("%q: pre-warming failed", tc.filter)
		}
		for p, d := range digests {
			if got := contains(reg.requests(), "GET /v2/proxy/app/manifests/"+d); got != slices.Contains(tc.want, p) {
				t.Errorf("%q: platform %q requested: %v", tc.filter, p, got)
			}
		}
	}
}

func TestPrewarmPlatforms_NoneMatches(t *testing.T) {
	_, host := newTestRegistry(t)
	seedPlatforms(t, host+"/proxy/app:1", "linux/amd64", "unknown/unknown")
	var out strings.Builder
	if !warmWith(t, Config{Platforms: []Platform{{"linux", "s390x", ""}}, Log: log.New(&out, "", 0)}, images.Rewritten{To: host + "/proxy/app:1"}) {
		t.Error("an index without any of the platforms counts as warmed")
	}
	if !strings.Contains(out.String(), "linux/s390x") {
		t.Errorf("log %q", out.String())
	}
}

// An image that is not an index has one platform and is what a node pulls.
func TestPrewarmPlatforms_SingleImage(t *testing.T) {
	_, host := newTestRegistry(t)
	seedImage(t, host+"/proxy/app:1", 1)
	if warmWith(t, Config{Platforms: []Platform{{"linux", "s390x", ""}}, Log: log.New(io.Discard, "", 0)}, images.Rewritten{To: host + "/proxy/app:1"}) {
		t.Error("pre-warming failed")
	}
}

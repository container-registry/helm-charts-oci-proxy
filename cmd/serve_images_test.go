package cmd

import (
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/harbor"
	"github.com/container-registry/helm-charts-oci-proxy/internal/prewarm"
	"github.com/google/go-containerregistry/pkg/authn"
)

func TestImageConfigDefaults(t *testing.T) {
	clearServeEnv(t)
	c, err := loadServeConfig()
	if err != nil {
		t.Fatal(err)
	}
	ic := c.images
	if ic.rewrite || !ic.implicit || ic.prewarm || ic.prewarmBlobs || ic.autoProvision || ic.mappingTTL != 300*time.Second || ic.prewarmConcurrency != 4 ||
		ic.prewarmReference != prewarm.ReferenceDigest {
		t.Errorf("defaults %+v", ic)
	}
	if b, err := ic.build(t.Context(), log.New(io.Discard, "", 0)); b != nil || err != nil {
		t.Errorf("REWRITE_IMAGES=false built %v, %v", b, err)
	}
}

func TestImplicitRegistrySetting(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{{"", true}, {"true", true}, {"false", false}} {
		t.Run("REWRITE_IMPLICIT_REGISTRY="+tc.value, func(t *testing.T) {
			clearServeEnv(t)
			t.Setenv("REWRITE_IMAGES", "true")
			t.Setenv("IMAGE_MIRRORS", "docker.io=harbor.example.com/dockerhub-proxy")
			if tc.value != "" {
				t.Setenv("REWRITE_IMPLICIT_REGISTRY", tc.value)
			}
			c, err := loadServeConfig()
			if err != nil {
				t.Fatal(err)
			}
			b, err := c.images.build(t.Context(), log.New(io.Discard, "", 0))
			if err != nil {
				t.Fatal(err)
			}
			if b.Implicit != tc.want {
				t.Errorf("Implicit = %v, want %v", b.Implicit, tc.want)
			}
		})
	}
}

func TestImageConfigRejects(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		name []string // every one must be named in the error
	}{
		{map[string]string{"REWRITE_IMAGES": "true"}, []string{"REWRITE_IMAGES"}},
		{map[string]string{"REWRITE_IMAGES": "sometimes"}, []string{"REWRITE_IMAGES"}},
		{map[string]string{"IMAGE_MIRRORS": "quay.io"}, []string{"IMAGE_MIRRORS"}},
		{map[string]string{"REWRITE_IMAGES": "true", "IMAGE_MIRRORS": "https://quay.io=h.example.com/a,ghcr.io=https://h.example.com/b"},
			[]string{"https://quay.io", "https://h.example.com/b"}},
		{map[string]string{"IMAGE_MAPPING_TTL": "0"}, []string{"IMAGE_MAPPING_TTL"}},
		{map[string]string{"PREWARM_CONCURRENCY": "0"}, []string{"PREWARM_CONCURRENCY"}},
		{map[string]string{"PREWARM_REFERENCE": "latest"}, []string{"PREWARM_REFERENCE"}},
		{map[string]string{"PREWARM_REFERENCE": "Digest"}, []string{"PREWARM_REFERENCE"}},
		{map[string]string{"PREWARM_IMAGES": "maybe", "PREWARM_CONCURRENCY": "many"}, []string{"PREWARM_IMAGES", "PREWARM_CONCURRENCY"}},
		{map[string]string{"REWRITE_IMPLICIT_REGISTRY": "maybe", "PREWARM_BLOBS": "x", "AUTO_PROVISION_PROXY_CACHE": "y"},
			[]string{"REWRITE_IMPLICIT_REGISTRY", "PREWARM_BLOBS", "AUTO_PROVISION_PROXY_CACHE"}},
		{map[string]string{"HARBOR_URL": "harbor.example.com", "HARBOR_USERNAME": "u", "HARBOR_PASSWORD": "p"}, []string{"HARBOR_URL"}},
		{map[string]string{"HARBOR_URL": "https://harbor.example.com/x", "HARBOR_USERNAME": "u", "HARBOR_PASSWORD": "p"}, []string{"HARBOR_URL"}},
		{map[string]string{"HARBOR_URL": "https://harbor.example.com"}, []string{"HARBOR_USERNAME"}},
		{map[string]string{"REWRITE_IMAGES": "true", "IMAGE_MIRRORS": "docker.io=h.example.com/d", "AUTO_PROVISION_PROXY_CACHE": "true"},
			[]string{"AUTO_PROVISION_PROXY_CACHE"}},
		{map[string]string{"REWRITE_IMAGES": "true", "HARBOR_URL": "https://h.example.com", "HARBOR_USERNAME": "admin", "HARBOR_PASSWORD": "p",
			"AUTO_PROVISION_PROXY_CACHE": "true"}, []string{"AUTO_PROVISION_HOSTS"}},
		{map[string]string{"AUTO_PROVISION_HOSTS": "quay.io/x"}, []string{"AUTO_PROVISION_HOSTS"}},
	} {
		t.Run(strings.Join(tc.name, ","), func(t *testing.T) {
			clearServeEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := loadServeConfig()
			if err == nil {
				t.Fatalf("%v accepted", tc.env)
			}
			for _, n := range tc.name {
				if !strings.Contains(err.Error(), n) {
					t.Errorf("error does not name %s: %v", n, err)
				}
			}
		})
	}
}

func TestImageConfigAccepts(t *testing.T) {
	clearServeEnv(t)
	t.Setenv("REWRITE_IMAGES", "true")
	t.Setenv("HARBOR_URL", "https://harbor.example.com")
	t.Setenv("HARBOR_USERNAME", "robot$x")
	t.Setenv("HARBOR_PASSWORD", "s")
	t.Setenv("IMAGE_MIRRORS", "quay.io=mirror.example.com/q")
	t.Setenv("PREWARM_IMAGES", "true")
	t.Setenv("AUTO_PROVISION_PROXY_CACHE", "true")
	t.Setenv("AUTO_PROVISION_HOSTS", "quay.io,*.gcr.io")
	c, err := loadServeConfig()
	if err != nil {
		t.Fatal(err)
	}
	ic, err := c.images.build(t.Context(), log.New(io.Discard, "", 0))
	if err != nil || ic == nil || ic.Prewarm == nil || ic.Provision == nil || ic.Source == nil {
		t.Fatalf("built %+v, %v", ic, err)
	}
}

func TestImageConfigPrewarmReference(t *testing.T) {
	for _, v := range []prewarm.Reference{prewarm.ReferenceTag, prewarm.ReferenceDigest, prewarm.ReferenceBoth} {
		clearServeEnv(t)
		t.Setenv("PREWARM_REFERENCE", string(v))
		c, err := loadServeConfig()
		if err != nil || c.images.prewarmReference != v {
			t.Errorf("PREWARM_REFERENCE=%s: %q, %v", v, c.images.prewarmReference, err)
		}
	}
}

func TestImageConfigStaticOnly(t *testing.T) {
	clearServeEnv(t)
	t.Setenv("REWRITE_IMAGES", "true")
	t.Setenv("IMAGE_MIRRORS", "quay.io=mirror.example.com/q")
	c, err := loadServeConfig()
	if err != nil {
		t.Fatal(err)
	}
	ic, err := c.images.build(t.Context(), log.New(io.Discard, "", 0))
	if err != nil || ic.Prewarm != nil || ic.Provision != nil {
		t.Fatalf("built %+v, %v", ic, err)
	}
	if tg, ok := ic.Source.Mapping(t.Context()).Lookup("quay.io"); !ok || tg != "mirror.example.com/q" {
		t.Errorf("static entry: %+v %v", tg, ok)
	}
}

// A static mirror on the Harbor host gets the Harbor credentials however it
// spells the host (Decision 8).
func TestRegistryAccessMatchesHarborAuthority(t *testing.T) {
	hc, err := harbor.NewClient("https://Harbor.example.com", "robot$x", "s")
	if err != nil {
		t.Fatal(err)
	}
	access := registryAccess(hc)
	for host, want := range map[string]bool{
		"harbor.example.com":      true,
		"harbor.example.com:443":  true,
		"HARBOR.example.com":      true,
		"harbor.example.com:8443": false,
		"mirror.example.com":      false,
	} {
		a, _ := access(host)
		if got := a != authn.Anonymous; got != want {
			t.Errorf("%s: credentials %v, want %v", host, got, want)
		}
	}
}

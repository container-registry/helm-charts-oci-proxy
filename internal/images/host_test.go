package images

import "testing"

// A fully qualified host with a trailing dot names the same registry.
func TestCanonicalHostDropsTrailingDots(t *testing.T) {
	for in, want := range map[string]string{
		"QUAY.IO.":         "quay.io",
		"quay.io..":        "quay.io",
		"index.docker.io.": DockerHub,
		"quay.io.:5000":    "quay.io:5000",
		"localhost:5000":   "localhost:5000",
		"registry.k8s.io":  "registry.k8s.io",
		"Hub.Docker.Com.":  DockerHub,
	} {
		if got := CanonicalHost(in); got != want {
			t.Errorf("CanonicalHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTrailingDotHostIsRewritten(t *testing.T) {
	out, rep := rewrite(t, "image: QUAY.IO./x/y:1\n", false)
	if want := "image: harbor.example.com/quay-proxy/x/y:1\n"; out != want {
		t.Errorf("values %q, want %q (report %+v)", out, want, rep)
	}
}

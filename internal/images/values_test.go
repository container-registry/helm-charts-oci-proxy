package images

import (
	"slices"
	"strings"
	"testing"
)

var testMapping = NewMapping(map[string]string{
	"quay.io":         "harbor.example.com/quay-proxy",
	"ghcr.io":         "harbor.example.com/ghcr-proxy",
	"docker.io":       "harbor.example.com/dockerhub-proxy",
	"registry.k8s.io": "harbor.example.com/k8s-proxy",
})

func rewrite(t *testing.T, values string, implicit bool) (string, Report) {
	t.Helper()
	splices, findings, _, err := RewriteValues(t.Context(), []byte(values), "chart", Options{Mapping: testMapping, Implicit: implicit})
	if err != nil {
		t.Fatalf("RewriteValues: %v", err)
	}
	rep := Resolve(findings, func(string) string { return "9.9.9" })
	return string(Apply([]byte(values), splices)), rep
}

// assertSpliceOnly checks that out differs from in only on the given lines
// (1-based), so comments, blank lines and formatting are untouched.
func assertSpliceOnly(t *testing.T, in, out string, changed ...int) {
	t.Helper()
	a, b := strings.Split(in, "\n"), strings.Split(out, "\n")
	if len(a) != len(b) {
		t.Fatalf("line count %d -> %d:\n%s", len(a), len(b), out)
	}
	for i := range a {
		if (a[i] != b[i]) != slices.Contains(changed, i+1) {
			t.Errorf("line %d: %q -> %q", i+1, a[i], b[i])
		}
	}
}

func TestRewriteValuesCases(t *testing.T) {
	tests := []struct {
		name, in, want string
		implicit       bool
		rewritten      []Rewritten
		unmapped       []Unmapped
	}{
		{
			name: "registry inside repository, commented registry, tag from appVersion",
			in:   "image:\n  # registry: quay.io\n  repository: quay.io/jetstack/cert-manager-controller\n  # tag: vX.Y.Z\n",
			want: "image:\n  # registry: quay.io\n  repository: harbor.example.com/quay-proxy/jetstack/cert-manager-controller\n  # tag: vX.Y.Z\n",
			rewritten: []Rewritten{{From: "quay.io/jetstack/cert-manager-controller:9.9.9",
				To: "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:9.9.9", TagAssumed: true}},
		},
		{
			name: "bitnami registry key",
			in:   "image:\n  registry: docker.io\n  repository: bitnami/valkey\n  tag: 8.0.2-debian-12-r0\n  digest: \"\"\n",
			want: "image:\n  registry: harbor.example.com/dockerhub-proxy\n  repository: bitnami/valkey\n  tag: 8.0.2-debian-12-r0\n  digest: \"\"\n",
			rewritten: []Rewritten{{From: "docker.io/bitnami/valkey:8.0.2-debian-12-r0",
				To: "harbor.example.com/dockerhub-proxy/bitnami/valkey:8.0.2-debian-12-r0"}},
		},
		{
			name:      "image string, quoted",
			in:        "single:\n  image: \"ghcr.io/x/y:1\"\n",
			want:      "single:\n  image: \"harbor.example.com/ghcr-proxy/x/y:1\"\n",
			rewritten: []Rewritten{{From: "ghcr.io/x/y:1", To: "harbor.example.com/ghcr-proxy/x/y:1"}},
		},
		{
			name:      "single-quoted and anchored scalar",
			in:        "a:\n  image: &i 'ghcr.io/x/y:1'\nb:\n  image: *i\n",
			want:      "a:\n  image: &i 'harbor.example.com/ghcr-proxy/x/y:1'\nb:\n  image: *i\n",
			rewritten: []Rewritten{{From: "ghcr.io/x/y:1", To: "harbor.example.com/ghcr-proxy/x/y:1"}},
		},
		{
			name: "digest only and tag with digest",
			in: "d:\n  image: ghcr.io/x/digest@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n" +
				"b:\n  repository: ghcr.io/x/both\n  tag: \"1.2\"\n  digest: sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n",
			want: "d:\n  image: harbor.example.com/ghcr-proxy/x/digest@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n" +
				"b:\n  repository: harbor.example.com/ghcr-proxy/x/both\n  tag: \"1.2\"\n  digest: sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n",
			rewritten: []Rewritten{
				{From: "ghcr.io/x/digest@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
					To: "harbor.example.com/ghcr-proxy/x/digest@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
				{From: "ghcr.io/x/both:1.2@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
					To: "harbor.example.com/ghcr-proxy/x/both:1.2@sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
			},
		},
		{
			name:      "float-looking tag is reported as Helm renders it, the file keeps it",
			in:        "f:\n  registry: ghcr.io\n  repository: x/floaty\n  tag: 1.10\n",
			want:      "f:\n  registry: harbor.example.com/ghcr-proxy\n  repository: x/floaty\n  tag: 1.10\n",
			rewritten: []Rewritten{{From: "ghcr.io/x/floaty:1.1", To: "harbor.example.com/ghcr-proxy/x/floaty:1.1"}},
		},
		{
			name:      "docker hub single segment gets library/",
			in:        "d:\n  image: docker.io/nginx:1.27\n",
			want:      "d:\n  image: harbor.example.com/dockerhub-proxy/library/nginx:1.27\n",
			rewritten: []Rewritten{{From: "docker.io/nginx:1.27", To: "harbor.example.com/dockerhub-proxy/library/nginx:1.27"}},
		},
		{
			name:      "docker hub single segment with registry key",
			in:        "d:\n  registry: index.docker.io\n  repository: nginx\n  tag: \"1\"\n",
			want:      "d:\n  registry: harbor.example.com/dockerhub-proxy\n  repository: library/nginx\n  tag: \"1\"\n",
			rewritten: []Rewritten{{From: "index.docker.io/nginx:1", To: "harbor.example.com/dockerhub-proxy/library/nginx:1"}},
		},
		{
			name:     "unmapped registry is left untouched",
			in:       "k:\n  registry: gcr.io\n  repository: pause\n  tag: \"3.10\"\n",
			unmapped: []Unmapped{{From: "gcr.io/pause:3.10", Reason: ReasonNoMapping, Host: "gcr.io"}},
		},
		{
			name:     "template",
			in:       "t:\n  image: \"{{ .Values.single.image }}\"\n",
			unmapped: []Unmapped{{From: "{{ .Values.single.image }}", Reason: ReasonTemplate}},
		},
		{
			name:     "block scalar",
			in:       "b:\n  image: |\n    ghcr.io/x/block:1\n",
			unmapped: []Unmapped{{From: "ghcr.io/x/block:1", Reason: ReasonBlockScalar}},
		},
		{
			name:     "escape in the registry part",
			in:       "e:\n  image: \"gh\\u0063r.io/x/esc:1\"\n",
			unmapped: []Unmapped{{From: "ghcr.io/x/esc:1", Reason: ReasonEscaped, Host: "ghcr.io"}},
		},
		{
			name:      "escape after the registry part is fine",
			in:        "e:\n  image: \"ghcr.io/x/esc:\\u0031\"\n",
			want:      "e:\n  image: \"harbor.example.com/ghcr-proxy/x/esc:\\u0031\"\n",
			rewritten: []Rewritten{{From: "ghcr.io/x/esc:1", To: "harbor.example.com/ghcr-proxy/x/esc:1"}},
		},
		{
			name: "URLs are ignored",
			in:   "u:\n  image: https://ghcr.io/x/url:1\n  repository: https://charts.example.com\n",
		},
		{
			name:     "implicit docker.io disabled",
			in:       "image:\n  repository: nginx\n  tag: \"\"\n",
			unmapped: []Unmapped{{From: "nginx:9.9.9", Reason: ReasonImplicitDisabled, TagAssumed: true, Host: "docker.io"}},
		},
		{
			name:      "implicit docker.io enabled",
			in:        "image:\n  repository: nginx\n  tag: \"\"\n",
			implicit:  true,
			want:      "image:\n  repository: harbor.example.com/dockerhub-proxy/library/nginx\n  tag: \"\"\n",
			rewritten: []Rewritten{{From: "nginx:9.9.9", To: "harbor.example.com/dockerhub-proxy/library/nginx:9.9.9", TagAssumed: true}},
		},
		{
			name:      "implicit with namespace",
			in:        "image: bitnami/redis:7\n",
			implicit:  true,
			want:      "image: harbor.example.com/dockerhub-proxy/bitnami/redis:7\n",
			rewritten: []Rewritten{{From: "bitnami/redis:7", To: "harbor.example.com/dockerhub-proxy/bitnami/redis:7"}},
		},
		{
			name:     "implicit next to a sibling registry key",
			in:       "s:\n  registry: \"\"\n  repository: bitnami/redis\n  tag: \"7\"\n",
			implicit: true,
			unmapped: []Unmapped{{From: "bitnami/redis:7", Reason: ReasonImplicitDisabled, Host: "docker.io"}},
		},
		{
			name: "null and bool tags count as no tag",
			in:   "a:\n  repository: ghcr.io/x/a\n  tag: ~\nb:\n  repository: ghcr.io/x/b\n  tag: null\n  digest: ~\n",
			want: "a:\n  repository: harbor.example.com/ghcr-proxy/x/a\n  tag: ~\nb:\n  repository: harbor.example.com/ghcr-proxy/x/b\n  tag: null\n  digest: ~\n",
			rewritten: []Rewritten{
				{From: "ghcr.io/x/a:9.9.9", To: "harbor.example.com/ghcr-proxy/x/a:9.9.9", TagAssumed: true},
				{From: "ghcr.io/x/b:9.9.9", To: "harbor.example.com/ghcr-proxy/x/b:9.9.9", TagAssumed: true},
			},
		},
		{
			name: "non-string values are not images",
			in:   "a:\n  image: true\n  repository: 12\nb:\n  repository: Not An Image\n",
		},
		{
			name:      "harbor flag and registry port",
			in:        "k:\n  image: registry.k8s.io/pause:3.10\n",
			want:      "k:\n  image: harbor.example.com/k8s-proxy/pause:3.10\n",
			rewritten: []Rewritten{{From: "registry.k8s.io/pause:3.10", To: "harbor.example.com/k8s-proxy/pause:3.10"}},
		},
		{
			name:      "multibyte characters before the value",
			in:        "\"é\": {image: ghcr.io/x/y:1}\n",
			want:      "\"é\": {image: harbor.example.com/ghcr-proxy/x/y:1}\n",
			rewritten: []Rewritten{{From: "ghcr.io/x/y:1", To: "harbor.example.com/ghcr-proxy/x/y:1"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, rep := rewrite(t, tt.in, tt.implicit)
			want := tt.want
			if want == "" {
				want = tt.in
			}
			if out != want {
				t.Errorf("values:\n%s\nwant:\n%s", out, want)
			}
			if !equalRewritten(rep.Rewritten, tt.rewritten) {
				t.Errorf("rewritten %+v, want %+v", rep.Rewritten, tt.rewritten)
			}
			if !equalUnmapped(rep.Unmapped, tt.unmapped) {
				t.Errorf("unmapped %+v, want %+v", rep.Unmapped, tt.unmapped)
			}
		})
	}
}

func TestRewriteValuesAnchorsAndMerge(t *testing.T) {
	in := `base: &base
  registry: ghcr.io
  repository: x/anchored
  tag: "3"
anchored: *base
merged:
  <<: *base
  tag: "4"
`
	out, rep := rewrite(t, in, false)
	assertSpliceOnly(t, in, out, 2)
	want := []Rewritten{
		{From: "ghcr.io/x/anchored:3", To: "harbor.example.com/ghcr-proxy/x/anchored:3"},
		{From: "ghcr.io/x/anchored:4", To: "harbor.example.com/ghcr-proxy/x/anchored:4"},
	}
	if !equalRewritten(rep.Rewritten, want) {
		t.Errorf("rewritten %+v, want %+v", rep.Rewritten, want)
	}
}

func TestRewriteValuesSpliceOnlyKeepsFormatting(t *testing.T) {
	in := "# top comment\n\nimage:\n  # registry: quay.io\n\n  repository: quay.io/jetstack/x   # trailing\n\n" +
		"other:\n    deeply:\n        image:   \"ghcr.io/a/b:1\"\nlist:\n- image: docker.io/library/redis:7\n- name: plain\n"
	out, _ := rewrite(t, in, false)
	assertSpliceOnly(t, in, out, 6, 10, 12)
	if !strings.Contains(out, "repository: harbor.example.com/quay-proxy/jetstack/x   # trailing\n") {
		t.Errorf("trailing comment changed:\n%s", out)
	}
}

func TestRewriteValuesCRLFAndBOM(t *testing.T) {
	in := "\xEF\xBB\xBFa: 1\r\nimage:\r\n  repository: quay.io/x/y\r\n"
	splices, findings, _, err := RewriteValues(t.Context(), []byte(in), "c", Options{Mapping: testMapping})
	out := Apply([]byte(in), splices)
	if err != nil {
		t.Fatal(err)
	}
	want := "\xEF\xBB\xBFa: 1\r\nimage:\r\n  repository: harbor.example.com/quay-proxy/x/y\r\n"
	if string(out) != want || len(findings) != 1 {
		t.Errorf("got %q, %d findings", out, len(findings))
	}
}

func TestRewriteValuesDuplicateImageKeyFails(t *testing.T) {
	for _, in := range []string{
		"image:\n  repository: quay.io/org/broken\n  tag: \"1\"\nimage:\n  repository: quay.io/org/again\n",
		"image:\n  repository: quay.io/org/broken\n  repository: quay.io/org/again\n",
	} {
		if _, _, _, err := RewriteValues(t.Context(), []byte(in), "c", Options{Mapping: testMapping}); err == nil {
			t.Errorf("a repeated image key in one mapping must fail:\n%s", in)
		}
	}
	in := "a: 1\na: 2\nimage: quay.io/x/y:1\n"
	if _, _, _, err := RewriteValues(t.Context(), []byte(in), "c", Options{Mapping: testMapping}); err != nil {
		t.Errorf("a repeated key that names no image part must not fail: %v", err)
	}
}

func TestRewriteValuesInvalidYAMLFails(t *testing.T) {
	if _, _, _, err := RewriteValues(t.Context(), []byte("a: [\n"), "c", Options{Mapping: testMapping}); err == nil {
		t.Fatal("want an error")
	}
}

func TestRewriteValuesDeterministic(t *testing.T) {
	in := "a:\n  image: ghcr.io/x/y:1\nb:\n  registry: docker.io\n  repository: nginx\nc:\n  repository: quay.io/q/r\n"
	first, _ := rewrite(t, in, false)
	for range 20 {
		if got, _ := rewrite(t, in, false); got != first {
			t.Fatalf("non-deterministic output:\n%s\n%s", got, first)
		}
	}
}

func TestResolveDeduplicates(t *testing.T) {
	in := "a:\n  image: quay.io/x/y:1\nb:\n  image: quay.io/x/y:1\nc:\n  image: gcr.io/z:1\nd:\n  image: gcr.io/z:1\n"
	_, rep := rewrite(t, in, false)
	if len(rep.Rewritten) != 1 || len(rep.Unmapped) != 1 {
		t.Errorf("want one entry each, got %+v", rep)
	}
}

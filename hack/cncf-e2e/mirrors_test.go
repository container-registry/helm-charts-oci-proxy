package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestParseMirrors(t *testing.T) {
	m, err := parseMirrors("docker.io=mirror.example.com/dockerhub, quay.io=mirror.example.com/quay,index.docker.io=x.example.com")
	if err == nil {
		t.Fatalf("a repeated Docker Hub host must fail, got %+v", m)
	}
	m, err = parseMirrors("docker.io=mirror.example.com/dockerhub, quay.io=mirror.example.com/quay")
	if err != nil {
		t.Fatal(err)
	}
	if !m.mirrored("busybox:1") || !m.mirrored("index.docker.io/library/busybox") || !m.mirrored("quay.io/x/y:1") || m.mirrored("gcr.io/x/y:1") {
		t.Errorf("mirrored: %+v", m)
	}
	if !reflect.DeepEqual(m.targets, []string{"mirror.example.com/dockerhub", "mirror.example.com/quay"}) {
		t.Errorf("targets %v", m.targets)
	}
	// The proxy refuses these at startup, so a run must not compute coverage
	// for them.
	for _, bad := range []string{"quay.io", "=x.example.com", "quay.io=", "https://quay.io=mirror.example.com/q",
		"quay.io=mirror.example.com/Upper", "quay.io=mirror/cache", "quay.io=https://mirror.example.com/q"} {
		if _, err := parseMirrors(bad); err == nil {
			t.Errorf("parseMirrors(%q) did not fail", bad)
		}
	}
}

// With -mirrors the run knows which registries the proxy mirrors: an image of
// such a registry that is not rewritten is a miss, whatever the annotations
// say, and a chart without annotations misses all its images.
func TestChartImages_MirroredMisses(t *testing.T) {
	m, err := parseMirrors("docker.io=mirror.example.com/dockerhub,quay.io=mirror.example.com/quay,registry.k8s.io=mirror.example.com/k8s")
	if err != nil {
		t.Fatal(err)
	}
	rendered := []byte(`kind: Deployment
spec:
  template:
    spec:
      containers:
      - image: mirror.example.com/quay/jetstack/controller:v1
      - image: registry.k8s.io/ingress-nginx/controller:v1.15.1
      - image: registry.k8s.io/mirror.example.com/dockerhub/ingress-nginx/certgen:v1
      - image: gcr.io/x/y:1
      - image: cr.l5d.io/linkerd/proxy:edge
      - image: quay.io/x/missed:1
      - image: ghcr.io/org/docker.io/tool:1
---
kind: Pod
metadata:
  annotations:
    helm.sh/hook: test-success
spec:
  containers:
  - image: busybox
`)
	ann := map[string]string{
		annotationRewritten: `[{"from":"quay.io/jetstack/controller:v1","to":"mirror.example.com/quay/jetstack/controller:v1"}]`,
		annotationUnmapped: `[{"from":"ingress-nginx/controller:v1.15.1","reason":"implicit-registry-disabled"},` +
			`{"from":"gcr.io/x/y:1","reason":"no-mapping"},{"from":"cr.l5d.io/linkerd","reason":"no-mapping"}]`,
	}
	ci := chartImages(rendered, ann, m)
	got := map[string]RenderedImage{}
	for _, im := range ci.Images {
		got[im.Ref] = RenderedImage{Class: im.Class, Mirrored: im.Mirrored, Reason: im.Reason, TestHook: im.TestHook}
	}
	want := map[string]RenderedImage{
		"mirror.example.com/quay/jetstack/controller:v1":                        {Class: imgRewritten, Mirrored: true},
		"registry.k8s.io/ingress-nginx/controller:v1.15.1":                      {Class: imgUnmappedMirrored, Mirrored: true, Reason: "implicit-registry-disabled"},
		"registry.k8s.io/mirror.example.com/dockerhub/ingress-nginx/certgen:v1": {Class: imgDoubled, Mirrored: true},
		"gcr.io/x/y:1":                 {Class: imgUnmapped, Reason: "no-mapping"},
		"cr.l5d.io/linkerd/proxy:edge": {Class: imgUnmapped, Reason: "no-mapping"},
		"quay.io/x/missed:1":           {Class: imgMissed, Mirrored: true},
		"busybox":                      {Class: imgMissed, Mirrored: true, TestHook: true},
		// A known registry in the path of an unmapped registry: doubled,
		// but no mirrored image the proxy missed.
		"ghcr.io/org/docker.io/tool:1": {Class: imgDoubled},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("images\n%+v\nwant\n%+v", got, want)
	}
	if n := ci.Discovered(); n != 4 {
		t.Errorf("discovered %d, want 4", n)
	}

	// A template that prepends an unmapped registry to a rewritten value
	// still breaks an image the proxy touched.
	k8s, err := parseMirrors("docker.io=mirror.example.com/dockerhub")
	if err != nil {
		t.Fatal(err)
	}
	for _, im := range chartImages(rendered, ann, k8s).Images {
		if im.Ref == "registry.k8s.io/mirror.example.com/dockerhub/ingress-nginx/certgen:v1" && (im.Class != imgDoubled || !im.Mirrored) {
			t.Errorf("target inside an unmapped registry's path: %+v", im)
		}
	}

	ci = chartImages(rendered, nil, m)
	for _, im := range ci.Images {
		if im.Class != imgMissed && im.Class != imgRewritten && im.Class != imgDoubled {
			t.Errorf("no annotations: %s is %s, want missed", im.Ref, im.Class)
		}
	}
}

func TestMissCause(t *testing.T) {
	for _, tc := range []struct {
		im   RenderedImage
		want string
	}{
		{RenderedImage{Class: imgRewritten, Mirrored: true}, ""},
		{RenderedImage{Class: imgUnmapped, Reason: "no-mapping"}, ""},
		{RenderedImage{Class: imgDoubled, Mirrored: true}, "doubled-registry"},
		{RenderedImage{Class: imgDoubled}, ""},
		{RenderedImage{Class: imgUnmappedMirrored, Mirrored: true, Reason: "template"}, "unmapped: template"},
		{RenderedImage{Class: imgMissed, Mirrored: true, TestHook: true}, "not discovered: helm test hook"},
		{RenderedImage{Class: imgMissed, Mirrored: true}, "not discovered"},
		{RenderedImage{Class: imgMissed}, ""},
	} {
		if got := tc.im.missCause(); got != tc.want {
			t.Errorf("%+v: cause %q, want %q", tc.im, got, tc.want)
		}
	}
}

func TestImageStats_RewriteCoverage(t *testing.T) {
	res := []Result{
		{Class: classOK, Sets: []string{setPopular}, Images: &ChartImages{RewriteInfo: true, Images: []RenderedImage{
			{Class: imgRewritten, Mirrored: true}, {Class: imgRewritten, Mirrored: true}, {Class: imgUnmapped},
			{Class: imgUnmappedMirrored, Mirrored: true, Reason: "template"}, {Class: imgDoubled, Mirrored: true},
		}}},
		{Class: classOK, Sets: []string{setPopular}, Images: &ChartImages{ExpectRewrite: true, Images: []RenderedImage{
			{Class: imgMissed, Mirrored: true}, {Class: imgMissed},
		}}},
	}
	all := imageStats(res)[statsAll]
	if all.Mirrored != 5 || all.MirroredRewritten != 2 || all.RewriteCoverage == nil || *all.RewriteCoverage != 40 {
		t.Errorf("rewrite coverage: %+v", all)
	}
	if all.DiscoveryCoverage == nil || *all.DiscoveryCoverage != 100*5.0/7 {
		t.Errorf("discovery coverage %v, want 71.4", all.DiscoveryCoverage)
	}
	if want := map[string]int{"doubled-registry": 1, "unmapped: template": 1, "not discovered": 1}; !reflect.DeepEqual(all.MissCauses, want) {
		t.Errorf("miss causes %v, want %v", all.MissCauses, want)
	}
}

// Old implicit rewriting turned istiod's image: pilot into a full reference
// that the template used as is: the rendered image lost its istio/ namespace
// and its tag, yet started with the target.
func TestCheckUpstream_WrongReference(t *testing.T) {
	m, err := parseMirrors("docker.io=mirror.example.com/dockerhub,quay.io=mirror.example.com/quay")
	if err != nil {
		t.Fatal(err)
	}
	rendered := []byte("kind: Pod\nspec:\n  containers:\n  - image: mirror.example.com/dockerhub/library/pilot\n" +
		"  - image: mirror.example.com/quay/jetstack/controller:v1\n  - image: mirror.example.com/dockerhub/library/nginx:1\n")
	upstream := []byte("kind: Pod\nspec:\n  containers:\n  - image: docker.io/istio/pilot:1.31.0\n" +
		"  - image: quay.io/jetstack/controller:v1\n  - image: nginx:1\n")
	ci := chartImages(rendered, map[string]string{annotationRewritten: `[]`}, m)
	if err := ci.checkUpstream(upstream, m); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, im := range ci.Images {
		got[im.Ref] = im.Class
	}
	want := map[string]string{
		"mirror.example.com/dockerhub/library/pilot":     imgWrongReference,
		"mirror.example.com/quay/jetstack/controller:v1": imgRewritten,
		"mirror.example.com/dockerhub/library/nginx:1":   imgRewritten,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("classes %v, want %v", got, want)
	}
	if c := (RenderedImage{Class: imgWrongReference, Mirrored: true}).missCause(); c != "rewritten to a different reference" {
		t.Errorf("cause %q", c)
	}
}

// Overlapping targets make a rewritten reference ambiguous: it is wrong only
// when no mapping that could have produced it gives an upstream image.
func TestCheckUpstream_OverlappingTargets(t *testing.T) {
	m, err := parseMirrors("docker.io=mirror.example.com/proxy,quay.io=mirror.example.com/proxy/quay")
	if err != nil {
		t.Fatal(err)
	}
	rendered := []byte("kind: Pod\nspec:\n  containers:\n  - image: mirror.example.com/proxy/quay/jetstack/controller:v1\n" +
		"  - image: mirror.example.com/proxy/bitnami/valkey:8\n  - image: mirror.example.com/proxy/quay/other/gone:1\n")
	upstream := []byte("kind: Pod\nspec:\n  containers:\n  - image: quay.io/jetstack/controller:v1\n  - image: bitnami/valkey:8\n")
	ci := chartImages(rendered, map[string]string{annotationRewritten: `[]`}, m)
	if err := ci.checkUpstream(upstream, m); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, im := range ci.Images {
		got[im.Ref] = im.Class
	}
	want := map[string]string{
		"mirror.example.com/proxy/quay/jetstack/controller:v1": imgRewritten,
		"mirror.example.com/proxy/bitnami/valkey:8":            imgRewritten,
		"mirror.example.com/proxy/quay/other/gone:1":           imgWrongReference,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("classes %v, want %v", got, want)
	}
}

// A target path named after its registry, or a repository namespace with a
// dot such as gcr.io/google.com/..., is no doubled registry when the upstream
// chart renders the same reference.
func TestCheckUpstream_RegistryNamesInsideTheTargetOrNamespace(t *testing.T) {
	m, err := parseMirrors("quay.io=mirror.example.com/quay.io,gcr.io=mirror.example.com/gcr")
	if err != nil {
		t.Fatal(err)
	}
	rendered := []byte("kind: Pod\nspec:\n  containers:\n  - image: mirror.example.com/quay.io/jetstack/controller:v1\n" +
		"  - image: mirror.example.com/gcr/google.com/proj/tool:1\n  - image: mirror.example.com/gcr/ghcr.io/x/y:1\n")
	upstream := []byte("kind: Pod\nspec:\n  containers:\n  - image: quay.io/jetstack/controller:v1\n" +
		"  - image: gcr.io/google.com/proj/tool:1\n  - image: ghcr.io/x/y:1\n")
	ci := chartImages(rendered, map[string]string{annotationRewritten: `[]`}, m)
	if err := ci.checkUpstream(upstream, m); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, im := range ci.Images {
		got[im.Ref] = im.Class
	}
	want := map[string]string{
		"mirror.example.com/quay.io/jetstack/controller:v1": imgRewritten,
		"mirror.example.com/gcr/google.com/proj/tool:1":     imgRewritten,
		"mirror.example.com/gcr/ghcr.io/x/y:1":              imgDoubled,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("classes %v, want %v", got, want)
	}
}

func TestParseTarget(t *testing.T) {
	for v, ok := range map[string]bool{"mirror.example.com/q/": true, "localhost:5000": true, "mirror": false, "mirror/cache": false, "https://m.example.com": false, "": false} {
		if _, err := parseTarget(v); (err == nil) != ok {
			t.Errorf("parseTarget(%q) = %v, want ok=%v", v, err, ok)
		}
	}
}

func TestMirrors_PrefixRules(t *testing.T) {
	m, err := parseMirrors("docker.io=h.example.com/hub,docker.io/bitnami=-,docker.io/org/app=h.example.com/hub/moved/app")
	if err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[string]string{
		"h.example.com/hub/grafana/grafana:1": "docker.io/grafana/grafana:1",
		"h.example.com/hub/bitnami/redis:7":   "", // excluded, the proxy never writes it
		"h.example.com/hub/org/app:1":         "", // the longer rule writes another target
	} {
		if got := strings.Join(m.originals(ref), " "); got != want {
			t.Errorf("originals(%s) = %q, want %q", ref, got, want)
		}
	}
	// docker.io/moved/app of the host rule has the same target.
	if got := m.originals("h.example.com/hub/moved/app:1"); !slices.Contains(got, "docker.io/org/app:1") {
		t.Errorf("originals of a whole repository: %v", got)
	}
	if hasPathPrefix("h.example.com:5000/x", "h.example.com") {
		t.Error("a port is taken for a tag")
	}
	only, err := parseMirrors("docker.io=-")
	if err != nil {
		t.Fatal(err)
	}
	if ci := chartImages(nil, nil, only); ci.ExpectRewrite {
		t.Error("an exclusion alone expects rewritten images")
	}
}

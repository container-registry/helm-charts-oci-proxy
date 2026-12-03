package main

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestExtractImages_AllWorkloadKinds(t *testing.T) {
	rendered, err := os.ReadFile("testdata/rendered.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]RenderedImage{}
	imgs, err := extractImages(rendered)
	if err != nil {
		t.Fatal(err)
	}
	for _, im := range imgs {
		got[im.Ref] = im
	}
	want := map[string]RenderedImage{
		"quay.io/jetstack/cert-manager-controller:v1.16.0": {PodSpec: true, Kinds: []string{"Deployment"}},
		"busybox:1.36":                         {PodSpec: true, Kinds: []string{"CronJob", "Deployment"}},
		"registry.k8s.io/kubectl:v1.31.0":      {PodSpec: true, Kinds: []string{"CronJob"}},
		"docker.io/library/debug:1":            {PodSpec: true, Kinds: []string{"Pod"}},
		"ghcr.io/example/agent@sha256:" + sha0: {PodSpec: true, Kinds: []string{"DaemonSet"}},
		"quay.io/prometheus/prometheus:v3.0.0": {PodSpec: false, Kinds: []string{"Prometheus"}},
		"busybox:latest":                       {PodSpec: true, Kinds: []string{"Pod"}, TestHook: true},
	}
	if len(got) != len(want) {
		t.Errorf("got %d images %v, want %d", len(got), keys(got), len(want))
	}
	for ref, w := range want {
		g, ok := got[ref]
		if !ok {
			t.Errorf("missing %s", ref)
			continue
		}
		if g.PodSpec != w.PodSpec || !reflect.DeepEqual(g.Kinds, w.Kinds) || g.TestHook != w.TestHook {
			t.Errorf("%s: pod_spec %v kinds %v test hook %v, want %v %v %v", ref, g.PodSpec, g.Kinds, g.TestHook, w.PodSpec, w.Kinds, w.TestHook)
		}
	}
}

const sha0 = "0000000000000000000000000000000000000000000000000000000000000000"

func keys(m map[string]RenderedImage) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestClassifyImage(t *testing.T) {
	targets := []string{"harbor.example.com"}
	unmapped := []UnmappedEntry{{From: "registry.k8s.io/kubectl:v1.30.0", Reason: "no-mapping"}, {From: "docker.io/library/busybox:1.36", Reason: "no-mapping"},
		{From: "kyverno/kyverno:v1.20.0", Reason: "implicit-registry-disabled"}, {From: "other/thing:1", Reason: "no-mapping"}}
	for _, tc := range []struct {
		ref         string
		rewriteInfo bool
		want        string
	}{
		{"harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1", true, imgRewritten},
		{"harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1", false, imgRewritten},
		{"harbor.example.com/quay-proxy/quay.io/jetstack/cert-manager-controller:v1", true, imgDoubled},
		{"harbor.example.com/harbor.example.com/x/y:1", true, imgDoubled},
		{"docker.io/docker.io/bitnami/redis:7", false, imgDoubled},
		{"harbor.example.com/proxy/ghcr.io/x/y:1", true, imgDoubled},
		{"registry.k8s.io/kubectl:v1.31.0", true, imgUnmapped},
		{"busybox:1.36", true, imgUnmapped},
		{"index.docker.io/library/busybox:1.36", true, imgUnmapped},
		{"quay.io/jetstack/cert-manager-controller:v1", true, imgMissed},
		{"quay.io/jetstack/cert-manager-controller:v1", false, imgNoInfo},
		{"harbor.example.community/x/y:1", true, imgMissed},
		{"reg.kyverno.io/kyverno/kyverno:v1.20.0", true, imgUnmapped},
		{"reg.example.io/other/thing:1", true, imgMissed},
	} {
		ci := &ChartImages{RewriteInfo: tc.rewriteInfo, Unmapped: unmapped}
		im := RenderedImage{Ref: tc.ref}
		if ci.classify(&im, targets, &mirrors{}); im.Class != tc.want {
			t.Errorf("classify(%q, info=%v) = %s, want %s", tc.ref, tc.rewriteInfo, im.Class, tc.want)
		}
	}
}

func TestChartImages_Annotations(t *testing.T) {
	rendered := []byte(`apiVersion: apps/v1
kind: Deployment
spec:
  template:
    spec:
      containers:
      - image: harbor.example.com/quay-proxy/jetstack/controller:v1
      - image: registry.k8s.io/pause:3.10
      - image: ghcr.io/x/y:1
`)
	ann := map[string]string{
		annotationRewritten: `[{"from":"quay.io/jetstack/controller:v1","to":"harbor.example.com/quay-proxy/jetstack/controller:v1"}]`,
		annotationUnmapped:  `[{"from":"registry.k8s.io/pause:3.10","reason":"no-mapping"}]`,
	}

	// Without -mirror-target the target host comes from the rewritten annotation.
	ci := chartImages(rendered, ann, nil)
	if !ci.RewriteInfo || ci.AnnotationError != "" {
		t.Fatalf("rewrite info %v, annotation error %q", ci.RewriteInfo, ci.AnnotationError)
	}
	got := ci.counts()
	want := map[string]int{imgRewritten: 1, imgUnmapped: 1, imgMissed: 1}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("counts %v, want %v", got, want)
	}

	ci = chartImages(rendered, nil, &mirrors{targets: []string{"harbor.example.com"}})
	if got := ci.counts(); ci.RewriteInfo || !reflect.DeepEqual(got, map[string]int{imgRewritten: 1, imgNoInfo: 2}) {
		t.Errorf("no annotations: rewrite info %v counts %v, want false and 1 rewritten, 2 no-rewrite-info", ci.RewriteInfo, got)
	}

	for _, bad := range []string{"not json", `["registry.k8s.io/pause:3.10"]`} {
		ci = chartImages(rendered, map[string]string{annotationUnmapped: bad}, nil)
		if ci.AnnotationError == "" {
			t.Errorf("unmapped annotation %s: no annotation error", bad)
		}
	}
}

func TestRewritesImages(t *testing.T) {
	for v, want := range map[string]bool{"": false, "[]": false, "x": false, `[{"from":"a","to":"b"}]`: true} {
		if got := rewritesImages(map[string]string{annotationRewritten: v}); got != want {
			t.Errorf("rewritesImages(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestImageStats_Coverage(t *testing.T) {
	res := []Result{
		{Class: classOK, Sets: []string{setPopular}, Images: &ChartImages{RewriteInfo: true, Images: []RenderedImage{
			{Class: imgRewritten, PodSpec: true}, {Class: imgUnmapped}, {Class: imgMissed}, {Class: imgDoubled},
		}}},
		// Without rewrite info a -mirror-target still classifies images as
		// rewritten; they are not part of the discovery coverage.
		{Class: classOK, Sets: []string{setPopular, setGraduated}, Images: &ChartImages{Images: []RenderedImage{{Class: imgNoInfo}, {Class: imgRewritten}}}},
		{Class: classOK, Sets: []string{setGraduated}, Images: &ChartImages{RenderError: "helm template: boom"}},
		{Class: classOK, Sets: []string{setGraduated}},
		// Rendered before a later proxy check failed.
		{Class: classProxyBug, Sets: []string{setGraduated}, Images: &ChartImages{RewriteInfo: true, Images: []RenderedImage{{Class: imgMissed}}}},
	}
	s := imageStats(res)
	all := s[statsAll]
	if all.Charts != 3 || all.Rendered != 2 || all.RenderFailed != 1 || all.RewriteInfo != 1 || all.Images != 6 || all.PodSpec != 1 {
		t.Errorf("all: %+v", all)
	}
	if all.DiscoveryCoverage == nil || *all.DiscoveryCoverage != 75 {
		t.Errorf("all coverage %v, want 75", all.DiscoveryCoverage)
	}
	if all.RewriteCoverage != nil {
		t.Errorf("rewrite coverage %v without -mirrors, want none", *all.RewriteCoverage)
	}
	if g := s[setGraduated]; g.Charts != 2 || g.DiscoveryCoverage != nil || percent(g.DiscoveryCoverage) != "n/a" {
		t.Errorf("graduated: %+v", g)
	}
}

// A line longer than the scanner buffer used to end the stream silently, so
// the images after it were never counted.
func TestChartImages_OverlongLineIsARenderError(t *testing.T) {
	old := maxRenderedLine
	maxRenderedLine = 64
	t.Cleanup(func() { maxRenderedLine = old })
	rendered := []byte("kind: Pod\nspec:\n  containers:\n  - image: a.example.com/x:1\n# " + strings.Repeat("x", 100) + "\n---\nkind: Pod\nspec:\n  containers:\n  - image: b.example.com/y:1\n")
	if ci := chartImages(rendered, nil, nil); ci.RenderError == "" {
		t.Errorf("no render error, images %v", ci.Images)
	}
}

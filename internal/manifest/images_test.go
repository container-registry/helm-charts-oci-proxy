package manifest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	regerrors "github.com/container-registry/helm-charts-oci-proxy/internal/errors"
	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sirupsen/logrus"
	"helm.sh/helm/v3/pkg/chart/loader"
)

// switchableSource is a mapping source whose snapshot a test can replace.
type switchableSource struct {
	mu sync.Mutex
	s  *images.Mapping
}

func (s *switchableSource) Mapping(context.Context) *images.Mapping {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.s
}

func (s *switchableSource) set(m map[string]string) {
	s.mu.Lock()
	s.s = images.NewMapping(m)
	s.mu.Unlock()
}

type recordingSink struct {
	mu        sync.Mutex
	rewritten []images.Rewritten
	unmapped  []images.Unmapped
}

func (r *recordingSink) Enqueue(e []images.Rewritten) {
	r.mu.Lock()
	r.rewritten = append(r.rewritten, e...)
	r.mu.Unlock()
}

func (r *recordingSink) Provision(u []images.Unmapped) {
	r.mu.Lock()
	r.unmapped = append(r.unmapped, u...)
	r.mu.Unlock()
}

// nestedArchive is a subchart stored as charts/<x>.tgz.
func nestedArchive(t *testing.T) string {
	return string(tarballOf(t, [][2]string{
		{"nested/Chart.yaml", "apiVersion: v2\nname: nested\nversion: 0.1.0\n"},
		{"nested/values.yaml", "image: quay.io/org/nested:3\n"},
	}))
}

func imageChart(t *testing.T) []byte {
	return tarballOf(t, [][2]string{
		{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\nappVersion: v1.2.3\nannotations:\n  images: |\n    - name: top\n      image: quay.io/org/top:v1.2.3\n"},
		{"demo/templates/cm.yaml", "kind: ConfigMap\n"},
		{"demo/charts/sub/values.yaml", "# sub\nimage:\n  registry: quay.io\n  repository: org/sub\n  tag: \"2\"\n"},
		{"demo/charts/sub/Chart.yaml", "apiVersion: v2\nname: sub\nversion: 0.1.0\n"},
		{"demo/charts/nested-0.1.0.tgz", nestedArchive(t)},
		{"demo/values.yaml", "# top\nimage:\n  repository: quay.io/org/top\nother:\n  image: gcr.io/x/y:1\n"},
	})
}

func archiveEntries(t *testing.T, tgz []byte) (names []string, files map[string]string) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		t.Fatal(err)
	}
	files = map[string]string{}
	tr := tar.NewReader(zr)
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			return names, files
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		names = append(names, hd.Name)
		files[hd.Name] = string(b)
	}
}

func newImageFixture(t *testing.T, tgz []byte) (*streamFixture, *switchableSource, *recordingSink) {
	f := newStreamFixture(t)
	f.serve.Store(tgz)
	src := &switchableSource{}
	src.set(map[string]string{"quay.io": "harbor.example.com/quay-proxy"})
	sink := &recordingSink{}
	f.m.config.Images = &ImageConfig{Source: src, Prewarm: sink, Provision: sink}
	return f, src, sink
}

func manifestOf(t *testing.T, body []byte) ocispec.Manifest {
	t.Helper()
	var man ocispec.Manifest
	if err := json.Unmarshal(body, &man); err != nil {
		t.Fatal(err)
	}
	return man
}

func TestImages_PrepareRewritesAndBlobReplays(t *testing.T) {
	tgz := imageChart(t)
	f, src, sink := newImageFixture(t, tgz)
	before := imagesRewritten.Value()
	_, body := f.manifest(t, "")
	man := manifestOf(t, body)
	d := man.Layers[0].Digest
	if d == digest.FromBytes(tgz) {
		t.Fatal("layer is the upstream archive")
	}

	var rewritten []images.Rewritten
	if err := json.Unmarshal([]byte(man.Annotations[AnnotationImagesRewritten]), &rewritten); err != nil {
		t.Fatalf("rewritten annotation: %v: %q", err, man.Annotations[AnnotationImagesRewritten])
	}
	want := []images.Rewritten{
		{From: "quay.io/org/top:v1.2.3", To: "harbor.example.com/quay-proxy/org/top:v1.2.3"},
		{From: "quay.io/org/sub:2", To: "harbor.example.com/quay-proxy/org/sub:2"},
	}
	if len(rewritten) != len(want) || rewritten[0] != want[0] || rewritten[1] != want[1] {
		t.Errorf("rewritten %+v, want %+v", rewritten, want)
	}
	var unmapped []images.Unmapped
	_ = json.Unmarshal([]byte(man.Annotations[AnnotationImagesUnmapped]), &unmapped)
	if len(unmapped) != 2 || unmapped[0] != (images.Unmapped{From: "demo/charts/nested-0.1.0.tgz", Reason: images.ReasonNestedArchive}) ||
		unmapped[1] != (images.Unmapped{From: "gcr.io/x/y:1", Reason: images.ReasonNoMapping}) {
		t.Errorf("unmapped %+v", unmapped)
	}
	if !strings.Contains(man.Annotations["images"], "harbor.example.com/quay-proxy/org/top:v1.2.3") {
		t.Errorf("images annotation %q", man.Annotations["images"])
	}
	if got := imagesRewritten.Value() - before; got != 2 {
		t.Errorf("images_rewritten grew by %d, want 2", got)
	}
	if len(sink.rewritten) != 2 || len(sink.unmapped) != 2 {
		t.Errorf("prewarm %v, provision %v", sink.rewritten, sink.unmapped)
	}

	// The mapping changes after the manifest was served; the blob still
	// carries the bytes of the first preparation.
	src.set(map[string]string{"quay.io": "other.example.com/q"})
	layer := readLayer(t, f, d)
	if digest.FromBytes(layer) != d {
		t.Fatal("replayed layer does not match its digest")
	}
	names, files := archiveEntries(t, layer)
	upNames, upFiles := archiveEntries(t, tgz)
	if strings.Join(names, ",") != strings.Join(upNames, ",") {
		t.Errorf("entry order changed: %v", names)
	}
	if files["demo/values.yaml"] != "# top\nimage:\n  repository: harbor.example.com/quay-proxy/org/top\nother:\n  image: gcr.io/x/y:1\n" {
		t.Errorf("values.yaml %q", files["demo/values.yaml"])
	}
	if files["demo/charts/sub/values.yaml"] != "# sub\nimage:\n  registry: harbor.example.com/quay-proxy\n  repository: org/sub\n  tag: \"2\"\n" {
		t.Errorf("sub values.yaml %q", files["demo/charts/sub/values.yaml"])
	}
	for _, n := range []string{"demo/charts/nested-0.1.0.tgz", "demo/templates/cm.yaml", "demo/charts/sub/Chart.yaml"} {
		if files[n] != upFiles[n] {
			t.Errorf("%s changed", n)
		}
	}
}

func TestImages_NothingRewrittenServesUpstreamBytes(t *testing.T) {
	tgz := imageChart(t)
	f, src, _ := newImageFixture(t, tgz)
	src.set(map[string]string{"docker.io": "harbor.example.com/dh"})
	_, body := f.manifest(t, "")
	man := manifestOf(t, body)
	if man.Layers[0].Digest != digest.FromBytes(tgz) {
		t.Fatal("layer is not the upstream archive")
	}
	if _, ok := man.Annotations[AnnotationImagesRewritten]; ok {
		t.Error("rewritten annotation on a chart with nothing rewritten")
	}
	if !bytes.Equal(readLayer(t, f, man.Layers[0].Digest), tgz) {
		t.Fatal("layer bytes differ from upstream")
	}
}

func TestImages_FailureServesImagesUnchanged(t *testing.T) {
	tgz := tarballOf(t, [][2]string{
		{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
		{"demo/values.yaml", "image:\n  repository: quay.io/a/b\n  repository: quay.io/a/c\n"},
	})
	f, _, _ := newImageFixture(t, tgz)
	before := imageRewriteFailures.Value()
	_, body := f.manifest(t, "")
	man := manifestOf(t, body)
	if man.Layers[0].Digest != digest.FromBytes(tgz) {
		t.Fatal("layer is not the upstream archive")
	}
	if _, ok := man.Annotations[AnnotationImagesUnmapped]; ok {
		t.Error("annotation on a chart whose rewrite failed")
	}
	if got := imageRewriteFailures.Value() - before; got != 1 {
		t.Errorf("image_rewrite_failures grew by %d, want 1", got)
	}
}

func TestImages_WithDependencyRewrite(t *testing.T) {
	tgz := tarballOf(t, [][2]string{
		{"demo/Chart.yaml", chartWithDependency("demo", "https://top.example.com/charts")},
		{"demo/values.yaml", "image: quay.io/a/b:1\n"},
	})
	f, _, _ := newImageFixture(t, tgz)
	f.m.config.RewriteDependencies, f.m.config.ProxyHost = true, "proxy.example.com"
	_, body := f.manifest(t, "")
	d := manifestOf(t, body).Layers[0].Digest
	layer := readLayer(t, f, d)
	_, files := archiveEntries(t, layer)
	if !strings.Contains(files["demo/Chart.yaml"], "oci://proxy.example.com/top.example.com/charts") {
		t.Errorf("Chart.yaml %q", files["demo/Chart.yaml"])
	}
	if files["demo/values.yaml"] != "image: harbor.example.com/quay-proxy/a/b:1\n" {
		t.Errorf("values.yaml %q", files["demo/values.yaml"])
	}
}

func TestIsChartDir(t *testing.T) {
	for dir, want := range map[string]bool{
		".": true, "charts/sub": true, "charts/sub/charts/x": true,
		"charts": false, "templates": false, "charts/sub/templates": false, "files/charts/x": false,
	} {
		if got := isChartDir(dir); got != want {
			t.Errorf("isChartDir(%q) = %v", dir, got)
		}
	}
}

// A version is prepared again once MANIFEST_CACHE_TTL passed, so a mapping
// change reaches it after at most IMAGE_MAPPING_TTL plus MANIFEST_CACHE_TTL.
// The manifest digest served before keeps resolving until cleanup.
func TestExpiredVersionIsPreparedAgain(t *testing.T) {
	f := newStreamFixture(t)
	f.m.config.CacheTTL = 20 * time.Millisecond
	first, _ := f.manifest(t, "")
	if n := f.downloads.Load(); n != 1 {
		t.Fatalf("%d downloads, want 1", n)
	}
	f.manifest(t, "")
	if n := f.downloads.Load(); n != 1 {
		t.Fatalf("%d downloads within the TTL, want 1", n)
	}
	time.Sleep(30 * time.Millisecond)
	f.manifest(t, "")
	if n := f.downloads.Load(); n != 2 {
		t.Fatalf("%d downloads after the TTL, want 2", n)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v2/"+f.repo+"/manifests/"+first, nil)
	if err := f.m.Handle(rec, req); err != nil {
		t.Fatalf("manifest by digest after expiry: %v", err)
	}
	if n := f.downloads.Load(); n != 2 {
		t.Errorf("a digest lookup prepared again: %d downloads", n)
	}
}

// A panic while rewriting untrusted chart content must not take the process
// down: the chart is served with its images unchanged and counted.
func TestImages_PanicServesImagesUnchanged(t *testing.T) {
	orig := rewriteValues
	rewriteValues = func(context.Context, []byte, string, images.Options) ([]images.Splice, []images.Finding, images.Layout, error) {
		panic("boom")
	}
	t.Cleanup(func() { rewriteValues = orig })
	tgz := imageChart(t)
	f, _, _ := newImageFixture(t, tgz)
	before := imageRewriteFailures.Value()
	_, body := f.manifest(t, "")
	if d := manifestOf(t, body).Layers[0].Digest; d != digest.FromBytes(tgz) {
		t.Fatalf("layer %s, want the upstream archive", d)
	}
	if got := imageRewriteFailures.Value() - before; got != 1 {
		t.Errorf("image_rewrite_failures grew by %d, want 1", got)
	}
}

// Preparing a version again after MANIFEST_CACHE_TTL with the same result
// must not log or count its images again. Pre-warming sees every preparation,
// so a failed pre-warm is retried; the Prewarmer skips what is pending or
// recently warmed.
func TestImages_UnchangedReportIsHandledOnce(t *testing.T) {
	f, src, sink := newImageFixture(t, imageChart(t))
	f.m.config.CacheTTL = 20 * time.Millisecond
	before := imagesRewritten.Value()
	f.manifest(t, "")
	time.Sleep(30 * time.Millisecond)
	f.manifest(t, "")
	if n := f.downloads.Load(); n != 2 {
		t.Fatalf("%d preparations, want 2", n)
	}
	sink.mu.Lock()
	rw, um := len(sink.rewritten), len(sink.unmapped)
	sink.mu.Unlock()
	if imagesRewritten.Value()-before != 2 {
		t.Errorf("counted twice: images_rewritten +%d", imagesRewritten.Value()-before)
	}
	if rw != 4 {
		t.Errorf("prewarm saw %d rewritten, want 4: an unchanged report must still be handed over for retries", rw)
	}
	// Provisioning spaces its own retries, so it sees every preparation.
	if um != 4 {
		t.Errorf("provision saw %d unmapped, want 4", um)
	}
	// A changed result is handled again.
	src.set(map[string]string{"quay.io": "other.example.com/q"})
	time.Sleep(30 * time.Millisecond)
	f.manifest(t, "")
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.rewritten) != 6 || sink.rewritten[4].To != "other.example.com/q/org/top:v1.2.3" {
		t.Errorf("changed mapping not handled: prewarm %v", sink.rewritten)
	}
	if imagesRewritten.Value()-before != 4 {
		t.Errorf("changed report not counted: images_rewritten +%d", imagesRewritten.Value()-before)
	}
}

// A target that is not a valid start of a plain YAML scalar, such as a
// bracketed IPv6 address, must not produce a values.yaml Helm cannot parse:
// the chart is served with its images unchanged.
func TestImages_RewriteThatBreaksYAMLServesImagesUnchanged(t *testing.T) {
	for name, values := range map[string]string{
		"image string": "image: quay.io/a/b:1\n",
		"registry key": "image:\n  registry: quay.io\n  repository: a/b\n  tag: \"1\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			tgz := tarballOf(t, [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
				{"demo/values.yaml", values},
			})
			f, src, _ := newImageFixture(t, tgz)
			src.set(map[string]string{"quay.io": "[fd00::1]:5000/q"})
			before := imageRewriteFailures.Value()
			_, body := f.manifest(t, "")
			man := manifestOf(t, body)
			if man.Layers[0].Digest != digest.FromBytes(tgz) {
				t.Fatal("layer is not the upstream archive")
			}
			if !bytes.Equal(readLayer(t, f, man.Layers[0].Digest), tgz) {
				t.Fatal("layer bytes differ from upstream")
			}
			if got := imageRewriteFailures.Value() - before; got != 1 {
				t.Errorf("image_rewrite_failures grew by %d, want 1", got)
			}
		})
	}
}

// A Bitnami chart whose images annotation cannot be rewritten must not have
// its values rewritten either: common.errors.insecureImages would then fail
// the install. The chart is served as upstream and every image is reported.
func TestImages_UnrewritableImagesAnnotationKeepsValues(t *testing.T) {
	tgz := tarballOf(t, [][2]string{
		{"valkey/Chart.yaml", "apiVersion: v2\nname: valkey\nversion: 2.2.3\nannotations:\n" +
			`  images: "- name: valkey\n  image: docker.io/bitnami/valkey:8.0.2\n- name: other\n  image: gcr.io/x/y:1\n"` + "\n"},
		{"valkey/values.yaml", "image:\n  registry: docker.io\n  repository: bitnami/valkey\n  tag: 8.0.2\n"},
	})
	f, src, sink := newImageFixture(t, tgz)
	src.set(map[string]string{"docker.io": "harbor.example.com/dockerhub-proxy"})
	before := imageRewriteFailures.Value()
	_, body := f.manifest(t, "")
	man := manifestOf(t, body)
	if man.Layers[0].Digest != digest.FromBytes(tgz) {
		t.Fatal("layer is not the upstream archive")
	}
	if !bytes.Equal(readLayer(t, f, man.Layers[0].Digest), tgz) {
		t.Fatal("layer bytes differ from upstream")
	}
	if a, ok := man.Annotations[AnnotationImagesRewritten]; ok {
		t.Errorf("rewritten annotation %s", a)
	}
	var unmapped []images.Unmapped
	if err := json.Unmarshal([]byte(man.Annotations[AnnotationImagesUnmapped]), &unmapped); err != nil {
		t.Fatalf("unmapped annotation: %v: %q", err, man.Annotations[AnnotationImagesUnmapped])
	}
	want := map[images.Unmapped]bool{
		{From: "docker.io/bitnami/valkey:8.0.2", Reason: images.ReasonImagesAnnotation}: true,
		{From: "gcr.io/x/y:1", Reason: images.ReasonNoMapping}:                          true,
	}
	for _, u := range unmapped {
		if !want[images.Unmapped{From: u.From, Reason: u.Reason}] {
			t.Errorf("unexpected unmapped entry %+v", u)
		}
		delete(want, images.Unmapped{From: u.From, Reason: u.Reason})
	}
	if len(want) > 0 {
		t.Errorf("missing unmapped entries %v in %+v", want, unmapped)
	}
	if got := imageRewriteFailures.Value() - before; got != 1 {
		t.Errorf("image_rewrite_failures grew by %d, want 1", got)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.rewritten) != 0 {
		t.Errorf("pre-warmed %v", sink.rewritten)
	}
}

// A values.yaml Helm cannot parse makes the chart invalid with or without
// image rewriting: it is not an image rewrite failure and needs no second
// download.
func TestImages_InvalidValuesIsNotAnImageFailure(t *testing.T) {
	tgz := tarballOf(t, [][2]string{
		{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
		{"demo/values.yaml", "image: quay.io/a/b:1\nbroken: [\n"},
	})
	f, _, _ := newImageFixture(t, tgz)
	before := imageRewriteFailures.Value()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v2/"+f.repo+"/manifests/1.0.0", nil)
	var rerr *regerrors.RegError
	if err := f.m.Handle(rec, req); !stderrors.As(err, &rerr) || rerr.Status != http.StatusBadGateway {
		t.Fatalf("got %v, want 502", err)
	}
	if got := imageRewriteFailures.Value() - before; got != 0 {
		t.Errorf("image_rewrite_failures grew by %d, want 0", got)
	}
	if n := f.downloads.Load(); n != 1 {
		t.Errorf("%d downloads, want 1", n)
	}
}

// panickingLog panics on the log line of the dependency rewrite, which is not
// image code.
type panickingLog struct{ logrus.StdLogger }

func (l panickingLog) Printf(format string, v ...interface{}) {
	if strings.HasPrefix(format, "debug: rewriting OCI dependency") {
		panic("dependency rewrite")
	}
	l.StdLogger.Printf(format, v...)
}

// A panic outside the image code is a failure of the rewrite itself, not of
// the image rewrite: the chart is served as published and not counted.
func TestImages_PanicOutsideImageCodeIsNotAnImageFailure(t *testing.T) {
	tgz := tarballOf(t, [][2]string{
		{"demo/Chart.yaml", chartWithDependency("demo", "oci://registry.example.com/charts")},
		{"demo/values.yaml", "image: quay.io/a/b:1\n"},
	})
	f, _, _ := newImageFixture(t, tgz)
	f.m.config.RewriteDependencies, f.m.config.ProxyHost = true, "proxy.example.com"
	f.m.log = panickingLog{f.m.log}
	before := imageRewriteFailures.Value()
	_, body := f.manifest(t, "")
	if d := manifestOf(t, body).Layers[0].Digest; d != digest.FromBytes(tgz) {
		t.Fatalf("layer %s, want the upstream archive", d)
	}
	if got := imageRewriteFailures.Value() - before; got != 0 {
		t.Errorf("image_rewrite_failures grew by %d, want 0", got)
	}
	if n := f.downloads.Load(); n != 2 {
		t.Errorf("%d downloads, want 2: the rewrite, then the chart as published", n)
	}
}

// A registry-only key is rewritten together with the images annotation and
// reported as a partial entry; pre-warming gets it flagged Partial and skips
// it.
func TestImages_RegistryOnlyKeyIsReportedNotPrewarmed(t *testing.T) {
	tgz := tarballOf(t, [][2]string{
		{"cm/Chart.yaml", "apiVersion: v2\nname: cm\nversion: 1.0.0\nappVersion: v1.21.3\nannotations:\n" +
			"  images: |\n    - name: controller\n      image: quay.io/jetstack/cert-manager-controller:v1.21.3\n"},
		{"cm/values.yaml", "imageRegistry: quay.io\nimageNamespace: jetstack\nimage:\n  name: cert-manager-controller\n  repository: \"\"\n"},
	})
	f, src, sink := newImageFixture(t, tgz)
	src.set(map[string]string{"quay.io": "harbor.example.com/quay-proxy"})
	_, body := f.manifest(t, "")
	man := manifestOf(t, body)
	var rewritten []images.Rewritten
	if err := json.Unmarshal([]byte(man.Annotations[AnnotationImagesRewritten]), &rewritten); err != nil {
		t.Fatalf("rewritten annotation: %v: %q", err, man.Annotations[AnnotationImagesRewritten])
	}
	want := []images.Rewritten{
		{From: "quay.io/jetstack/cert-manager-controller:v1.21.3", To: "harbor.example.com/quay-proxy/jetstack/cert-manager-controller:v1.21.3"},
		{From: "quay.io", To: "harbor.example.com/quay-proxy"},
	}
	if !slices.Equal(rewritten, want) {
		t.Errorf("rewritten %+v, want %+v", rewritten, want)
	}
	_, files := archiveEntries(t, readLayer(t, f, man.Layers[0].Digest))
	if !strings.HasPrefix(files["cm/values.yaml"], "imageRegistry: harbor.example.com/quay-proxy\n") {
		t.Errorf("values.yaml %q", files["cm/values.yaml"])
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.rewritten) != 2 || sink.rewritten[1].Partial != true || sink.rewritten[0].Partial {
		t.Errorf("handed to pre-warming %+v", sink.rewritten)
	}
}

// A rewrite can push a chart that fits Helm's total size limit over it; the
// chart is then served with its images unchanged rather than not at all.
func TestImages_RewriteOverChartSizeLimitServesImagesUnchanged(t *testing.T) {
	chartYAML := "apiVersion: v2\nname: demo\nversion: 1.0.0\n"
	values := "image: quay.io/a/b:1\n"
	tgz := tarballOf(t, [][2]string{{"demo/Chart.yaml", chartYAML}, {"demo/values.yaml", values}})
	old := loader.MaxDecompressedChartSize
	t.Cleanup(func() { loader.MaxDecompressedChartSize = old })
	loader.MaxDecompressedChartSize = int64(len(chartYAML)+len(values)) + 1
	f, _, _ := newImageFixture(t, tgz)
	before := imageRewriteFailures.Value()
	_, body := f.manifest(t, "")
	if d := manifestOf(t, body).Layers[0].Digest; d != digest.FromBytes(tgz) {
		t.Fatalf("layer %s, want the upstream archive", d)
	}
	if got := imageRewriteFailures.Value() - before; got != 1 {
		t.Errorf("image_rewrite_failures grew by %d, want 1", got)
	}
}

// A broken upstream stream is not retried without image rewriting.
func TestImages_TruncatedUpstreamIsNotRetriedWithoutImages(t *testing.T) {
	tgz := tarballOf(t, [][2]string{
		{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
		{"demo/values.yaml", "image: quay.io/a/b:1\n"},
		{"demo/templates/big.yaml", strings.Repeat("# filler line that does not compress away\n", 4000)},
	})
	f, _, _ := newImageFixture(t, tgz[:len(tgz)/2])
	before := imageRewriteFailures.Value()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v2/"+f.repo+"/manifests/1.0.0", nil)
	if err := f.m.Handle(rec, req); err == nil {
		t.Fatal("served a truncated chart")
	}
	if got := imageRewriteFailures.Value() - before; got != 0 {
		t.Errorf("image_rewrite_failures grew by %d, want 0", got)
	}
	if n := f.downloads.Load(); n != 1 {
		t.Errorf("%d downloads, want 1", n)
	}
}

func TestImages_ChartYAMLOverFileSizeLimitServesImagesUnchanged(t *testing.T) {
	chartYAML := "apiVersion: v2\nname: demo\nversion: 1.0.0\nannotations:\n  images: |\n    - name: a\n      image: quay.io/a/b:1\n"
	tgz := tarballOf(t, [][2]string{{"demo/Chart.yaml", chartYAML}, {"demo/values.yaml", "x: 1\n"}})
	old := loader.MaxDecompressedFileSize
	t.Cleanup(func() { loader.MaxDecompressedFileSize = old })
	loader.MaxDecompressedFileSize = int64(len(chartYAML)) + 1
	f, _, _ := newImageFixture(t, tgz)
	before := imageRewriteFailures.Value()
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v2/"+f.repo+"/manifests/1.0.0", nil)
	if err := f.m.Handle(rec, req); err != nil {
		t.Fatalf("a Chart.yaml the image rewrite makes too large failed the chart: %v", err)
	}
	if d := manifestOf(t, rec.Body.Bytes()).Layers[0].Digest; d != digest.FromBytes(tgz) {
		t.Fatalf("layer %s, want the upstream archive", d)
	}
	if got := imageRewriteFailures.Value() - before; got != 1 {
		t.Errorf("image_rewrite_failures grew by %d, want 1", got)
	}
}

// A parent's own image that a subchart's unrewritable annotation also lists
// does not touch what the subchart renders.
func TestImages_AnnotationIsCheckedAgainstItsChartsValues(t *testing.T) {
	escaped := "  images: \"- name: x\\n  image: quay.io/org/x:1\\n\"\n"
	for _, tc := range []struct {
		name, parentValues string
		rewritten          bool
	}{
		{"the parent's own image", "image: quay.io/org/x:1\n", true},
		{"the parent overrides the subchart's image", "sub:\n  image: quay.io/org/x:1\n", false},
		// Helm passes the parent's global values to every subchart.
		{"the parent's global image", "global:\n  image:\n    repository: quay.io/org/x\n    tag: \"1\"\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tgz := tarballOf(t, [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
				{"demo/values.yaml", tc.parentValues},
				{"demo/charts/sub/Chart.yaml", "apiVersion: v2\nname: sub\nversion: 0.1.0\nannotations:\n" + escaped},
				{"demo/charts/sub/values.yaml", "image: quay.io/org/other:1\n"},
			})
			f, _, _ := newImageFixture(t, tgz)
			_, body := f.manifest(t, "")
			man := manifestOf(t, body)
			if got := man.Layers[0].Digest != digest.FromBytes(tgz); got != tc.rewritten {
				t.Errorf("rewritten %v, want %v; unmapped %s", got, tc.rewritten, man.Annotations[AnnotationImagesUnmapped])
			}
		})
	}
}

func TestImages_AnnotationCheckHasAWorkBudget(t *testing.T) {
	var values, ann strings.Builder
	ann.WriteString("apiVersion: v2\nname: demo\nversion: 1.0.0\nannotations:\n  images: |\n")
	for i := range 3000 {
		fmt.Fprintf(&values, "i%d:\n  image: quay.io/a/i%d:1\n", i, i)
		fmt.Fprintf(&ann, "    - name: i%d\n      image: quay.io/a/i%d:1\n", i, i)
	}
	tgz := tarballOf(t, [][2]string{{"demo/Chart.yaml", ann.String()}, {"demo/values.yaml", values.String()}})
	f, _, _ := newImageFixture(t, tgz)
	before := imageRewriteFailures.Value()
	_, body := f.manifest(t, "")
	if d := manifestOf(t, body).Layers[0].Digest; d != digest.FromBytes(tgz) {
		t.Fatalf("layer %s, want the upstream archive", d)
	}
	if got := imageRewriteFailures.Value() - before; got != 1 {
		t.Errorf("image_rewrite_failures grew by %d, want 1", got)
	}
}

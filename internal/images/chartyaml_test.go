package images

import (
	"slices"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"sigs.k8s.io/yaml"
)

const valkeyChartYAML = `annotations:
  category: Database
  images: |
    - name: kubectl
      image: docker.io/bitnami/kubectl:1.32.0-debian-12-r0
    - name: valkey
      image: docker.io/bitnami/valkey:8.0.2-debian-12-r0
    - name: other
      image: gcr.io/x/y:1
  licenses: Apache-2.0
apiVersion: v2
appVersion: 8.0.2
name: valkey
version: 2.2.3
`

func TestRewriteChartYAMLImagesAnnotation(t *testing.T) {
	splices, findings, appVersion := RewriteChartYAML(t.Context(), []byte(valkeyChartYAML), "valkey", Options{Mapping: testMapping})
	out := Apply([]byte(valkeyChartYAML), splices)
	if appVersion != "8.0.2" {
		t.Errorf("appVersion %q", appVersion)
	}
	want := strings.NewReplacer(
		"image: docker.io/bitnami/kubectl", "image: harbor.example.com/dockerhub-proxy/bitnami/kubectl",
		"image: docker.io/bitnami/valkey", "image: harbor.example.com/dockerhub-proxy/bitnami/valkey",
	).Replace(valkeyChartYAML)
	if string(out) != want {
		t.Fatalf("Chart.yaml:\n%s\nwant:\n%s", out, want)
	}
	var md chart.Metadata
	if err := yaml.Unmarshal(out, &md); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md.Annotations["images"], "image: harbor.example.com/dockerhub-proxy/bitnami/valkey:8.0.2-debian-12-r0\n") {
		t.Errorf("parsed annotation: %q", md.Annotations["images"])
	}
	rep := Resolve(findings, func(string) string { return "" })
	if len(rep.Rewritten) != 2 || len(rep.Unmapped) != 1 || rep.Unmapped[0].Reason != ReasonNoMapping {
		t.Errorf("report %+v", rep)
	}
}

func TestRewriteChartYAMLArtifactHubAndQuoted(t *testing.T) {
	in := "name: a\nversion: 0.1.0\nannotations:\n  artifacthub.io/images: |-\n      - name: nginx\n        image: \"docker.io/bitnami/nginx:1\"\n" +
		"  images: '[{name: x, image: quay.io/x/y:1}]'\n"
	splices, findings, _ := RewriteChartYAML(t.Context(), []byte(in), "a", Options{Mapping: testMapping})
	out := Apply([]byte(in), splices)
	want := "name: a\nversion: 0.1.0\nannotations:\n  artifacthub.io/images: |-\n      - name: nginx\n        image: \"harbor.example.com/dockerhub-proxy/bitnami/nginx:1\"\n" +
		"  images: '[{name: x, image: harbor.example.com/quay-proxy/x/y:1}]'\n"
	if string(out) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	if len(findings) != 2 {
		t.Errorf("findings %+v", findings)
	}
}

func TestRewriteChartYAMLFoldedIsSkipped(t *testing.T) {
	in := "name: a\nannotations:\n  images: >\n    - name: x\n\n      image: quay.io/x/y:1\n"
	out, findings, _ := RewriteChartYAML(t.Context(), []byte(in), "a", Options{Mapping: testMapping})
	if out != nil {
		t.Fatalf("folded annotation rewritten: %+v", out)
	}
	rep := Resolve(findings, func(string) string { return "" })
	if len(rep.Unmapped) != 1 || rep.Unmapped[0].Reason != ReasonBlockScalar {
		t.Errorf("report %+v", rep)
	}
}

func TestRewriteChartYAMLWithoutAnnotation(t *testing.T) {
	out, findings, appVersion := RewriteChartYAML(t.Context(), []byte("name: a\nappVersion: v1.17.1\n"), "a", Options{Mapping: testMapping})
	if out != nil || findings != nil || appVersion != "v1.17.1" {
		t.Errorf("got %+v %v %q", out, findings, appVersion)
	}
	if out, _, _ := RewriteChartYAML(t.Context(), []byte("a: [\n"), "a", Options{Mapping: testMapping}); out != nil {
		t.Error("broken Chart.yaml rewritten")
	}
}

func TestParseMirrors(t *testing.T) {
	s, err := ParseMirrors("docker.io=harbor.example.com/dockerhub-proxy, quay.io=harbor.example.com:8443/a/b,localhost:5000=m.example.com,ghcr.io=mirror:5000/g,gcr.io=localhost/g,k8s.io=10.0.0.1/k")
	if err != nil {
		t.Fatal(err)
	}
	if tg, ok := s.Lookup("registry-1.docker.io"); !ok || tg != "harbor.example.com/dockerhub-proxy" {
		t.Errorf("docker.io: %+v %v", tg, ok)
	}
	if tg, _ := s.Lookup("quay.io"); tg != "harbor.example.com:8443/a/b" {
		t.Errorf("quay.io: %+v", tg)
	}
	for _, bad := range []string{
		"https://quay.io=harbor.example.com/quay-proxy",
		"quay.io/jetstack=harbor.example.com/quay-proxy",
		"quay.io=https://harbor.example.com/quay-proxy",
		"quay.io=harbor.example.com:99999/quay-proxy",
		"quay.io=harbor.example.com:/quay-proxy",
		"quay.io:=harbor.example.com/quay-proxy",
		"quay.io=harbor.example.com:+443/quay-proxy",
		"quay.io=",
		"quay.io",
		"quay.io=harbor.example.com/Upper",
		"quay.io=a.example.com,quay.io=b.example.com",
		"docker.io=[fd00::1]:5000/dh",
		"docker.io=[fd00::1]",
		"quay.io=mirror/cache",
		"quay.io=mirror",
		"quay=harbor.example.com/quay-proxy",
	} {
		if _, err := ParseMirrors(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	_, err = ParseMirrors("https://quay.io=harbor.example.com/a,ghcr.io=https://harbor.example.com/b")
	if err == nil || !strings.Contains(err.Error(), "https://quay.io") || !strings.Contains(err.Error(), "https://harbor.example.com/b") {
		t.Errorf("every invalid entry must be reported: %v", err)
	}
}

func TestMergedStaticWins(t *testing.T) {
	static := NewMapping(map[string]string{"quay.io": "mirror.example.com/static-quay"})
	harbor := NewMapping(map[string]string{"quay.io": "harbor.example.com/quay-proxy", "hub.docker.com": "harbor.example.com/dh"})
	s := Merged{Static{static}, Static{harbor}}.Mapping(t.Context())
	if tg, _ := s.Lookup("quay.io"); tg != "mirror.example.com/static-quay" {
		t.Errorf("quay.io %+v", tg)
	}
	if tg, ok := s.Lookup("docker.io"); !ok || tg != "harbor.example.com/dh" {
		t.Errorf("docker.io %+v", tg)
	}
	if !slices.Equal([]string{"docker.io"}, []string{CanonicalHost("Index.Docker.IO")}) {
		t.Error("CanonicalHost")
	}
}

// Bitnami's common.errors.insecureImages fails a chart whose rendered image
// is not in its images annotation, so a values rewrite whose annotation entry
// stays as it was, or the other way round, is a conflict.
func TestAnnotationConflicts(t *testing.T) {
	const registryOnlyValues = "imageRegistry: quay.io\nimageNamespace: jetstack\nimage:\n  name: c\n  tag: \"1\"\n"
	const values = "image:\n  registry: docker.io\n  repository: bitnami/valkey\n  tag: \"1\"\n"
	chartYAML := func(images string) string {
		return "name: valkey\nversion: 1.0.0\nannotations:\n  images: " + images + "\n"
	}
	opt := Options{Mapping: testMapping}
	for _, tc := range []struct {
		name, chart, values string
		want                []string
	}{
		{name: "literal block, rewritten with values", chart: chartYAML("|\n    - name: valkey\n      image: docker.io/bitnami/valkey:1"), values: values},
		{name: "double-quoted with escapes", chart: chartYAML(`"- name: valkey\n  image: docker.io/bitnami/valkey:1\n"`), values: values,
			want: []string{"docker.io/bitnami/valkey"}},
		{name: "folded", chart: chartYAML(">\n    - name: valkey\n\n      image: docker.io/bitnami/valkey:1"), values: values,
			want: []string{"docker.io/bitnami/valkey"}},
		{name: "not a YAML list", chart: chartYAML("'docker.io/bitnami/valkey:1 [unparsed'"), values: values,
			want: []string{"docker.io/bitnami/valkey"}},
		{name: "annotation rewritten, values escaped", chart: chartYAML("|\n    - name: valkey\n      image: docker.io/bitnami/valkey:1"),
			values: "image:\n  registry: \"\\x64ocker.io\"\n  repository: bitnami/valkey\n", want: []string{"docker.io/bitnami/valkey"}},
		{name: "image not listed", chart: chartYAML("|\n    - name: other\n      image: docker.io/bitnami/other:1"), values: values},
		{name: "unmapped on both sides", chart: chartYAML("|\n    - image: gcr.io/x/y:1"), values: "image: gcr.io/x/y:1\n"},
		{name: "registry-only key, annotation rewritten", chart: chartYAML("|\n    - name: c\n      image: quay.io/jetstack/c:1"),
			values: registryOnlyValues},
		{name: "registry-only key, annotation escaped", chart: chartYAML(`"- name: c\n  image: quay.io/jetstack/c:1\n"`),
			values: registryOnlyValues, want: []string{"quay.io"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			splices, _, _ := RewriteChartYAML(t.Context(), []byte(tc.chart), "valkey", opt)
			_, vf, _, err := RewriteValues(t.Context(), []byte(tc.values), "valkey", opt)
			if err != nil {
				t.Fatal(err)
			}
			before, after := imagesAnnotation(t, tc.chart), imagesAnnotation(t, string(Apply([]byte(tc.chart), splices)))
			if got := AnnotationConflicts(vf, before, after); !slices.Equal(got, tc.want) {
				t.Errorf("conflicts %q, want %q\nannotation after: %q", got, tc.want, after)
			}
		})
	}
}

func imagesAnnotation(t *testing.T, chartYAML string) string {
	t.Helper()
	var md chart.Metadata
	if err := yaml.Unmarshal([]byte(chartYAML), &md); err != nil {
		t.Fatal(err)
	}
	return md.Annotations["images"]
}

func TestRewriteChartYAMLHelmShImages(t *testing.T) {
	in := "name: podinfo\nversion: 6.0.0\nappVersion: 6.0.0\nannotations:\n  helm.sh/images: |\n" +
		"    - name: podinfo\n      image: ghcr.io/stefanprodan/podinfo:6.0.0\n" +
		"    - name: zookeeper\n      image: docker.io/bitnami/zookeeper:3.7.0\n      dependency: zookeeper\n"
	splices, findings, _ := RewriteChartYAML(t.Context(), []byte(in), "podinfo", Options{Mapping: testMapping})
	out := string(Apply([]byte(in), splices))
	want := strings.NewReplacer(
		"image: ghcr.io/", "image: harbor.example.com/ghcr-proxy/",
		"image: docker.io/", "image: harbor.example.com/dockerhub-proxy/",
	).Replace(in)
	if out != want {
		t.Fatalf("Chart.yaml:\n%s\nwant:\n%s", out, want)
	}
	if rep := Resolve(findings, func(string) string { return "" }); len(rep.Rewritten) != 2 {
		t.Errorf("report %+v", rep)
	}
}

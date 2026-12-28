package images

import (
	"slices"
	"strings"
	"testing"
)

// airflowValues is modeled on apache-airflow 1.22.0: the parent overrides the
// repository of its postgresql subchart, whose own values hold the registry.
const airflowValues = `images:
  airflow:
    repository: apache/airflow
    tag: 3.2.2
postgresql:
  enabled: true
  image:
    repository: bitnamilegacy/postgresql
    tag: "16.1.0-debian-11-r15"
extraContainers:
  - image:
      registry: docker.io
      repository: busybox
`

func TestRewriteValues_LayoutListsRegistryKeys(t *testing.T) {
	in := `global:
  imageRegistry: ""
image:
  registry: docker.io
  repository: bitnami/postgresql
metrics:
  image:
    registry: ""
    repository: bitnami/postgres-exporter
mesh:
  hub: docker.io/istio
sidecars:
  - image:
      registry: quay.io
      repository: a/b
`
	_, _, layout, err := RewriteValues(t.Context(), []byte(in), "pg", Options{Mapping: testMapping})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"image", "metrics.image", "mesh"}; !slices.Equal(layout.Registries, want) {
		t.Errorf("registries %q, want %q (a list item composes with nothing from another chart)", layout.Registries, want)
	}
	if layout.ChartRegistry || layout.GlobalRegistry {
		t.Errorf("an empty global.imageRegistry is no chart-wide registry: %+v", layout)
	}
}

func TestRewriteValues_LayoutChartAndGlobalRegistry(t *testing.T) {
	for _, tc := range []struct {
		in             string
		chart, globals bool
	}{
		{in: "imageRegistry: quay.io\n", chart: true},
		{in: "global:\n  imageRegistry: quay.io\n", chart: true, globals: true},
		{in: "global:\n  image:\n    registry: \"{{ .Values.x }}\"\n", chart: true, globals: true},
		{in: "global:\n  hub: docker.io/istio\n", chart: true, globals: true},
		// Helm passes only the top-level global to subcharts; a nested one
		// is istio's own defaults or a subchart's global.
		{in: "x:\n  global:\n    hub: docker.io/istio\n", chart: true},
		{in: "image:\n  repository: nginx\n"},
	} {
		_, _, layout, err := RewriteValues(t.Context(), []byte(tc.in), "c", Options{Mapping: testMapping})
		if err != nil {
			t.Fatal(err)
		}
		if layout.ChartRegistry != tc.chart || layout.GlobalRegistry != tc.globals {
			t.Errorf("%q: %+v, want chart %v global %v", tc.in, layout, tc.chart, tc.globals)
		}
	}
}

func TestRewriteValues_FindingsRecordTheirKeyPaths(t *testing.T) {
	in := airflowValues + `defaults: &img
  repository: nginx
  tag: "1"
web:
  image: *img
  controllerImage: busybox:1
`
	_, findings, _, err := RewriteValues(t.Context(), []byte(in), "airflow", Options{Mapping: testMapping, Implicit: true})
	if err != nil {
		t.Fatal(err)
	}
	type got struct {
		paths   string
		implied bool
	}
	found := map[string]got{}
	for _, f := range findings {
		found[f.Base] = got{strings.Join(f.Paths, ","), f.Implied}
	}
	want := map[string]got{
		"apache/airflow":           {"images.airflow", true},
		"bitnamilegacy/postgresql": {"postgresql.image", true},
		// A sequence item composes with nothing from another chart.
		"docker.io/busybox": {"", false},
		// An anchored map is found once, under every path that uses it.
		"nginx":   {"defaults,web.image", true},
		"busybox": {"web.controllerImage", true},
	}
	for base, w := range want {
		if g, ok := found[base]; !ok || g != w {
			t.Errorf("%s: %+v (found %v), want %+v", base, g, ok, w)
		}
	}
}

func TestRewriteValues_ComposedAliasPathKeepsTheReference(t *testing.T) {
	in := "defaults: &img\n  repository: nginx\n  tag: \"1\"\nweb:\n  image: *img\n"
	opt := Options{Mapping: testMapping, Implicit: true, Composed: map[string]bool{ComposedKey("c", "web.image"): true}}
	splices, findings, _, err := RewriteValues(t.Context(), []byte(in), "c", opt)
	if err != nil {
		t.Fatal(err)
	}
	if len(splices) != 0 || findings[0].Reason != ReasonImplicitDisabled {
		t.Errorf("an anchored map used where another chart supplies the registry was rewritten: %+v", findings)
	}
}

func TestRewriteValues_ComposedRegistryKeepsTheReference(t *testing.T) {
	opt := Options{Mapping: testMapping, Implicit: true,
		Composed: map[string]bool{ComposedKey("airflow", "postgresql.image"): true}}
	splices, findings, _, err := RewriteValues(t.Context(), []byte(airflowValues), "airflow", opt)
	if err != nil {
		t.Fatal(err)
	}
	out := string(Apply([]byte(airflowValues), splices))
	if !containsLine(out, "    repository: bitnamilegacy/postgresql") {
		t.Errorf("postgresql.image was rewritten:\n%s", out)
	}
	if !containsLine(out, "    repository: harbor.example.com/dockerhub-proxy/apache/airflow") {
		t.Errorf("images.airflow was not rewritten:\n%s", out)
	}
	rep := Resolve(findings, func(string) string { return "" })
	want := Unmapped{From: "bitnamilegacy/postgresql:16.1.0-debian-11-r15", Reason: ReasonImplicitDisabled, Host: DockerHub}
	if !slices.ContainsFunc(rep.Unmapped, func(u Unmapped) bool { return equalUnmapped([]Unmapped{u}, []Unmapped{want}) }) {
		t.Errorf("unmapped %+v, want %+v", rep.Unmapped, want)
	}
}

func containsLine(s, line string) bool {
	for l := range strings.Lines(s) {
		if strings.TrimSuffix(l, "\n") == line {
			return true
		}
	}
	return false
}

func TestRewriteValues_KeyPathsSurviveSequenceAliasesAndEarlyLookups(t *testing.T) {
	var b strings.Builder
	b.WriteString("defaults: &img\n  repository: nginx\n  tag: \"1\"\nlist:\n")
	for range maxPaths {
		b.WriteString("  - *img\n")
	}
	b.WriteString("web:\n  image: *img\n")
	opt := Options{Mapping: testMapping, Implicit: true, Composed: map[string]bool{ComposedKey("c", "web.image"): true}}
	splices, findings, _, err := RewriteValues(t.Context(), []byte(b.String()), "c", opt)
	if err != nil {
		t.Fatal(err)
	}
	if len(splices) != 0 {
		t.Errorf("sequence aliases crowded out web.image: %+v", findings)
	}

	// The global check looks up the key paths of global during the walk,
	// before the alias that also places it under web is read.
	in := "global: &g\n  hub: docker.io/istio\n  image:\n    repository: nginx\n    tag: \"1\"\nweb:\n  global: *g\n"
	_, findings, _, err = RewriteValues(t.Context(), []byte(in), "c", Options{Mapping: testMapping})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if f.Base == "nginx" && !slices.Contains(f.Paths, "web.global.image") {
			t.Errorf("paths %q lack web.global.image", f.Paths)
		}
	}
}

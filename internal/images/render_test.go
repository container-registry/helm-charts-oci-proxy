package images

import (
	"slices"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
)

// helmRenderTemplate renders tmpl against values the way Helm does.
func helmRenderTemplate(t *testing.T, values, tmpl string) string {
	t.Helper()
	vals, err := chartutil.ReadValues([]byte(values))
	if err != nil {
		t.Fatal(err)
	}
	c := &chart.Chart{
		Metadata:  &chart.Metadata{APIVersion: "v2", Name: "x", Version: "0.1.0", AppVersion: "9.9.9"},
		Templates: []*chart.File{{Name: "templates/t", Data: []byte(tmpl)}},
	}
	rv, err := chartutil.ToRenderValues(c, vals, chartutil.ReleaseOptions{Name: "r"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := engine.Render(c, rv)
	if err != nil {
		t.Fatal(err)
	}
	return out["x/templates/t"]
}

type renderCase struct {
	name, in string
	implicit bool
	// tmpl renders the references, one per line, as the chart's templates do.
	tmpl string
	// want is the rendered output after the rewrite.
	want      string
	rewritten []Rewritten
	unmapped  []Unmapped
}

func runRenderCases(t *testing.T, mapping *Mapping, tests []renderCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			splices, findings, _, err := RewriteValues(t.Context(), []byte(tt.in), "chart", Options{Mapping: mapping, Implicit: tt.implicit})
			if err != nil {
				t.Fatalf("RewriteValues: %v", err)
			}
			out := string(Apply([]byte(tt.in), splices))
			if got := helmRenderTemplate(t, out, tt.tmpl); got != tt.want {
				t.Errorf("Helm renders\n%s\nwant\n%s\nvalues:\n%s", got, tt.want, out)
			}
			rep := Resolve(findings, func(string) string { return "9.9.9" })
			if !slices.Equal(rep.Rewritten, tt.rewritten) {
				t.Errorf("rewritten %+v, want %+v", rep.Rewritten, tt.rewritten)
			}
			if !slices.Equal(rep.Unmapped, tt.unmapped) {
				t.Errorf("unmapped %+v, want %+v", rep.Unmapped, tt.unmapped)
			}
		})
	}
}

// Helm reads values with sigs.k8s.io/yaml, which applies the pairs of a
// mapping in document order: a later "<<" overrides an own key before it, a
// later "<<" overrides an earlier one, and in a "<<" list earlier entries win.
func TestMergeKeysFollowHelmOrder(t *testing.T) {
	const tmpl = "{{ .Values.app.registry }}/{{ .Values.app.repository }}:{{ .Values.app.tag }}"
	for _, implicit := range []bool{false, true} {
		runRenderCases(t, testMapping, []renderCase{
			{
				name: "merge after own key wins", implicit: implicit, tmpl: tmpl,
				in:        "base: &base {registry: quay.io}\napp: {registry: docker.io, repository: nginx, tag: \"1\", <<: *base}\n",
				want:      "harbor.example.com/quay-proxy/nginx:1",
				rewritten: []Rewritten{{From: "quay.io/nginx:1", To: "harbor.example.com/quay-proxy/nginx:1"}},
			},
			{
				name: "own key after merge wins", implicit: implicit, tmpl: tmpl,
				in:        "base: &base {registry: docker.io}\napp: {<<: *base, registry: quay.io, repository: nginx, tag: \"1\"}\n",
				want:      "harbor.example.com/quay-proxy/nginx:1",
				rewritten: []Rewritten{{From: "quay.io/nginx:1", To: "harbor.example.com/quay-proxy/nginx:1"}},
			},
			{
				name: "second merge wins", implicit: implicit, tmpl: tmpl,
				in:        "a: &a {registry: docker.io}\nb: &b {registry: quay.io}\napp: {<<: *a, <<: *b, repository: nginx, tag: \"1\"}\n",
				want:      "harbor.example.com/quay-proxy/nginx:1",
				rewritten: []Rewritten{{From: "quay.io/nginx:1", To: "harbor.example.com/quay-proxy/nginx:1"}},
			},
			{
				name: "first entry of a merge list wins", implicit: implicit, tmpl: tmpl,
				in:        "a: &a {registry: quay.io}\nb: &b {registry: docker.io}\napp: {<<: [*a, *b], repository: nginx, tag: \"1\"}\n",
				want:      "harbor.example.com/quay-proxy/nginx:1",
				rewritten: []Rewritten{{From: "quay.io/nginx:1", To: "harbor.example.com/quay-proxy/nginx:1"}},
			},
		})
	}
}

// A reference found by its key in a map with a registry key may be composed
// with that registry by the templates; an implied docker.io would double it.
func TestReferenceByKeyNextToRegistryKeepsNoRegistry(t *testing.T) {
	for _, implicit := range []bool{false, true} {
		runRenderCases(t, testMapping, []renderCase{
			{
				name: "images child", implicit: implicit,
				tmpl:     "{{ .Values.images.registry }}/{{ .Values.images.operator }}",
				in:       "images:\n  registry: quay.io\n  operator: org/operator:v1.2\n",
				want:     "quay.io/org/operator:v1.2",
				unmapped: []Unmapped{{From: "org/operator:v1.2", Reason: ReasonImplicitDisabled, Host: DockerHub}},
			},
			{
				name: "Image suffix key", implicit: implicit,
				tmpl:     "{{ .Values.proxy.registry }}/{{ .Values.proxy.proxyImage }}",
				in:       "proxy:\n  registry: quay.io\n  proxyImage: org/proxy:v1.2\n",
				want:     "quay.io/org/proxy:v1.2",
				unmapped: []Unmapped{{From: "org/proxy:v1.2", Reason: ReasonImplicitDisabled, Host: DockerHub}},
			},
			{
				name: "with a host it is rewritten", implicit: implicit,
				tmpl:      "{{ .Values.images.operator }}",
				in:        "images:\n  registry: \"\"\n  operator: ghcr.io/org/operator:v1.2\n",
				want:      "harbor.example.com/ghcr-proxy/org/operator:v1.2",
				rewritten: []Rewritten{{From: "ghcr.io/org/operator:v1.2", To: "harbor.example.com/ghcr-proxy/org/operator:v1.2"}},
			},
		})
	}
}

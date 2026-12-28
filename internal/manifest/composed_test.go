package manifest

import (
	"bytes"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
)

const (
	registryTemplate = "image: {{ .Values.image.registry }}/{{ .Values.image.repository }}:{{ .Values.image.tag }}\n"
	optionalRegistry = "image: {{ with .Values.image.registry }}{{ . }}/{{ end }}{{ .Values.image.repository }}:{{ .Values.image.tag }}\n"
	bitnamiValues    = "image:\n  registry: docker.io\n  repository: bitnami/postgresql\n  tag: latest\n"
)

// renderedImages renders a chart archive with its default values and returns
// the image lines of every template, sorted.
func renderedImages(t *testing.T, tgz []byte) []string {
	t.Helper()
	ch, err := loader.LoadArchive(bytes.NewReader(tgz))
	if err != nil {
		t.Fatal(err)
	}
	if err := chartutil.ProcessDependenciesWithMerge(ch, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	vals, err := chartutil.ToRenderValues(ch, nil, chartutil.ReleaseOptions{Name: "r", Namespace: "ns"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := engine.Render(ch, vals)
	if err != nil {
		t.Fatal(err)
	}
	var imgs []string
	for _, s := range out {
		for l := range strings.Lines(s) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "image: "); ok {
				imgs = append(imgs, v)
			}
		}
	}
	sort.Strings(imgs)
	return imgs
}

// TestImages_RegistryFromAnotherChart covers image maps whose registry the
// templates take from another chart's values: the parent overrides the
// repository of a subchart that has its own registry key (airflow, gitea and
// artifact-hub with bitnami postgresql), or the reverse. An implied docker.io
// there is prepended to a registry the templates add anyway.
func TestImages_RegistryFromAnotherChart(t *testing.T) {
	tests := []struct {
		name     string
		files    [][2]string
		rendered []string
		unmapped []images.Unmapped
	}{
		{
			name: "parent overrides the repository of a subchart with a registry key",
			files: [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\ndependencies:\n  - name: postgresql\n    version: 13.2.24\n"},
				{"demo/values.yaml", "images:\n  app:\n    repository: apache/airflow\n    tag: 3.2.2\npostgresql:\n  image:\n    repository: bitnamilegacy/postgresql\n    tag: 16.1.0\n"},
				{"demo/templates/app.yaml", "image: {{ .Values.images.app.repository }}:{{ .Values.images.app.tag }}\n"},
				{"demo/charts/postgresql/Chart.yaml", "apiVersion: v2\nname: postgresql\nversion: 13.2.24\n"},
				{"demo/charts/postgresql/values.yaml", bitnamiValues},
				{"demo/charts/postgresql/templates/sts.yaml", registryTemplate},
			},
			rendered: []string{
				"harbor.example.com/dockerhub-proxy/apache/airflow:3.2.2",
				"harbor.example.com/dockerhub-proxy/bitnamilegacy/postgresql:16.1.0",
			},
			unmapped: []images.Unmapped{{From: "bitnamilegacy/postgresql:16.1.0", Reason: images.ReasonImplicitDisabled}},
		},
		{
			name: "the subchart is aliased",
			files: [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\ndependencies:\n  - name: postgresql\n    alias: db\n    version: 13.2.24\n"},
				{"demo/values.yaml", "db:\n  image:\n    repository: bitnamilegacy/postgresql\n    tag: 16.1.0\n"},
				{"demo/charts/postgresql/Chart.yaml", "apiVersion: v2\nname: postgresql\nversion: 13.2.24\n"},
				{"demo/charts/postgresql/values.yaml", bitnamiValues},
				{"demo/charts/postgresql/templates/sts.yaml", registryTemplate},
			},
			rendered: []string{"harbor.example.com/dockerhub-proxy/bitnamilegacy/postgresql:16.1.0"},
			unmapped: []images.Unmapped{{From: "bitnamilegacy/postgresql:16.1.0", Reason: images.ReasonImplicitDisabled}},
		},
		{
			name: "two levels down, the registry key in the innermost chart",
			files: [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
				{"demo/values.yaml", "mid:\n  postgresql:\n    image:\n      repository: bitnamilegacy/postgresql\n      tag: 16.1.0\n"},
				{"demo/charts/mid/Chart.yaml", "apiVersion: v2\nname: mid\nversion: 0.1.0\n"},
				{"demo/charts/mid/charts/postgresql/Chart.yaml", "apiVersion: v2\nname: postgresql\nversion: 13.2.24\n"},
				{"demo/charts/mid/charts/postgresql/values.yaml", bitnamiValues},
				{"demo/charts/mid/charts/postgresql/templates/sts.yaml", registryTemplate},
			},
			rendered: []string{"harbor.example.com/dockerhub-proxy/bitnamilegacy/postgresql:16.1.0"},
			unmapped: []images.Unmapped{{From: "bitnamilegacy/postgresql:16.1.0", Reason: images.ReasonImplicitDisabled}},
		},
		{
			name: "the parent sets the registry of a subchart image without one",
			files: [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
				{"demo/values.yaml", "web:\n  image:\n    registry: quay.io\n"},
				{"demo/charts/web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 0.1.0\n"},
				{"demo/charts/web/values.yaml", "image:\n  repository: nginx\n  tag: \"1\"\n"},
				{"demo/charts/web/templates/pod.yaml", optionalRegistry},
			},
			rendered: []string{"quay.io/nginx:1"},
			unmapped: []images.Unmapped{{From: "nginx:1", Reason: images.ReasonImplicitDisabled}},
		},
		{
			name: "the subchart is a nested archive",
			files: [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
				{"demo/values.yaml", "postgresql:\n  image:\n    repository: bitnamilegacy/postgresql\n    tag: 16.1.0\n"},
				{"demo/charts/postgresql-13.2.24.tgz", ""},
			},
			// Nested archives are not rewritten, so the subchart keeps docker.io.
			rendered: []string{"docker.io/bitnamilegacy/postgresql:16.1.0"},
			unmapped: []images.Unmapped{
				{From: "demo/charts/postgresql-13.2.24.tgz", Reason: images.ReasonNestedArchive},
				{From: "bitnamilegacy/postgresql:16.1.0", Reason: images.ReasonImplicitDisabled},
			},
		},
		{
			name: "an anchored map is also used for a subchart with a registry key",
			files: [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
				{"demo/values.yaml", "defaults: &pg\n  repository: bitnamilegacy/postgresql\n  tag: 16.1.0\npostgresql:\n  image: *pg\n"},
				{"demo/charts/postgresql/Chart.yaml", "apiVersion: v2\nname: postgresql\nversion: 13.2.24\n"},
				{"demo/charts/postgresql/values.yaml", bitnamiValues},
				{"demo/charts/postgresql/templates/sts.yaml", registryTemplate},
			},
			rendered: []string{"harbor.example.com/dockerhub-proxy/bitnamilegacy/postgresql:16.1.0"},
			unmapped: []images.Unmapped{{From: "bitnamilegacy/postgresql:16.1.0", Reason: images.ReasonImplicitDisabled}},
		},
		{
			name: "a reference found by its key in a subchart with a chart-wide registry",
			files: [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
				{"demo/values.yaml", "web:\n  controllerImage: nginx:1\n"},
				{"demo/charts/web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 0.1.0\n"},
				{"demo/charts/web/values.yaml", "imageRegistry: quay.io\ncontrollerImage: nginx:1\n"},
				{"demo/charts/web/templates/pod.yaml", "image: {{ .Values.imageRegistry }}/{{ .Values.controllerImage }}\n"},
			},
			rendered: []string{"quay.io/nginx:1"},
			unmapped: []images.Unmapped{{From: "nginx:1", Reason: images.ReasonImplicitDisabled}},
		},
		{
			name: "a global under another key of the parent does not reach a sibling subchart",
			files: [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
				{"demo/values.yaml", "mid:\n  global:\n    hub: docker.io/istio\n"},
				{"demo/charts/web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 0.1.0\n"},
				{"demo/charts/web/values.yaml", "image:\n  repository: nginx\n  tag: \"1\"\n"},
				{"demo/charts/web/templates/pod.yaml", optionalRegistry},
			},
			rendered: []string{"harbor.example.com/dockerhub-proxy/library/nginx:1"},
		},
		{
			name: "a subchart without a registry key takes the parent's rewrite",
			files: [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
				{"demo/values.yaml", "web:\n  image:\n    repository: bitnamilegacy/nginx\n    tag: \"1\"\n"},
				{"demo/charts/web/Chart.yaml", "apiVersion: v2\nname: web\nversion: 0.1.0\n"},
				{"demo/charts/web/values.yaml", "image:\n  repository: nginx\n  tag: \"1\"\n"},
				{"demo/charts/web/templates/pod.yaml", optionalRegistry},
			},
			rendered: []string{"harbor.example.com/dockerhub-proxy/bitnamilegacy/nginx:1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := slices.Clone(tt.files)
			for i, f := range files {
				if strings.HasSuffix(f[0], ".tgz") {
					files[i][1] = string(tarballOf(t, [][2]string{
						{"postgresql/Chart.yaml", "apiVersion: v2\nname: postgresql\nversion: 13.2.24\n"},
						{"postgresql/values.yaml", bitnamiValues},
						{"postgresql/templates/sts.yaml", registryTemplate},
					}))
				}
			}
			f, src, _ := newImageFixture(t, tarballOf(t, files))
			src.set(map[string]string{"docker.io": "harbor.example.com/dockerhub-proxy"})
			f.m.config.Images.Implicit = true
			_, body := f.manifest(t, "")
			man := manifestOf(t, body)
			// A chart with such a map is prepared a second time, once.
			want := int32(1)
			if slices.ContainsFunc(tt.unmapped, func(u images.Unmapped) bool { return u.Reason == images.ReasonImplicitDisabled }) {
				want = 2
			}
			if got := f.downloads.Load(); got != want {
				t.Errorf("chart downloaded %d times while preparing, want %d", got, want)
			}
			layer := readLayer(t, f, man.Layers[0].Digest)
			if got := renderedImages(t, layer); !slices.Equal(got, tt.rendered) {
				t.Errorf("rendered %q, want %q", got, tt.rendered)
			}
			var unmapped []images.Unmapped
			if a := man.Annotations[AnnotationImagesUnmapped]; a != "" {
				if err := json.Unmarshal([]byte(a), &unmapped); err != nil {
					t.Fatal(err)
				}
			}
			for _, u := range tt.unmapped {
				if !slices.ContainsFunc(unmapped, func(g images.Unmapped) bool { return g.From == u.From && g.Reason == u.Reason }) {
					t.Errorf("unmapped %+v lacks %+v", unmapped, u)
				}
			}
			if len(tt.unmapped) == 0 && len(unmapped) > 0 {
				t.Errorf("unmapped %+v, want none", unmapped)
			}
		})
	}
}

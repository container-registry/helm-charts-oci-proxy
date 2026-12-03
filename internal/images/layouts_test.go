package images

import (
	"slices"
	"testing"
)

// layoutMapping adds the Linkerd registry to testMapping.
var layoutMapping = NewMapping(map[string]string{
	"quay.io":         "harbor.example.com/quay-proxy",
	"ghcr.io":         "harbor.example.com/ghcr-proxy",
	"docker.io":       "harbor.example.com/dockerhub-proxy",
	"registry.k8s.io": "harbor.example.com/k8s-proxy",
	"cr.l5d.io":       "harbor.example.com/l5d-proxy",
})

type layoutCase struct {
	name, in, want string
	implicit       bool
	rewritten      []Rewritten
	unmapped       []Unmapped
}

func runLayoutCases(t *testing.T, tests []layoutCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			splices, findings, err := RewriteValues(t.Context(), []byte(tt.in), "chart", Options{Mapping: layoutMapping, Implicit: tt.implicit})
			if err != nil {
				t.Fatalf("RewriteValues: %v", err)
			}
			out := string(Apply([]byte(tt.in), splices))
			rep := Resolve(findings, func(string) string { return "9.9.9" })
			want := tt.want
			if want == "" {
				want = tt.in
			}
			if out != want {
				t.Errorf("values:\n%s\nwant:\n%s", out, want)
			}
			if !slices.Equal(rep.Rewritten, tt.rewritten) {
				t.Errorf("rewritten %+v, want %+v", rep.Rewritten, tt.rewritten)
			}
			if !slices.Equal(rep.Unmapped, tt.unmapped) {
				t.Errorf("unmapped %+v, want %+v", rep.Unmapped, tt.unmapped)
			}
		})
	}
}

// certManager121 is the image layout of cert-manager 1.21: the registry and
// namespace are top-level keys, each image names only itself.
func TestLayoutTemplatedTag(t *testing.T) {
	runLayoutCases(t, []layoutCase{
		{
			name: "grafana: static registry, templated tag",
			in:   "image:\n  registry: docker.io\n  repository: grafana/grafana\n  tag: \"{{ .Chart.AppVersion }}-distroless\"\n  sha: \"\"\n",
			want: "image:\n  registry: harbor.example.com/dockerhub-proxy\n  repository: grafana/grafana\n  tag: \"{{ .Chart.AppVersion }}-distroless\"\n  sha: \"\"\n",
			rewritten: []Rewritten{{From: "docker.io/grafana/grafana",
				To: "harbor.example.com/dockerhub-proxy/grafana/grafana", Partial: true}},
		},
		{
			name:      "templated digest",
			in:        "image:\n  repository: ghcr.io/x/y\n  tag: \"1\"\n  digest: \"{{ .Values.d }}\"\n",
			want:      "image:\n  repository: harbor.example.com/ghcr-proxy/x/y\n  tag: \"1\"\n  digest: \"{{ .Values.d }}\"\n",
			rewritten: []Rewritten{{From: "ghcr.io/x/y:1", To: "harbor.example.com/ghcr-proxy/x/y:1", Partial: true}},
		},
		{
			name:     "templated registry still skips the entry",
			in:       "image:\n  registry: \"{{ .Values.r }}\"\n  repository: grafana/grafana\n  tag: \"1\"\n",
			unmapped: []Unmapped{{From: "{{ .Values.r }}/grafana/grafana", Reason: ReasonTemplate}},
		},
	})
}

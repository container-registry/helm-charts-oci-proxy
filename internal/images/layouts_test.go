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

func TestLayoutNameAlias(t *testing.T) {
	runLayoutCases(t, []layoutCase{
		{
			name: "linkerd control plane: full reference in name under an image key",
			in: "proxy:\n  image:\n    name: cr.l5d.io/linkerd/proxy\n    pullPolicy: \"\"\n    version: \"\"\n" +
				"debugContainer:\n  image:\n    name: cr.l5d.io/linkerd/debug\n",
			want: "proxy:\n  image:\n    name: harbor.example.com/l5d-proxy/linkerd/proxy\n    pullPolicy: \"\"\n    version: \"\"\n" +
				"debugContainer:\n  image:\n    name: harbor.example.com/l5d-proxy/linkerd/debug\n",
			rewritten: []Rewritten{
				{From: "cr.l5d.io/linkerd/proxy:9.9.9", To: "harbor.example.com/l5d-proxy/linkerd/proxy:9.9.9"},
				{From: "cr.l5d.io/linkerd/debug:9.9.9", To: "harbor.example.com/l5d-proxy/linkerd/debug:9.9.9"},
			},
		},
		{
			name: "dapr dashboard: name with a sibling registry",
			in:   "image:\n  registry: docker.io/daprio\n  name: dashboard\n  tag: \"0.15.0\"\n",
			want: "image:\n  registry: harbor.example.com/dockerhub-proxy/daprio\n  name: dashboard\n  tag: \"0.15.0\"\n",
			rewritten: []Rewritten{{From: "docker.io/daprio/dashboard:0.15.0",
				To: "harbor.example.com/dockerhub-proxy/daprio/dashboard:0.15.0"}},
		},
		{
			name: "name without image evidence is not an image",
			in:   "extraLabels:\n  name: ghcr.io/x/y\nheaders:\n- name: quay.io/a/b\n  value: c\nimageless:\n  name: quay.io/a/b\n  pullPolicy: Always\n",
		},
		{
			name:      "repository wins over name",
			in:        "image:\n  name: other\n  repository: ghcr.io/x/y\n  tag: \"1\"\n",
			want:      "image:\n  name: other\n  repository: harbor.example.com/ghcr-proxy/x/y\n  tag: \"1\"\n",
			rewritten: []Rewritten{{From: "ghcr.io/x/y:1", To: "harbor.example.com/ghcr-proxy/x/y:1"}},
		},
	})
}

func TestLayoutRegistryAliasesInImageMap(t *testing.T) {
	runLayoutCases(t, []layoutCase{
		{
			name: "istio ztunnel: hub next to image and tag",
			in:   "_internal_defaults_do_not_set:\n  hub: docker.io/istio\n  tag: 1.31.0-rc.0\n  variant: \"\"\n  image: ztunnel\n",
			want: "_internal_defaults_do_not_set:\n  hub: harbor.example.com/dockerhub-proxy/istio\n  tag: 1.31.0-rc.0\n  variant: \"\"\n  image: ztunnel\n",
			rewritten: []Rewritten{{From: "docker.io/istio/ztunnel:1.31.0-rc.0",
				To: "harbor.example.com/dockerhub-proxy/istio/ztunnel:1.31.0-rc.0"}},
		},
		{
			name: "kyverno: defaultRegistry when registry is null",
			in:   "image:\n  registry: ~\n  defaultRegistry: ghcr.io\n  repository: \"kyverno/readiness-checker\"\n  tag: v0.1.0\n",
			want: "image:\n  registry: ~\n  defaultRegistry: harbor.example.com/ghcr-proxy\n  repository: \"kyverno/readiness-checker\"\n  tag: v0.1.0\n",
			rewritten: []Rewritten{{From: "ghcr.io/kyverno/readiness-checker:v0.1.0",
				To: "harbor.example.com/ghcr-proxy/kyverno/readiness-checker:v0.1.0"}},
		},
		{
			name:      "kyverno: a set registry wins over defaultRegistry",
			in:        "image:\n  registry: quay.io\n  defaultRegistry: ghcr.io\n  repository: kyverno/kyverno\n  tag: v1\n",
			want:      "image:\n  registry: harbor.example.com/quay-proxy\n  defaultRegistry: ghcr.io\n  repository: kyverno/kyverno\n  tag: v1\n",
			rewritten: []Rewritten{{From: "quay.io/kyverno/kyverno:v1", To: "harbor.example.com/quay-proxy/kyverno/kyverno:v1"}},
		},
		{
			name:     "empty hub keeps implicit docker.io off",
			in:       "hub: \"\"\nimage: pilot\n",
			implicit: true,
			unmapped: []Unmapped{{From: "pilot:9.9.9", Reason: ReasonImplicitDisabled, Host: DockerHub}},
		},
	})
}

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

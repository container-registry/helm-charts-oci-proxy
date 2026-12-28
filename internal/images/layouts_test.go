package images

import (
	"fmt"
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
			splices, findings, _, err := RewriteValues(t.Context(), []byte(tt.in), "chart", Options{Mapping: layoutMapping, Implicit: tt.implicit})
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
const certManager121 = `imageRegistry: quay.io
imageNamespace: jetstack
image:
  # registry: ""
  name: cert-manager-controller
  repository: ""
webhook:
  image:
    name: cert-manager-webhook
    repository: ""
`

const certManager121Rewritten = `imageRegistry: harbor.example.com/quay-proxy
imageNamespace: jetstack
image:
  # registry: ""
  name: cert-manager-controller
  repository: ""
webhook:
  image:
    name: cert-manager-webhook
    repository: ""
`

func TestLayoutNameAlias(t *testing.T) {
	runLayoutCases(t, []layoutCase{
		{
			name: "linkerd control plane: full reference in name under an image key",
			in: "proxy:\n  image:\n    name: cr.l5d.io/linkerd/proxy\n    pullPolicy: \"\"\n    version: \"\"\n" +
				"debugContainer:\n  image:\n    name: cr.l5d.io/linkerd/debug\n",
			want: "proxy:\n  image:\n    name: harbor.example.com/l5d-proxy/linkerd/proxy\n    pullPolicy: \"\"\n    version: \"\"\n" +
				"debugContainer:\n  image:\n    name: harbor.example.com/l5d-proxy/linkerd/debug\n",
			rewritten: []Rewritten{
				{From: "cr.l5d.io/linkerd/proxy:9.9.9", To: "harbor.example.com/l5d-proxy/linkerd/proxy:9.9.9", TagAssumed: true},
				{From: "cr.l5d.io/linkerd/debug:9.9.9", To: "harbor.example.com/l5d-proxy/linkerd/debug:9.9.9", TagAssumed: true},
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

func TestLayoutRegistryOnlyKeys(t *testing.T) {
	certManagerUnmapped := []Unmapped{
		{From: "cert-manager-controller:9.9.9", Reason: ReasonImplicitDisabled, TagAssumed: true, Host: DockerHub},
		{From: "cert-manager-webhook:9.9.9", Reason: ReasonImplicitDisabled, TagAssumed: true, Host: DockerHub},
	}
	ingressNginx := "global:\n  image:\n    registry: registry.k8s.io\ncontroller:\n  image:\n    # registry: registry.k8s.io\n" +
		"    image: ingress-nginx/controller\n    tag: \"v1.15.1\"\n"
	ingressNginxOut := "global:\n  image:\n    registry: harbor.example.com/k8s-proxy\ncontroller:\n  image:\n    # registry: registry.k8s.io\n" +
		"    image: ingress-nginx/controller\n    tag: \"v1.15.1\"\n"
	ingressRewritten := []Rewritten{{From: "registry.k8s.io", To: "harbor.example.com/k8s-proxy", Partial: true}}
	ingressUnmapped := []Unmapped{{From: "ingress-nginx/controller:v1.15.1", Reason: ReasonImplicitDisabled, Host: DockerHub}}
	istiod := "_internal_defaults_do_not_set:\n  hub: \"\"\n  tag: \"\"\n  image: pilot\n  global:\n    hub: docker.io/istio\n    tag: 1.31.0\n"
	runLayoutCases(t, []layoutCase{
		{
			name:      "cert-manager 1.21: registry from imageRegistry, name never gets docker.io",
			in:        certManager121,
			want:      certManager121Rewritten,
			rewritten: []Rewritten{{From: "quay.io", To: "harbor.example.com/quay-proxy", Partial: true}},
			unmapped:  certManagerUnmapped,
		},
		{
			name:      "cert-manager 1.21 with implicit registry",
			in:        certManager121,
			want:      certManager121Rewritten,
			implicit:  true,
			rewritten: []Rewritten{{From: "quay.io", To: "harbor.example.com/quay-proxy", Partial: true}},
			unmapped:  certManagerUnmapped,
		},
		{
			name:      "linkerd viz: defaultRegistry with a path",
			in:        "defaultRegistry: cr.l5d.io/linkerd\nmetricsAPI:\n  image:\n    registry: \"\"\n    name: metrics-api\n    tag: \"\"\n",
			want:      "defaultRegistry: harbor.example.com/l5d-proxy/linkerd\nmetricsAPI:\n  image:\n    registry: \"\"\n    name: metrics-api\n    tag: \"\"\n",
			rewritten: []Rewritten{{From: "cr.l5d.io/linkerd", To: "harbor.example.com/l5d-proxy/linkerd", Partial: true}},
			unmapped:  []Unmapped{{From: "metrics-api:9.9.9", Reason: ReasonImplicitDisabled, TagAssumed: true, Host: DockerHub}},
		},
		{
			name:      "dapr: global.registry with a namespace",
			in:        "global:\n  registry: ghcr.io/dapr\n  tag: '1.19.2'\n",
			want:      "global:\n  registry: harbor.example.com/ghcr-proxy/dapr\n  tag: '1.19.2'\n",
			rewritten: []Rewritten{{From: "ghcr.io/dapr", To: "harbor.example.com/ghcr-proxy/dapr", Partial: true}},
		},
		{
			name:      "global.imageRegistry",
			in:        "global:\n  imageRegistry: quay.io\n",
			want:      "global:\n  imageRegistry: harbor.example.com/quay-proxy\n",
			rewritten: []Rewritten{{From: "quay.io", To: "harbor.example.com/quay-proxy", Partial: true}},
		},
		{
			name:      "ingress-nginx: global.image.registry",
			in:        ingressNginx,
			want:      ingressNginxOut,
			rewritten: ingressRewritten,
			unmapped:  ingressUnmapped,
		},
		{
			name:      "ingress-nginx with implicit registry: the chart-wide registry keeps the bare image unchanged",
			in:        ingressNginx,
			want:      ingressNginxOut,
			implicit:  true,
			rewritten: ingressRewritten,
			unmapped:  ingressUnmapped,
		},
		{
			name:      "istio: global.hub nested under another key",
			in:        istiod,
			want:      "_internal_defaults_do_not_set:\n  hub: \"\"\n  tag: \"\"\n  image: pilot\n  global:\n    hub: harbor.example.com/dockerhub-proxy/istio\n    tag: 1.31.0\n",
			implicit:  true,
			rewritten: []Rewritten{{From: "docker.io/istio", To: "harbor.example.com/dockerhub-proxy/istio", Partial: true}},
			unmapped:  []Unmapped{{From: "pilot:9.9.9", Reason: ReasonImplicitDisabled, TagAssumed: true, Host: DockerHub}},
		},
		{
			name:     "unmapped registry-only key",
			in:       "imageRegistry: gcr.io/acme\n",
			unmapped: []Unmapped{{From: "gcr.io/acme", Reason: ReasonNoMapping, Host: "gcr.io"}},
		},
		{
			name:     "Docker Hub without a namespace cannot get library/",
			in:       "defaultRegistry: docker.io\n",
			unmapped: []Unmapped{{From: "docker.io", Reason: ReasonDockerHubRegistry, Host: DockerHub}},
		},
		{
			name:     "templated registry-only key",
			in:       "global:\n  imageRegistry: \"{{ .Values.mirror }}\"\n",
			unmapped: []Unmapped{{From: "{{ .Values.mirror }}", Reason: ReasonTemplate}},
		},
		{
			name: "bitnami empty global.imageRegistry",
			in:   "global:\n  imageRegistry: \"\"\n",
		},
		{
			name: "kyverno config.defaultRegistry is a policy setting, not an image registry",
			in:   "config:\n  enableDefaultRegistryMutation: true\n  defaultRegistry: docker.io\n",
		},
		{
			name: "external-dns registry: txt",
			in:   "image:\n  repository: registry.k8s.io/external-dns/external-dns\nregistry: txt\n",
			want: "image:\n  repository: harbor.example.com/k8s-proxy/external-dns/external-dns\nregistry: txt\n",
			rewritten: []Rewritten{{From: "registry.k8s.io/external-dns/external-dns:9.9.9",
				To: "harbor.example.com/k8s-proxy/external-dns/external-dns:9.9.9", TagAssumed: true}},
		},
		{
			name: "traefik hub map",
			in:   "hub:\n  enabled: ~\n  token: \"\"\nglobal:\n  hub:\n    enabled: true\n",
		},
		{
			name: "registry-only keys elsewhere are not on the allowlist",
			in:   "component:\n  imageRegistry: quay.io\n  defaultRegistry: quay.io\nimage:\n  registry: quay.io\nglobal:\n  other:\n    registry: quay.io\n",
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
			unmapped: []Unmapped{{From: "pilot:9.9.9", Reason: ReasonImplicitDisabled, TagAssumed: true, Host: DockerHub}},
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

func TestLayoutImageSuffixKeys(t *testing.T) {
	headlamp := "config:\n  podDebugImage: \"\"\n  baseImage: node:lts-alpine\n"
	runLayoutCases(t, []layoutCase{
		{
			name: "linkerd controllerImage and pauseImage",
			in:   "controllerImage: cr.l5d.io/linkerd/controller\ncontrollerImageVersion: \"\"\ngateway:\n  pauseImage: \"registry.k8s.io/pause:3.2\"\n",
			want: "controllerImage: harbor.example.com/l5d-proxy/linkerd/controller\ncontrollerImageVersion: \"\"\ngateway:\n  pauseImage: \"harbor.example.com/k8s-proxy/pause:3.2\"\n",
			rewritten: []Rewritten{
				{From: "cr.l5d.io/linkerd/controller:9.9.9", To: "harbor.example.com/l5d-proxy/linkerd/controller:9.9.9", TagAssumed: true},
				{From: "registry.k8s.io/pause:3.2", To: "harbor.example.com/k8s-proxy/pause:3.2"},
			},
		},
		{
			name:     "headlamp baseImage without registry",
			in:       headlamp,
			unmapped: []Unmapped{{From: "node:lts-alpine", Reason: ReasonImplicitDisabled, Host: DockerHub}},
		},
		{
			name:      "headlamp baseImage with implicit registry",
			in:        headlamp,
			implicit:  true,
			want:      "config:\n  podDebugImage: \"\"\n  baseImage: harbor.example.com/dockerhub-proxy/library/node:lts-alpine\n",
			rewritten: []Rewritten{{From: "node:lts-alpine", To: "harbor.example.com/dockerhub-proxy/library/node:lts-alpine"}},
		},
		{
			name:     "a bare word without tag is not a reference",
			in:       "defaultImage: default\nuseStandaloneImage: true\nsomeimage: ghcr.io/x/y:1\nImage: ghcr.io/x/y:1\nkindImage: \"Pod\"\n",
			implicit: true,
		},
	})
}

func TestLayoutRefsUnderImageMap(t *testing.T) {
	cubefs := "image:\n  server: chubaofs/cfs-server:3.2.0\n  csi_driver: ghcr.io/cubefs/cfs-csi-driver:3.2.0.150.0\n" +
		"  csi_provisioner: registry.k8s.io/sig-storage/csi-provisioner:v2.2.2\n  pull_policy: \"IfNotPresent\"\n"
	cubefsOut := "image:\n  server: %s\n  csi_driver: harbor.example.com/ghcr-proxy/cubefs/cfs-csi-driver:3.2.0.150.0\n" +
		"  csi_provisioner: harbor.example.com/k8s-proxy/sig-storage/csi-provisioner:v2.2.2\n  pull_policy: \"IfNotPresent\"\n"
	hosted := []Rewritten{
		{From: "ghcr.io/cubefs/cfs-csi-driver:3.2.0.150.0", To: "harbor.example.com/ghcr-proxy/cubefs/cfs-csi-driver:3.2.0.150.0"},
		{From: "registry.k8s.io/sig-storage/csi-provisioner:v2.2.2", To: "harbor.example.com/k8s-proxy/sig-storage/csi-provisioner:v2.2.2"},
	}
	runLayoutCases(t, []layoutCase{
		{
			name:      "cubefs without implicit registry",
			in:        cubefs,
			want:      fmt.Sprintf(cubefsOut, "chubaofs/cfs-server:3.2.0"),
			rewritten: hosted,
			unmapped:  []Unmapped{{From: "chubaofs/cfs-server:3.2.0", Reason: ReasonImplicitDisabled, Host: DockerHub}},
		},
		{
			name:     "cubefs with implicit registry",
			in:       cubefs,
			implicit: true,
			want:     fmt.Sprintf(cubefsOut, "harbor.example.com/dockerhub-proxy/chubaofs/cfs-server:3.2.0"),
			rewritten: append([]Rewritten{{From: "chubaofs/cfs-server:3.2.0",
				To: "harbor.example.com/dockerhub-proxy/chubaofs/cfs-server:3.2.0"}}, hosted...),
		},
		{
			name: "keda http add-on: shared tag sibling",
			in:   "images:\n  tag: \"\"\n  operator: ghcr.io/kedacore/http-add-on-operator\n  scaler: ghcr.io/kedacore/http-add-on-scaler\n",
			want: "images:\n  tag: \"\"\n  operator: harbor.example.com/ghcr-proxy/kedacore/http-add-on-operator\n  scaler: harbor.example.com/ghcr-proxy/kedacore/http-add-on-scaler\n",
			rewritten: []Rewritten{
				{From: "ghcr.io/kedacore/http-add-on-operator:9.9.9", To: "harbor.example.com/ghcr-proxy/kedacore/http-add-on-operator:9.9.9", TagAssumed: true},
				{From: "ghcr.io/kedacore/http-add-on-scaler:9.9.9", To: "harbor.example.com/ghcr-proxy/kedacore/http-add-on-scaler:9.9.9", TagAssumed: true},
			},
		},
		{
			name:      "an image map with a repository has no child references",
			in:        "image:\n  repository: ghcr.io/x/y\n  extra: quay.io/a/b:1\n",
			want:      "image:\n  repository: harbor.example.com/ghcr-proxy/x/y\n  extra: quay.io/a/b:1\n",
			rewritten: []Rewritten{{From: "ghcr.io/x/y:9.9.9", To: "harbor.example.com/ghcr-proxy/x/y:9.9.9", TagAssumed: true}},
		},
	})
}

func TestLayoutBareRegistryNamespace(t *testing.T) {
	viz := "defaultRegistry: cr.l5d.io/linkerd\nprometheus:\n  image:\n    registry: prom\n    name: prometheus\n    tag: v2.55.1\n"
	vizRegistry := Rewritten{From: "cr.l5d.io/linkerd", To: "harbor.example.com/l5d-proxy/linkerd", Partial: true}
	runLayoutCases(t, []layoutCase{
		{
			name:      "linkerd viz prometheus without implicit registry",
			in:        viz,
			want:      "defaultRegistry: harbor.example.com/l5d-proxy/linkerd\nprometheus:\n  image:\n    registry: prom\n    name: prometheus\n    tag: v2.55.1\n",
			rewritten: []Rewritten{vizRegistry},
			unmapped:  []Unmapped{{From: "prom/prometheus:v2.55.1", Reason: ReasonImplicitDisabled, Host: DockerHub}},
		},
		{
			name:     "linkerd viz prometheus with implicit registry",
			in:       viz,
			implicit: true,
			want:     "defaultRegistry: harbor.example.com/l5d-proxy/linkerd\nprometheus:\n  image:\n    registry: harbor.example.com/dockerhub-proxy/prom\n    name: prometheus\n    tag: v2.55.1\n",
			rewritten: []Rewritten{vizRegistry, {From: "prom/prometheus:v2.55.1",
				To: "harbor.example.com/dockerhub-proxy/prom/prometheus:v2.55.1"}},
		},
		{
			name:     "bitnami-style docker.io registry is not touched twice",
			in:       "image:\n  registry: docker.io\n  repository: bitnami/redis\n  tag: \"7\"\n",
			implicit: true,
			want:     "image:\n  registry: harbor.example.com/dockerhub-proxy\n  repository: bitnami/redis\n  tag: \"7\"\n",
			rewritten: []Rewritten{{From: "docker.io/bitnami/redis:7",
				To: "harbor.example.com/dockerhub-proxy/bitnami/redis:7"}},
		},
	})
}

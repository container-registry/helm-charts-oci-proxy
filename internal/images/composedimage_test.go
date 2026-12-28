package images

import (
	"slices"
	"testing"
)

var nvidiaMapping = NewMapping(map[string]string{
	"docker.io": "harbor.example.com/dockerhub-proxy",
	"nvcr.io":   "harbor.example.com/nvcr-proxy",
	"quay.io":   "harbor.example.com/quay-proxy",
})

// gpu-operator composes repository/image:version, with version defaulting
// to the appVersion (templates/_helpers.tpl gpu-operator.fullimage).
func TestRepositoryAndImageKeysCompose(t *testing.T) {
	const tmpl = "{{ .Values.op.repository }}/{{ .Values.op.image }}:{{ .Values.op.version | default .Chart.AppVersion }}"
	for _, implicit := range []bool{false, true} {
		runRenderCases(t, nvidiaMapping, []renderCase{
			{
				name: "nvcr.io namespace in repository", implicit: implicit, tmpl: tmpl,
				in:        "op:\n  repository: nvcr.io/nvidia/k8s\n  image: container-toolkit\n  version: v1.20.3\n",
				want:      "harbor.example.com/nvcr-proxy/nvidia/k8s/container-toolkit:v1.20.3",
				rewritten: []Rewritten{{From: "nvcr.io/nvidia/k8s/container-toolkit:v1.20.3", To: "harbor.example.com/nvcr-proxy/nvidia/k8s/container-toolkit:v1.20.3"}},
			},
			{
				name: "version from appVersion", implicit: implicit, tmpl: tmpl,
				in:        "op:\n  repository: nvcr.io/nvidia\n  image: gpu-operator\n",
				want:      "harbor.example.com/nvcr-proxy/nvidia/gpu-operator:9.9.9",
				rewritten: []Rewritten{{From: "nvcr.io/nvidia/gpu-operator:9.9.9", To: "harbor.example.com/nvcr-proxy/nvidia/gpu-operator:9.9.9", TagAssumed: true}},
			},
			{
				name: "docker.io namespace is not a library image", implicit: implicit, tmpl: tmpl,
				in:        "op:\n  repository: docker.io/nvidia\n  image: container-toolkit\n  version: 1.0.5\n",
				want:      "harbor.example.com/dockerhub-proxy/nvidia/container-toolkit:1.0.5",
				rewritten: []Rewritten{{From: "docker.io/nvidia/container-toolkit:1.0.5", To: "harbor.example.com/dockerhub-proxy/nvidia/container-toolkit:1.0.5"}},
			},
			{
				name: "docker.io alone is a library image", implicit: implicit, tmpl: tmpl,
				in:        "op:\n  repository: docker.io\n  image: nginx\n  version: \"1\"\n",
				want:      "harbor.example.com/dockerhub-proxy/library/nginx:1",
				rewritten: []Rewritten{{From: "docker.io/nginx:1", To: "harbor.example.com/dockerhub-proxy/library/nginx:1"}},
			},
		})
	}
	runRenderCases(t, nvidiaMapping, []renderCase{
		{
			name: "host-less namespace, implicit", implicit: true, tmpl: tmpl,
			in:        "op:\n  repository: nvidia\n  image: container-toolkit\n  version: 1.0.5\n",
			want:      "harbor.example.com/dockerhub-proxy/nvidia/container-toolkit:1.0.5",
			rewritten: []Rewritten{{From: "nvidia/container-toolkit:1.0.5", To: "harbor.example.com/dockerhub-proxy/nvidia/container-toolkit:1.0.5"}},
		},
		{
			name: "empty repository is a registry left to the user", implicit: true, tmpl: tmpl,
			in:       "op:\n  repository: \"\"\n  image: vgpu-manager\n  version: \"1\"\n",
			want:     "/vgpu-manager:1",
			unmapped: []Unmapped{{From: "vgpu-manager:1", Reason: ReasonImplicitDisabled, Host: DockerHub}},
		},
		{
			name: "host-less namespace, not implicit", tmpl: tmpl,
			in:       "op:\n  repository: nvidia\n  image: container-toolkit\n  version: 1.0.5\n",
			want:     "nvidia/container-toolkit:1.0.5",
			unmapped: []Unmapped{{From: "nvidia/container-toolkit:1.0.5", Reason: ReasonImplicitDisabled, Host: DockerHub}},
		},
	})
}

// A map with registry, repository and image strings has no known layout.
func TestRegistryRepositoryAndImageKeysAreNotRewritten(t *testing.T) {
	in := "op:\n  registry: docker.io\n  repository: nvidia\n  image: container-toolkit\n  tag: \"1\"\n"
	out, rep := rewrite(t, in, true)
	if out != in {
		t.Errorf("values changed:\n%s", out)
	}
	want := []Unmapped{{From: "docker.io/nvidia/container-toolkit", Reason: ReasonAmbiguous}}
	if len(rep.Rewritten) != 0 || !slices.Equal(rep.Unmapped, want) {
		t.Errorf("report %+v, want unmapped %+v", rep, want)
	}
}

package images

import "testing"

const registryTmpl = "{{ .Values.a.registry }}/{{ .Values.a.repository }}:{{ .Values.a.tag }}\n{{ .Values.b.registry }}/{{ .Values.b.repository }}:{{ .Values.b.tag }}"

// An anchored scalar read by maps that need different rewrites of it is left
// as it is; rewriting it for one map would change what the others render.
func TestSharedScalarNeedsTheSameRewriteEverywhere(t *testing.T) {
	for _, implicit := range []bool{false, true} {
		runRenderCases(t, testMapping, []renderCase{
			{
				name: "library insert into a repository another registry reads", implicit: implicit, tmpl: registryTmpl,
				in:   "a: {registry: docker.io, repository: &r nginx, tag: \"1\"}\nb: {registry: quay.io, repository: *r, tag: \"1\"}\n",
				want: "docker.io/nginx:1\nquay.io/nginx:1",
				unmapped: []Unmapped{
					{From: "docker.io/nginx:1", Reason: ReasonSharedValue, Host: DockerHub},
					{From: "quay.io/nginx:1", Reason: ReasonSharedValue, Host: "quay.io"},
				},
			},
			{
				name: "same rewrite everywhere", implicit: implicit, tmpl: registryTmpl,
				in:   "a: {registry: &g ghcr.io, repository: &r x/y, tag: \"1\"}\nb: {registry: *g, repository: *r, tag: \"2\"}\n",
				want: "harbor.example.com/ghcr-proxy/x/y:1\nharbor.example.com/ghcr-proxy/x/y:2",
				rewritten: []Rewritten{
					{From: "ghcr.io/x/y:1", To: "harbor.example.com/ghcr-proxy/x/y:1"},
					{From: "ghcr.io/x/y:2", To: "harbor.example.com/ghcr-proxy/x/y:2"},
				},
			},
		})
	}
	runRenderCases(t, testMapping, []renderCase{
		{
			name: "implied docker.io into a repository a merging map composes", implicit: true,
			tmpl: "{{ .Values.defaults.repository }}:{{ .Values.defaults.tag }}\n{{ .Values.quayImage.registry }}/{{ .Values.quayImage.repository }}:{{ .Values.quayImage.tag }}",
			in:   "defaults: &d {repository: org/app, tag: \"1.0\"}\nquayImage: {<<: *d, registry: quay.io}\n",
			want: "org/app:1.0\nquay.io/org/app:1.0",
			unmapped: []Unmapped{
				{From: "org/app:1.0", Reason: ReasonSharedValue, Host: DockerHub},
				{From: "quay.io/org/app:1.0", Reason: ReasonSharedValue, Host: "quay.io"},
			},
		},
		{
			// c shares nothing with a and b and is still rewritten.
			name: "conflict spreads through shared scalars only", implicit: true,
			tmpl: registryTmpl + "\n{{ .Values.c.registry }}/{{ .Values.c.repository }}:{{ .Values.c.tag }}",
			in: "a: {registry: &g docker.io, repository: &r nginx, tag: \"1\"}\nb: {registry: quay.io, repository: *r, tag: \"1\"}\n" +
				"c: {registry: ghcr.io, repository: x/y, tag: \"3\"}\n",
			want:      "docker.io/nginx:1\nquay.io/nginx:1\nharbor.example.com/ghcr-proxy/x/y:3",
			rewritten: []Rewritten{{From: "ghcr.io/x/y:3", To: "harbor.example.com/ghcr-proxy/x/y:3"}},
			unmapped: []Unmapped{
				{From: "docker.io/nginx:1", Reason: ReasonSharedValue, Host: DockerHub},
				{From: "quay.io/nginx:1", Reason: ReasonSharedValue, Host: "quay.io"},
			},
		},
	})
}

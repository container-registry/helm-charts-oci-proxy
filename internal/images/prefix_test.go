package images

import (
	"strings"
	"testing"
)

func mirrors(t *testing.T, s string) *Mapping {
	t.Helper()
	m, err := ParseMirrors(s)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMappingFind(t *testing.T) {
	m := mirrors(t, "docker.io=h.example.com/hub,docker.io/bitnami=h.example.com/hub/bitnamilegacy,"+
		"docker.io/bitnami/redis=h.example.com/redis,index.docker.io/library=h.example.com/official,"+
		"quay.io/private=-,ghcr.io=-")
	for _, tc := range []struct{ host, path, prefix, target string }{
		{"docker.io", "grafana/grafana", "", "h.example.com/hub"},
		{"docker.io", "bitnami/nginx", "bitnami", "h.example.com/hub/bitnamilegacy"},
		{"docker.io", "bitnami/redis", "bitnami/redis", "h.example.com/redis"},
		{"docker.io", "bitnami/redis/x", "bitnami/redis", "h.example.com/redis"},
		// Only whole path segments match.
		{"docker.io", "bitnami/redis-exporter", "bitnami", "h.example.com/hub/bitnamilegacy"},
		{"docker.io", "bitnamilegacy/redis", "", "h.example.com/hub"},
		{"docker.io", "library/nginx", "library", "h.example.com/official"},
		{"QUAY.io", "private/x", "private", ""},
		{"ghcr.io", "x/y", "", ""},
	} {
		target, prefix, ok := m.Find(tc.host, tc.path)
		if !ok || target != tc.target || prefix != tc.prefix {
			t.Errorf("Find(%s, %s) = %q, %q, %v, want %q, %q", tc.host, tc.path, target, prefix, ok, tc.target, tc.prefix)
		}
	}
	for _, tc := range [][2]string{{"quay.io", "public/x"}, {"gcr.io", "x"}} {
		if _, _, ok := m.Find(tc[0], tc[1]); ok {
			t.Errorf("Find(%s, %s) matched", tc[0], tc[1])
		}
	}
	for _, tc := range []struct {
		host, path string
		want       bool
	}{{"docker.io", "", true}, {"docker.io", "bitnami", true}, {"docker.io", "bitnami/redis", false},
		{"docker.io", "bitna", false}, {"docker.io", "library", false}, {"quay.io", "", true}, {"ghcr.io", "", false}} {
		if got := m.below(tc.host, tc.path); got != tc.want {
			t.Errorf("below(%s, %s) = %v", tc.host, tc.path, got)
		}
	}
}

// Harbor maps hosts only; a static prefix rule applies on top of them.
func TestMergedPrefixRules(t *testing.T) {
	harbor := Static{M: NewMapping(map[string]string{"docker.io": "h.example.com/hub", "quay.io": "h.example.com/quay"})}
	m := Merged{Static{M: mirrors(t, "docker.io/bitnami=h.example.com/legacy,quay.io=-")}, harbor}.Mapping(t.Context())
	for path, want := range map[string]string{"bitnami/x": "h.example.com/legacy", "grafana/x": "h.example.com/hub"} {
		if got, _, _ := m.Find("docker.io", path); got != want {
			t.Errorf("docker.io/%s: %q, want %q", path, got, want)
		}
	}
	if got, _, ok := m.Find("quay.io", "x"); !ok || got != "" {
		t.Errorf("excluded quay.io: %q, %v", got, ok)
	}
}

func TestParseMirrorsPrefixes(t *testing.T) {
	for _, s := range []string{
		"docker.io/=h.example.com/x", "docker.io//a=h.example.com/x", "docker.io/Bitnami=h.example.com/x",
		"docker.io/a:1=h.example.com/x", "bitnami/redis=h.example.com/x", "docker.io/a=h.example.com/x,index.docker.io/a=h.example.com/y",
		"docker.io/a=", "docker.io/a/=-", "https://docker.io/a=-",
	} {
		if _, err := ParseMirrors(s); err == nil {
			t.Errorf("%q is accepted", s)
		}
	}
}

func TestPrefixRules(t *testing.T) {
	const hub = "docker.io=h.example.com/hub"
	const legacy = hub + ",docker.io/bitnami=h.example.com/hub/bitnamilegacy"
	for _, tc := range []struct {
		name, mirrors, in, want string
		// to is the reported rewrite of the first entry, reason the reason of
		// the first unmapped one.
		to, reason string
	}{
		{name: "string", mirrors: legacy, in: "image: docker.io/bitnami/redis:7\n",
			want: "image: h.example.com/hub/bitnamilegacy/redis:7\n", to: "h.example.com/hub/bitnamilegacy/redis:7"},
		{name: "string outside the prefix", mirrors: legacy, in: "image: docker.io/bitnamiold/redis:7\n",
			want: "image: h.example.com/hub/bitnamiold/redis:7\n", to: "h.example.com/hub/bitnamiold/redis:7"},
		{name: "implied docker.io", mirrors: legacy, in: "image: bitnami/redis:7\n",
			want: "image: h.example.com/hub/bitnamilegacy/redis:7\n", to: "h.example.com/hub/bitnamilegacy/redis:7"},
		{name: "whole repository", mirrors: "docker.io/bitnami/redis=h.example.com/x/valkey", in: "image: docker.io/bitnami/redis:7\n",
			want: "image: h.example.com/x/valkey:7\n", to: "h.example.com/x/valkey:7"},
		{name: "official image, library rule", mirrors: "docker.io/library=h.example.com/official", in: "a: {image: \"nginx:1\"}\nb: {image: \"docker.io/nginx:1\"}\n",
			want: "a: {image: \"h.example.com/official/nginx:1\"}\nb: {image: \"h.example.com/official/nginx:1\"}\n", to: "h.example.com/official/nginx:1"},
		{name: "official image, whole repository", mirrors: "docker.io/library/nginx=h.example.com/web", in: "a: {image: \"nginx:1\"}\nb: {image: \"docker.io/nginx:1\"}\nc: {registry: docker.io, repository: nginx, tag: \"1\"}\n",
			want: "a: {image: \"h.example.com/web:1\"}\nb: {image: \"h.example.com/web:1\"}\nc: {registry: h.example.com, repository: web, tag: \"1\"}\n", to: "h.example.com/web:1"},
		{name: "a namespace rule is not an official image", mirrors: hub + ",docker.io/nginx=h.example.com/f5", in: "image: nginx:1\n",
			want: "image: h.example.com/hub/library/nginx:1\n", to: "h.example.com/hub/library/nginx:1"},

		{name: "split keys keep the registry of the host rule", mirrors: legacy, in: "image:\n  registry: docker.io\n  repository: bitnami/redis\n  tag: \"7\"\n",
			want: "image:\n  registry: h.example.com/hub\n  repository: bitnamilegacy/redis\n  tag: \"7\"\n", to: "h.example.com/hub/bitnamilegacy/redis:7"},
		{name: "split keys, target without path", mirrors: "docker.io/bitnami=h.example.com", in: "image: {registry: docker.io, repository: bitnami/redis, tag: \"7\"}\n",
			want: "image: {registry: h.example.com, repository: redis, tag: \"7\"}\n", to: "h.example.com/redis:7"},
		{name: "split keys, official image", mirrors: "docker.io/library=h.example.com/a/official", in: "image: {registry: docker.io, repository: nginx, tag: \"7\"}\n",
			want: "image: {registry: h.example.com/a, repository: official/nginx, tag: \"7\"}\n", to: "h.example.com/a/official/nginx:7"},
		{name: "prefix inside the registry key", mirrors: "quay.io/prometheus=h.example.com/prom", in: "image: {registry: quay.io/prometheus, repository: node, tag: \"7\"}\n",
			want: "image: {registry: h.example.com/prom, repository: node, tag: \"7\"}\n", to: "h.example.com/prom/node:7"},
		{name: "prefix across a registry with a path", mirrors: "quay.io/a/b=h.example.com/x/y", in: "image: {registry: quay.io/a, repository: b/c, tag: \"7\"}\n",
			want: "image: {registry: h.example.com/x, repository: y/c, tag: \"7\"}\n", to: "h.example.com/x/y/c:7"},
		{name: "namespace in the registry key", mirrors: "docker.io/prom=h.example.com/p", in: "image: {registry: prom, repository: node, tag: \"7\"}\n",
			want: "image: {registry: h.example.com/p, repository: node, tag: \"7\"}\n", to: "h.example.com/p/node:7"},
		{name: "gpu-operator layout", mirrors: "ghcr.io/nv/tool=h.example.com/x/kit", in: "a: {repository: ghcr.io/nv, image: tool, version: \"7\"}\n",
			want: "a: {repository: h.example.com/x, image: kit, version: \"7\"}\n", to: "h.example.com/x/kit:7"},
		{name: "no repository would be left", mirrors: "docker.io/bitnami/redis=h.example.com", in: "a: {image: \"docker.io/bitnami/redis:7\"}\nb: {registry: docker.io, repository: bitnami/redis, tag: \"7\"}\n",
			reason: ReasonPrefixRule},

		{name: "excluded prefix", mirrors: hub + ",docker.io/bitnami=-", in: "a: {registry: docker.io, repository: bitnami/redis}\nb: {image: \"bitnami/x:1\"}\n", reason: ReasonExcluded},
		{name: "exception below an excluded prefix", mirrors: "quay.io=-,quay.io/pub=h.example.com/q", in: "image: quay.io/pub/x:1\n",
			want: "image: h.example.com/q/x:1\n", to: "h.example.com/q/x:1"},
		{name: "no rule for the rest of the host", mirrors: "quay.io/pub=h.example.com/q", in: "image: quay.io/other/x:1\n", reason: ReasonNoMapping},

		{name: "registry-only key cannot see the repository", mirrors: legacy, in: "global: {imageRegistry: docker.io}\n", reason: ReasonPrefixRule},
		{name: "registry-only key without a host rule", mirrors: "quay.io/a=h.example.com/q", in: "imageRegistry: quay.io\n", reason: ReasonPrefixRule},
		{name: "registry-only key of another host", mirrors: legacy + ",quay.io=h.example.com/q", in: "imageRegistry: quay.io\n",
			want: "imageRegistry: h.example.com/q\n", to: "h.example.com/q"},
		{name: "registry-only key with the prefix", mirrors: "docker.io/istio=h.example.com/i", in: "global: {hub: docker.io/istio}\n",
			want: "global: {hub: h.example.com/i}\n", to: "h.example.com/i"},
		{name: "registry-only key, excluded", mirrors: "quay.io=-", in: "imageRegistry: quay.io\n", reason: ReasonExcluded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.want == "" {
				tc.want = tc.in
			}
			splices, findings, _, err := RewriteValues(t.Context(), []byte(tc.in), "c", Options{Mapping: mirrors(t, tc.mirrors), Implicit: true})
			if err != nil {
				t.Fatal(err)
			}
			if got := string(Apply([]byte(tc.in), splices)); got != tc.want {
				t.Errorf("values\n%s\nwant\n%s", got, tc.want)
			}
			rep := Resolve(findings, func(string) string { return "" })
			for _, r := range rep.Rewritten {
				if r.To != tc.to {
					t.Errorf("rewritten to %q, want %q", r.To, tc.to)
				}
			}
			for _, u := range rep.Unmapped {
				if u.Reason != tc.reason {
					t.Errorf("unmapped %+v, want reason %q", u, tc.reason)
				}
			}
			if (len(rep.Rewritten) > 0) != (tc.to != "") || (len(rep.Unmapped) > 0) != (tc.reason != "") {
				t.Errorf("report %+v", rep)
			}
		})
	}
}

// A chart-wide registry may replace the registry key, so the repository must
// not carry a part of the target.
func TestPrefixRules_ChartWideRegistryKeepsSplitKeys(t *testing.T) {
	in := "global: {imageRegistry: docker.io}\na: {registry: docker.io, repository: bitnami/redis, tag: \"7\"}\nb: {registry: docker.io, repository: grafana/grafana, tag: \"7\"}\n"
	opt := Options{Mapping: mirrors(t, "docker.io=h.example.com/hub,docker.io/bitnami=h.example.com/hub/bitnamilegacy"), Implicit: true}
	splices, findings, _, err := RewriteValues(t.Context(), []byte(in), "c", opt)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(in, "docker.io, repository: grafana", "h.example.com/hub, repository: grafana", 1)
	if got := string(Apply([]byte(in), splices)); got != want {
		t.Errorf("values\n%s\nwant\n%s", got, want)
	}
	if f := findings[1]; f.Reason != ReasonPrefixRule {
		t.Errorf("%+v", f)
	}
}

// Two maps share the registry by an anchor. The repositories need different
// targets of the same registry, which works; of different ones, it cannot.
func TestPrefixRules_SharedAnchor(t *testing.T) {
	in := "a: {registry: &r docker.io, repository: bitnami/redis}\nb: {registry: *r, repository: grafana/grafana}\n"
	for target, want := range map[string]string{
		"h.example.com/hub/legacy": "a: {registry: &r h.example.com/hub, repository: legacy/redis}\nb: {registry: *r, repository: grafana/grafana}\n",
		"other.example.com/legacy": in,
		"-":                        in,
	} {
		opt := Options{Mapping: mirrors(t, "docker.io=h.example.com/hub,docker.io/bitnami="+target), Implicit: true}
		splices, findings, _, err := RewriteValues(t.Context(), []byte(in), "c", opt)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(Apply([]byte(in), splices)); got != want {
			t.Errorf("%s: values\n%s\nwant\n%s", target, got, want)
		}
		if want == in && findings[1].Reason != ReasonSharedValue {
			t.Errorf("%s: %+v", target, findings[1])
		}
	}
}

func TestPrefixRules_AnnotationAndLock(t *testing.T) {
	opt := Options{Mapping: mirrors(t, "docker.io=h.example.com/hub,docker.io/bitnami=h.example.com/hub/bitnamilegacy,docker.io/bitnami/os-shell=-")}
	list := "- name: a\n  image: docker.io/bitnami/redis:7\n- name: b\n  image: docker.io/bitnami/os-shell:1\n"
	want := strings.Replace(list, "docker.io/bitnami/redis", "h.example.com/hub/bitnamilegacy/redis", 1)
	in := "name: c\nannotations:\n  images: |\n    " + strings.ReplaceAll(strings.TrimSpace(list), "\n", "\n    ") + "\n"
	splices, _, _ := RewriteChartYAML(t.Context(), []byte(in), "c", opt)
	if got := string(Apply([]byte(in), splices)); !strings.Contains(got, strings.ReplaceAll(strings.TrimSpace(want), "\n", "\n    ")) {
		t.Errorf("annotation\n%s", got)
	}
	splices, _, err := RewriteLock(t.Context(), []byte("kind: ImagesLock\nimages:\n"+list), "c", opt)
	if got := string(Apply([]byte("kind: ImagesLock\nimages:\n"+list), splices)); err != nil || got != "kind: ImagesLock\nimages:\n"+want {
		t.Errorf("lock %v\n%s", err, got)
	}
}

// The path of a reference is chart content; matching it must not cost its
// length times its segments.
func TestMappingFind_LongPath(t *testing.T) {
	m := mirrors(t, "docker.io/a/b=h.example.com/x")
	path := strings.Repeat("a/", 2<<20) + "a"
	for range 20 {
		if _, _, ok := m.Find("docker.io", path); ok {
			t.Fatal("matched")
		}
	}
}

package manifest

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
)

// Helm merges a parent's values into a subchart's map, so one map can take its
// registry and its repository from two files. A prefix rule needs both.
func TestImages_PrefixRuleAcrossCharts(t *testing.T) {
	const sub = "image:\n  registry: docker.io\n  repository: bitnami/redis\n  tag: \"7\"\n"
	const mirrored = "h.example.com/hub/bitnamilegacy/redis:7"
	for name, tc := range map[string]struct {
		parent, sub string
		implicit    bool
		rendered    string
		reason      string
	}{
		"nothing overridden":        {sub: sub, rendered: mirrored},
		"tag overridden":            {sub: sub, parent: "redis:\n  image:\n    tag: \"8\"\n", rendered: "h.example.com/hub/bitnamilegacy/redis:8"},
		"repository overridden":     {sub: sub, parent: "redis:\n  image:\n    repository: other/redis\n", rendered: "docker.io/other/redis:7", reason: images.ReasonPrefixRule},
		"repository, implicit":      {sub: sub, implicit: true, parent: "redis:\n  image:\n    repository: other/redis\n", rendered: "docker.io/other/redis:7", reason: images.ReasonPrefixRule},
		"registry overridden":       {sub: sub, parent: "redis:\n  image:\n    registry: docker.io\n", rendered: "docker.io/bitnami/redis:7", reason: images.ReasonPrefixRule},
		"registry and repository":   {sub: sub, parent: "redis:\n  image:\n    registry: docker.io\n    repository: bitnami/valkey\n", rendered: "h.example.com/hub/bitnamilegacy/valkey:7"},
		"repository of a host rule": {sub: "image:\n  registry: docker.io\n  repository: x/redis\n  tag: \"7\"\n", parent: "redis:\n  image:\n    repository: bitnami/redis\n", rendered: "docker.io/bitnami/redis:7", reason: images.ReasonPrefixRule},
		"global registry":           {sub: sub, parent: "global:\n  imageRegistry: docker.io\n", rendered: "docker.io/bitnami/redis:7", reason: images.ReasonPrefixRule},
		"map at the top level":      {sub: "registry: docker.io\nrepository: bitnami/redis\ntag: \"7\"\n", parent: "redis:\n  repository: other/redis\n", rendered: "docker.io/other/redis:7", reason: images.ReasonPrefixRule},
	} {
		t.Run(name, func(t *testing.T) {
			tgz := tarballOf(t, [][2]string{
				{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\ndependencies:\n- name: redis\n  version: 1.0.0\n"},
				{"demo/values.yaml", tc.parent},
				{"demo/charts/redis/Chart.yaml", "apiVersion: v2\nname: redis\nversion: 1.0.0\n"},
				{"demo/charts/redis/values.yaml", tc.sub},
				{"demo/charts/redis/templates/pod.yaml", "{{- $i := .Values.image | default .Values }}\nimage: {{ $i.registry }}/{{ $i.repository }}:{{ $i.tag }}\n"},
			})
			f, src, _ := newImageFixture(t, tgz)
			f.m.config.Images.Implicit = tc.implicit
			mapping, err := images.ParseMirrors("docker.io=h.example.com/hub,docker.io/bitnami=h.example.com/hub/bitnamilegacy")
			if err != nil {
				t.Fatal(err)
			}
			src.mu.Lock()
			src.s = mapping
			src.mu.Unlock()
			_, body := f.manifest(t, "")
			man := manifestOf(t, body)
			if got := renderedImages(t, readLayer(t, f, man.Layers[0].Digest)); !slices.Equal(got, []string{tc.rendered}) {
				t.Errorf("rendered %q, want %q", got, tc.rendered)
			}
			raw := man.Annotations[AnnotationImagesUnmapped]
			if tc.reason == "" {
				if raw != "" {
					t.Errorf("unmapped %s, want none", raw)
				}
				return
			}
			var unmapped []images.Unmapped
			if err := json.Unmarshal([]byte(raw), &unmapped); err != nil {
				t.Fatalf("%v: %q", err, raw)
			}
			// The subchart's own reference, whatever the parent makes of it.
			if !slices.ContainsFunc(unmapped, func(u images.Unmapped) bool {
				return strings.HasSuffix(u.From, "/redis:7") && u.Reason == tc.reason
			}) {
				t.Errorf("unmapped %s, want the image of the subchart with reason %s", raw, tc.reason)
			}
		})
	}
}

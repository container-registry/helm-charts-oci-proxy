package images

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func equalRewritten(got, want []Rewritten) bool {
	return slices.EqualFunc(got, want, func(a, b Rewritten) bool {
		a.Paths, b.Paths = nil, nil
		return reflect.DeepEqual(a, b)
	})
}

func equalUnmapped(got, want []Unmapped) bool {
	return slices.EqualFunc(got, want, func(a, b Unmapped) bool {
		a.Paths, b.Paths = nil, nil
		return reflect.DeepEqual(a, b)
	})
}

func pathsOf(rep Report) map[string][]string {
	out := map[string][]string{}
	for _, r := range rep.Rewritten {
		out[r.From] = r.Paths
	}
	for _, u := range rep.Unmapped {
		out[u.From] = u.Paths
	}
	return out
}

func TestReportNamesTheValuesPath(t *testing.T) {
	in := `global:
  imageRegistry: quay.io
prometheusOperator:
  image: {registry: quay.io, repository: org/op, tag: "1"}
  thanosImage: {registry: quay.io, repository: thanos/thanos, tag: "2"}
controllerImage: ghcr.io/x/controller:3
single:
  image: gcr.io/x/single:4
images:
  csi: ghcr.io/x/csi:5
proxy:
  image: {name: ghcr.io/x/proxy, tag: "6"}
gpu: {repository: ghcr.io/nvidia, image: toolkit, version: "7"}
templated:
  image: "{{ .Values.x }}"
sidecars:
- name: a
  image: ghcr.io/x/a:8
- nested:
  - image: {repository: gcr.io/x/b, tag: "9"}
repository: ghcr.io/x/root
tag: "10"
`
	_, rep := rewrite(t, in, false)
	want := map[string][]string{
		"quay.io":                  {"global.imageRegistry"},
		"quay.io/org/op:1":         {"prometheusOperator.image.repository"},
		"quay.io/thanos/thanos:2":  {"prometheusOperator.thanosImage.repository"},
		"ghcr.io/x/controller:3":   {"controllerImage"},
		"gcr.io/x/single:4":        {"single.image"},
		"ghcr.io/x/csi:5":          {"images.csi"},
		"ghcr.io/x/proxy:6":        {"proxy.image.name"},
		"ghcr.io/nvidia/toolkit:7": {"gpu.image"},
		"{{ .Values.x }}":          {"templated.image"},
		"ghcr.io/x/a:8":            {"sidecars[0].image"},
		"gcr.io/x/b:9":             {"sidecars[1].nested[0].image.repository"},
		"ghcr.io/x/root:10":        {"repository"},
	}
	if got := pathsOf(rep); !reflect.DeepEqual(got, want) {
		t.Errorf("paths\n%v\nwant\n%v", got, want)
	}
}

// Entries stay one per reference; the places it was found in are merged, and
// a merge key is not a place of its own.
func TestReportMergesPathsOfOneReference(t *testing.T) {
	in := `base: &b {repository: quay.io/x/y, tag: "1"}
alias: *b
again: {image: "quay.io/x/y:1"}
merged:
  <<: *b
  tag: "2"
`
	_, rep := rewrite(t, in, false)
	want := map[string][]string{
		"quay.io/x/y:1": {"base.repository", "alias.repository", "again.image"},
		"quay.io/x/y:2": {"merged.repository"},
	}
	if got := pathsOf(rep); len(rep.Rewritten) != 2 || !reflect.DeepEqual(got, want) {
		t.Errorf("paths %v, want %v", got, want)
	}
}

// A path with a merge key in it cannot be used with --set.
func TestReportHasNoPathsThroughMergeKeys(t *testing.T) {
	in := "a:\n  <<: {image: {repository: quay.io/x/y, tag: \"1\"}}\nb:\n- c:\n    <<: {image: {repository: quay.io/x/z, tag: \"1\"}}\n"
	_, rep := rewrite(t, in, false)
	want := map[string][]string{"quay.io/x/y:1": nil, "quay.io/x/z:1": nil}
	if got := pathsOf(rep); !reflect.DeepEqual(got, want) {
		t.Errorf("paths %q, want none", got)
	}
}

func TestReportPathsOfSubchartsAndAnnotations(t *testing.T) {
	fs := []Finding{
		{Dir: "top", Base: "quay.io/x/y", Suffix: ":1", Target: "h.example.com/q", PrefixLen: 7, At: []string{"image"}},
		{Dir: "top/charts/a", Base: "quay.io/x/y", Suffix: ":1", Target: "h.example.com/q", PrefixLen: 7, At: []string{"image"}},
		{Dir: "top/charts/a/charts/b", Base: "gcr.io/x", Suffix: ":1", Reason: ReasonNoMapping, At: []string{"image"}},
		{Dir: "top", Base: "quay.io/only/annotated", Suffix: ":1", Target: "h.example.com/q", PrefixLen: 7},
	}
	rep := Resolve(fs, func(string) string { return "" })
	b, _ := json.Marshal(rep.Rewritten)
	want := `[{"from":"quay.io/x/y:1","to":"h.example.com/q/x/y:1","paths":["image","charts/a:image"]},` +
		`{"from":"quay.io/only/annotated:1","to":"h.example.com/q/only/annotated:1"}]`
	if string(b) != want {
		t.Errorf("rewritten %s\nwant %s", b, want)
	}
	if got := pathsOf(rep)["gcr.io/x:1"]; !slices.Equal(got, []string{"charts/a/charts/b:image"}) {
		t.Errorf("unmapped paths %q", got)
	}
}

// A chart author controls keys and how often a reference occurs; neither may
// blow up the manifest.
func TestReportPathsAreBounded(t *testing.T) {
	encoded := func(rep Report) (n int) {
		for _, ps := range pathsOf(rep) {
			for _, p := range ps {
				b, _ := json.Marshal(p)
				n += len(b) + 1
			}
		}
		return n
	}
	var many, distinct, escaped strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&many, "k%d: {image: \"quay.io/x/y:1\"}\n", i)
		fmt.Fprintf(&distinct, "%s%d: {image: \"quay.io/x/y%d:1\"}\n", strings.Repeat("k", 200), i, i)
		fmt.Fprintf(&escaped, "%s%d: {image: \"quay.io/x/y%d:1\"}\n", strings.Repeat("<", 200), i, i)
	}
	_, rep := rewrite(t, many.String(), false)
	if got := pathsOf(rep); len(got) != 1 || len(got["quay.io/x/y:1"]) != maxReportPaths {
		t.Errorf("paths %v, want %d of one entry", got, maxReportPaths)
	}
	for _, in := range []string{distinct.String(), escaped.String()} {
		_, rep = rewrite(t, in, false)
		if len(rep.Rewritten) != 5000 {
			t.Errorf("%d entries, want all 5000", len(rep.Rewritten))
		}
		if n := encoded(rep); n == 0 || n > maxReportPathBytes {
			t.Errorf("%d bytes of paths, want 1 to %d", n, maxReportPathBytes)
		}
	}
	long := strings.Repeat("k", maxReportPathLen)
	_, rep = rewrite(t, "? "+long+"\n: {image: \"quay.io/x/y:1\"}\n", false)
	if len(rep.Rewritten) != 1 || rep.Rewritten[0].Paths != nil {
		t.Errorf("an over-long path is reported: %+v", rep.Rewritten)
	}
}

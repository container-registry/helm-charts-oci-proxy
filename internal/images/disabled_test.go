package images

import (
	"strings"
	"testing"
)

func TestDisabledComponents(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want bool
	}{
		"the image map":             {"a: {image: {enabled: false, repository: quay.io/x/y, tag: \"1\"}}\n", true},
		"a parent":                  {"a: {enabled: false, image: {repository: quay.io/x/y, tag: \"1\"}}\n", true},
		"any ancestor":              {"a: {enabled: false, b: {enabled: true, c: {image: \"quay.io/x/y:1\"}}}\n", true},
		"the whole chart":           {"enabled: false\nimage: quay.io/x/y:1\n", true},
		"a string found by its key": {"a: {enabled: false, controllerImage: \"quay.io/x/y:1\"}\n", true},
		"in a sequence":             {"a: {enabled: false, l: [{image: \"quay.io/x/y:1\"}]}\n", true},
		"a sequence item":           {"l: [{enabled: false, image: \"quay.io/x/y:1\"}]\n", true},
		"every use of an anchor":    {"a: {enabled: false, image: &i {repository: quay.io/x/y, tag: \"1\"}}\nb: {enabled: false, image: *i}\n", true},
		"in two places":             {"a: {enabled: false, image: \"quay.io/x/y:1\"}\nb: {enabled: False, image: \"quay.io/x/y:1\"}\n", true},

		"enabled":                        {"a: {enabled: true, image: \"quay.io/x/y:1\"}\n", false},
		"no enabled key":                 {"a: {image: \"quay.io/x/y:1\"}\n", false},
		"a sibling":                      {"a: {metrics: {enabled: false}, image: \"quay.io/x/y:1\"}\n", false},
		"a string":                       {"a: {enabled: \"false\", image: \"quay.io/x/y:1\"}\n", false},
		"no literal false":               {"a: {enabled: no, image: \"quay.io/x/y:1\"}\nb: {enabled: 0}\n", false},
		"null":                           {"a: {enabled: null, image: \"quay.io/x/y:1\"}\n", false},
		"another key":                    {"a: {create: false, image: \"quay.io/x/y:1\"}\n", false},
		"one use of an anchor":           {"a: {enabled: false, image: &i {repository: quay.io/x/y, tag: \"1\"}}\nb: {enabled: true, image: *i}\n", false},
		"one use of an anchor in a list": {"a: {enabled: false, l: [&i {image: \"quay.io/x/y:1\"}]}\nb: [*i]\n", false},
		"one of two places":              {"a: {enabled: false, image: \"quay.io/x/y:1\"}\nb: {image: \"quay.io/x/y:1\"}\n", false},
		"other place first":              {"b: {image: \"quay.io/x/y:1\"}\na: {enabled: false, image: \"quay.io/x/y:1\"}\n", false},
		"merged and enabled again":       {"d: &d {enabled: false, image: {repository: quay.io/x/y, tag: \"1\"}}\na: {<<: *d, enabled: true}\n", false},
		"merged by a list":               {"d: &d {enabled: false, image: {repository: quay.io/x/y, tag: \"1\"}}\na: {<<: [*d], enabled: true}\n", false},
		"merged as disabled":             {"off: &o {enabled: false}\na: {<<: *o, image: \"quay.io/x/y:1\"}\n", true},
	} {
		got, rep := rewrite(t, tc.in, false)
		if len(rep.Rewritten) != 1 || rep.Rewritten[0].Disabled != tc.want {
			t.Errorf("%s: %+v, want disabled %v", name, rep.Rewritten, tc.want)
		}
		if !strings.Contains(got, "harbor.example.com/quay-proxy") {
			t.Errorf("%s: not rewritten:\n%s", name, got)
		}
	}
}

// The images annotation and Images.lock list the images of all components, so
// they do not tell that one is enabled.
func TestDisabledComponents_ListedInChartYAML(t *testing.T) {
	const values = "a: {enabled: false, image: \"quay.io/x/y:1\"}\n"
	const chart = "annotations:\n  images: |\n    - image: quay.io/x/y:1\n    - image: quay.io/x/only:1\n"
	opt := Options{Mapping: testMapping}
	_, fromChart, _ := RewriteChartYAML(t.Context(), []byte(chart), "c", opt)
	_, fromValues, _, err := RewriteValues(t.Context(), []byte(values), "c", opt)
	if err != nil {
		t.Fatal(err)
	}
	for _, fs := range [][]Finding{append(append([]Finding{}, fromChart...), fromValues...), append(append([]Finding{}, fromValues...), fromChart...)} {
		rewritten := Resolve(fs, func(string) string { return "" }).Rewritten
		if len(rewritten) != 2 {
			t.Errorf("rewritten %+v, want the image of both files and the one only Chart.yaml names", rewritten)
		}
		for _, r := range rewritten {
			if want := r.From == "quay.io/x/y:1"; r.Disabled != want {
				t.Errorf("%s disabled %v, want %v", r.From, r.Disabled, want)
			}
		}
	}
}

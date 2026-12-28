//go:build acceptance

package acceptance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/cucumber/godog"
	"helm.sh/helm/v3/pkg/chartutil"
	"sigs.k8s.io/yaml"
)

func registerChartSteps(sc *godog.ScenarioContext, w *world) {
	pull := func(chartRef, version string) error {
		p, err := w.helmPull(chartRef, version)
		if err != nil {
			return err
		}
		w.pull = p
		return nil
	}
	renderRef := func(chartRef, version string, sets []string) error {
		if err := pull(chartRef, version); err != nil {
			return err
		}
		w.render = renderChart(w.pull.dir, sets)
		return nil
	}
	sc.Step(`^I pull "([^"]*)" version "([^"]*)" through the proxy$`, pull)
	sc.Step(`^I pull "([^"]*)" version "([^"]*)" through the proxy as "([^"]*)"$`, func(chartRef, version, alias string) error {
		if err := pull(chartRef, version); err != nil {
			return err
		}
		w.pulls[alias] = w.pull
		return nil
	})
	sc.Step(`^I render "([^"]*)" version "([^"]*)" through the proxy$`, func(chartRef, version string) error {
		return renderRef(chartRef, version, nil)
	})
	sc.Step(`^I render "([^"]*)" version "([^"]*)" through the proxy with "--set ([^"]*)"$`, func(chartRef, version, set string) error {
		return renderRef(chartRef, version, []string{set})
	})
	sc.Step(`^I render the pulled chart$`, func() error {
		if w.pull == nil {
			return fmt.Errorf("no chart was pulled")
		}
		w.render = renderChart(w.pull.dir, nil)
		return nil
	})
	sc.Step(`^I fetch the manifest of "([^"]*)" version "([^"]*)"$`, func(chartRef, version string) error {
		_, err := w.fetchManifest(chartRef, version, "")
		return err
	})
	sc.Step(`^I fetch the manifest of "([^"]*)" version "([^"]*)" with the query "([^"]*)"$`, func(chartRef, version, q string) error {
		_, err := w.fetchManifest(chartRef, version, q)
		return err
	})
	sc.Step(`^the proxy answers (\d+)$`, func(status int) error {
		if w.manifest == nil {
			return fmt.Errorf("no manifest was fetched")
		}
		if w.manifest.status != status {
			return fmt.Errorf("the proxy answered %d, want %d: %s", w.manifest.status, status, w.manifest.raw)
		}
		return nil
	})

	sc.Step(`^I remember the chart digest as "([^"]*)"$`, func(name string) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		w.digests[name] = m.digest
		return nil
	})
	// The chart layer digest is the digest of the archive; the chart digest is
	// the manifest's, which also covers the manifest annotations.
	sc.Step(`^I remember the chart layer digest as "([^"]*)"$`, func(name string) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		w.digests[name], err = m.chartLayer()
		return err
	})
	sc.Step(`^the chart layer digest equals "([^"]*)"$`, func(name string) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		layer, err := m.chartLayer()
		if err != nil {
			return err
		}
		if layer != w.digests[name] {
			return fmt.Errorf("chart layer digest %s, want %s (%s)", layer, w.digests[name], name)
		}
		return nil
	})
	sc.Step(`^the chart digest equals "([^"]*)"$`, func(name string) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		if m.digest != w.digests[name] {
			return fmt.Errorf("digest %s, want %s (%s)", m.digest, w.digests[name], name)
		}
		return nil
	})
	sc.Step(`^the chart digest differs from "([^"]*)"$`, func(name string) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		if m.digest == w.digests[name] {
			return fmt.Errorf("digest %s equals the one remembered as %q", m.digest, name)
		}
		return nil
	})
	sc.Step(`^the chart digest differs from the one pulled as "([^"]*)"$`, func(alias string) error {
		before, ok := w.pulls[alias]
		if !ok || w.pull == nil {
			return fmt.Errorf("no pull named %q", alias)
		}
		if w.pull.digest == before.digest {
			return fmt.Errorf("digest %s equals the one of %q", w.pull.digest, alias)
		}
		return nil
	})
	layerVsUpstream := func(wantEqual bool) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		layer, err := m.chartLayer()
		if err != nil {
			return err
		}
		up, err := w.upstreamArchive(m.chartRef, m.version)
		if err != nil {
			return err
		}
		equal := layer == sha256Digest(up)
		if equal != wantEqual {
			return fmt.Errorf("chart layer %s, upstream archive %s, want equal=%v", layer, sha256Digest(up), wantEqual)
		}
		if wantEqual {
			served, err := w.downloadBlob(m.chartRef, layer)
			if err != nil {
				return err
			}
			if !bytes.Equal(served, up) {
				return fmt.Errorf("served layer bytes differ from the upstream archive")
			}
		}
		return nil
	}
	sc.Step(`^the chart layer is byte for byte the upstream archive$`, func() error { return layerVsUpstream(true) })
	sc.Step(`^the chart layer differs from the upstream archive$`, func() error { return layerVsUpstream(false) })
	sc.Step(`^I download the chart layer of the "([^"]*)" manifest served first$`, func(chartRef string) error {
		m, ok := w.firstManifest[chartRef]
		if !ok {
			return fmt.Errorf("no manifest of %s was served", chartRef)
		}
		layer, err := m.chartLayer()
		if err != nil {
			return err
		}
		w.manifest = m
		w.layer, err = w.downloadBlob(chartRef, layer)
		return err
	})
	sc.Step(`^I download the chart layer of that manifest$`, func() error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		layer, err := m.chartLayer()
		if err != nil {
			return err
		}
		w.layer, err = w.downloadBlob(m.chartRef, layer)
		return err
	})
	sc.Step(`^the downloaded layer matches the digest in that manifest$`, func() error {
		layer, err := w.manifest.chartLayer()
		if err != nil {
			return err
		}
		if got := sha256Digest(w.layer); got != layer {
			return fmt.Errorf("downloaded layer has digest %s, manifest says %s", got, layer)
		}
		return nil
	})
	sc.Step(`^the downloaded layer contains "([^"]*)" in "([^"]*)"$`, func(s, file string) error {
		_, rel, _ := strings.Cut(file, "/")
		b, err := archiveFile(w.layer, rel)
		if err != nil {
			return err
		}
		if !bytes.Contains(b, []byte(s)) {
			return fmt.Errorf("%s of the downloaded layer does not contain %q", file, s)
		}
		return nil
	})

	registerRenderSteps(sc, w)
	registerFileSteps(sc, w)
	registerAnnotationSteps(sc, w)
}

func (w *world) okRender() (*rendered, error) {
	if w.render == nil {
		return nil, fmt.Errorf("nothing was rendered")
	}
	if w.render.err != nil {
		return nil, fmt.Errorf("rendering failed: %w", w.render.err)
	}
	return w.render, nil
}

func registerRenderSteps(sc *godog.ScenarioContext, w *world) {
	sc.Step(`^the rendered images are:$`, func(doc *godog.DocString) error {
		r, err := w.okRender()
		if err != nil {
			return err
		}
		var want []string
		for _, l := range strings.Split(w.expand(doc.Content), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				want = append(want, l)
			}
		}
		got := r.imageLines()
		if !sameMultiset(got, want) {
			return fmt.Errorf("rendered image lines:\n  %s\nwant (any order):\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
		return nil
	})
	sc.Step(`^the rendered images include "([^"]*)"$`, func(img string) error {
		r, err := w.okRender()
		if err != nil {
			return err
		}
		img = w.expand(img)
		for _, got := range r.images() {
			if got == img {
				return nil
			}
		}
		return fmt.Errorf("%s is not rendered; rendered images:\n  %s", img, strings.Join(r.images(), "\n  "))
	})
	sc.Step(`^no rendered image starts with "([^"]*)"$`, func(prefix string) error {
		r, err := w.okRender()
		if err != nil {
			return err
		}
		for _, got := range r.images() {
			if strings.HasPrefix(got, prefix) {
				return fmt.Errorf("rendered image %s starts with %s", got, prefix)
			}
		}
		return nil
	})
	sc.Step(`^no rendered image contains "([^"]*)" twice$`, func(s string) error {
		r, err := w.okRender()
		if err != nil {
			return err
		}
		for _, got := range r.images() {
			if strings.Count(got, s) > 1 {
				return fmt.Errorf("rendered image %s contains %s twice", got, s)
			}
		}
		return nil
	})
	sc.Step(`^the rendering fails with "([^"]*)"$`, func(s string) error {
		if w.render == nil {
			return fmt.Errorf("nothing was rendered")
		}
		if w.render.err == nil || !strings.Contains(w.render.err.Error(), s) {
			return fmt.Errorf("rendering error %v, want one containing %q", w.render.err, s)
		}
		return nil
	})
	sc.Step(`^the install dry run completes and its output contains "([^"]*)" (\d+) times$`, func(s string, n int) error {
		r, err := w.okRender()
		if err != nil {
			return err
		}
		if got := strings.Count(r.output+r.notes, s); got != n {
			return fmt.Errorf("%q appears %d times, want %d; notes:\n%s", s, got, n, r.notes)
		}
		return nil
	})
	sc.Step(`^the install dry run output contains no "([^"]*)"$`, func(s string) error {
		r, err := w.okRender()
		if err != nil {
			return err
		}
		if strings.Contains(r.output+r.notes, s) {
			return fmt.Errorf("output contains %q; notes:\n%s", s, r.notes)
		}
		return nil
	})
}

func sameMultiset(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func (w *world) pulledFile(rel string) ([]byte, error) {
	if w.pull == nil {
		return nil, fmt.Errorf("no chart was pulled")
	}
	return os.ReadFile(filepath.Join(w.pull.dir, filepath.FromSlash(rel)))
}

func (w *world) upstreamFile(rel string) ([]byte, error) {
	if w.pull == nil {
		return nil, fmt.Errorf("no chart was pulled")
	}
	up, err := w.upstreamArchive(w.pull.chartRef, w.pull.version)
	if err != nil {
		return nil, err
	}
	return archiveFile(up, rel)
}

func lines(b []byte) []string { return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") }

func countTrimmed(ls []string, want string) int {
	n := 0
	for _, l := range ls {
		if strings.TrimSpace(l) == want {
			n++
		}
	}
	return n
}

// diffOnly checks that two files have the same lines except n, all of which
// match pattern in the new file, which is what the guide's diff | grep -c shows.
func diffOnly(before, after []byte, n int, pattern string) error {
	a, b := lines(before), lines(after)
	if len(a) != len(b) {
		return fmt.Errorf("line count changed from %d to %d", len(a), len(b))
	}
	var changed []string
	for i := range a {
		if a[i] != b[i] {
			changed = append(changed, fmt.Sprintf("%d: %s", i+1, b[i]))
			if !strings.Contains(b[i], pattern) {
				return fmt.Errorf("line %d changed and does not match %q: %q -> %q", i+1, pattern, a[i], b[i])
			}
		}
	}
	if len(changed) != n {
		return fmt.Errorf("%d lines differ, want %d:\n  %s", len(changed), n, strings.Join(changed, "\n  "))
	}
	return nil
}

func registerFileSteps(sc *godog.ScenarioContext, w *world) {
	sc.Step(`^the pulled chart's "([^"]*)" contains the line "(.*)"$`, func(file, line string) error {
		b, err := w.pulledFile(file)
		if err != nil {
			return err
		}
		if countTrimmed(lines(b), line) == 0 {
			return fmt.Errorf("%s has no line %q:\n%s", file, line, b)
		}
		return nil
	})
	sc.Step(`^the pulled chart's "([^"]*)" contains the line "(.*)" (\d+) times$`, func(file, line string, n int) error {
		b, err := w.pulledFile(file)
		if err != nil {
			return err
		}
		if got := countTrimmed(lines(b), line); got != n {
			return fmt.Errorf("%s has the line %q %d times, want %d", file, line, got, n)
		}
		return nil
	})
	sc.Step(`^the pulled chart's "([^"]*)" does not contain the line "(.*)"$`, func(file, line string) error {
		b, err := w.pulledFile(file)
		if err != nil {
			return err
		}
		if countTrimmed(lines(b), line) > 0 {
			return fmt.Errorf("%s still has the line %q", file, line)
		}
		return nil
	})
	sc.Step(`^the pulled chart's "([^"]*)" differs from the one pulled as "([^"]*)" only on (\d+) lines, all matching "([^"]*)"$`,
		func(file, alias string, n int, pattern string) error {
			before, ok := w.pulls[alias]
			if !ok {
				return fmt.Errorf("no pull named %q", alias)
			}
			a, err := os.ReadFile(filepath.Join(before.dir, file))
			if err != nil {
				return err
			}
			b, err := w.pulledFile(file)
			if err != nil {
				return err
			}
			return diffOnly(a, b, n, pattern)
		})
	sc.Step(`^the pulled chart's "([^"]*)" differs from the upstream file only on (\d+) lines, all matching "([^"]*)"$`,
		func(file string, n int, pattern string) error {
			a, err := w.upstreamFile(file)
			if err != nil {
				return err
			}
			b, err := w.pulledFile(file)
			if err != nil {
				return err
			}
			return diffOnly(a, b, n, pattern)
		})
	sc.Step(`^the lines of the pulled chart's "([^"]*)" matching "([^"]*)" are:$`, func(file, pattern string, doc *godog.DocString) error {
		b, err := w.pulledFile(file)
		if err != nil {
			return err
		}
		var got []string
		for _, l := range lines(b) {
			if strings.Contains(l, pattern) {
				got = append(got, strings.TrimSpace(l))
			}
		}
		return equalLines(got, docLines(doc, true))
	})
	sc.Step(`^the numbered lines of the pulled chart's "([^"]*)" matching "([^"]*)" are:$`, func(file, pattern string, doc *godog.DocString) error {
		b, err := w.pulledFile(file)
		if err != nil {
			return err
		}
		var got []string
		for i, l := range lines(b) {
			if strings.Contains(l, pattern) {
				got = append(got, fmt.Sprintf("%d:%s", i+1, l))
			}
		}
		return equalLines(got, docLines(doc, false))
	})
	sc.Step(`^lines (\d+) to (\d+) of the pulled chart's "([^"]*)" are:$`, func(from, to int, file string, doc *godog.DocString) error {
		b, err := w.pulledFile(file)
		if err != nil {
			return err
		}
		ls := lines(b)
		if to > len(ls) {
			return fmt.Errorf("%s has only %d lines", file, len(ls))
		}
		return equalLines(ls[from-1:to], strings.Split(doc.Content, "\n"))
	})
	sc.Step(`^line numbers of the pulled chart's "([^"]*)" match the upstream file$`, func(file string) error {
		a, err := w.upstreamFile(file)
		if err != nil {
			return err
		}
		b, err := w.pulledFile(file)
		if err != nil {
			return err
		}
		al, bl := lines(a), lines(b)
		if len(al) != len(bl) {
			return fmt.Errorf("%s has %d lines, upstream %d", file, len(bl), len(al))
		}
		for i := range al {
			ka, _, _ := strings.Cut(al[i], ":")
			kb, _, _ := strings.Cut(bl[i], ":")
			if ka != kb {
				return fmt.Errorf("line %d moved: upstream %q, served %q", i+1, al[i], bl[i])
			}
		}
		return nil
	})
	sc.Step(`^the pulled chart's "([^"]*)" has as many lines matching "([^"]*)" as the upstream file$`, func(file, pattern string) error {
		a, err := w.upstreamFile(file)
		if err != nil {
			return err
		}
		b, err := w.pulledFile(file)
		if err != nil {
			return err
		}
		re := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(pattern))
		count := func(ls []string) (n int) {
			for _, l := range ls {
				if re.MatchString(l) {
					n++
				}
			}
			return n
		}
		if ca, cb := count(lines(a)), count(lines(b)); ca != cb {
			return fmt.Errorf("%d lines start with %q, upstream %d", cb, pattern, ca)
		}
		return nil
	})
	sc.Step(`^the "images" annotation of the pulled chart's Chart.yaml contains:$`, func(doc *godog.DocString) error {
		got, err := w.pulledImagesAnnotation()
		if err != nil {
			return err
		}
		var want []map[string]string
		if err := yaml.Unmarshal([]byte(doc.Content), &want); err != nil {
			return err
		}
		for _, e := range want {
			found := false
			for _, g := range got {
				found = found || (g["name"] == e["name"] && g["image"] == e["image"])
			}
			if !found {
				return fmt.Errorf("images annotation has no %v; it is %v", e, got)
			}
		}
		return nil
	})
	sc.Step(`^all (\d+) entries of the "images" annotation of the pulled chart start with "([^"]*)"$`, func(n int, prefix string) error {
		got, err := w.pulledImagesAnnotation()
		if err != nil {
			return err
		}
		if len(got) != n {
			return fmt.Errorf("images annotation has %d entries, want %d", len(got), n)
		}
		for _, g := range got {
			if !strings.HasPrefix(g["image"], prefix) {
				return fmt.Errorf("images annotation entry %s: %s does not start with %s", g["name"], g["image"], prefix)
			}
		}
		return nil
	})
	sc.Step(`^every "([^"]*)" line of the pulled chart's "([^"]*)" reads "([^"]*)"$`, func(old, file, now string) error {
		up, err := w.upstreamFile(file)
		if err != nil {
			return err
		}
		b, err := w.pulledFile(file)
		if err != nil {
			return err
		}
		want := countTrimmed(lines(up), old)
		if want == 0 {
			return fmt.Errorf("the upstream %s has no %q line", file, old)
		}
		if left := countTrimmed(lines(b), old); left > 0 {
			return fmt.Errorf("%d %q lines left", left, old)
		}
		if got := countTrimmed(lines(b), now); got != want {
			return fmt.Errorf("%d %q lines, want %d", got, now, want)
		}
		return nil
	})
	sc.Step(`^the pulled chart's Chart.yaml has no "([^"]*)" annotation$`, func(key string) error {
		md, err := chartutil.LoadChartfile(filepath.Join(w.pull.dir, "Chart.yaml"))
		if err != nil {
			return err
		}
		if v, ok := md.Annotations[key]; ok {
			return fmt.Errorf("Chart.yaml has the annotation %s: %s", key, v)
		}
		return nil
	})
	sc.Step(`^the pulled chart's "([^"]*)" is byte for byte the upstream one$`, func(file string) error {
		a, err := w.upstreamFile(file)
		if err != nil {
			return err
		}
		b, err := w.pulledFile(file)
		if err != nil {
			return err
		}
		if !bytes.Equal(a, b) {
			return fmt.Errorf("%s differs from upstream (%s vs %s)", file, sha256Digest(b), sha256Digest(a))
		}
		return nil
	})
}

func docLines(doc *godog.DocString, trim bool) []string {
	var out []string
	for _, l := range strings.Split(doc.Content, "\n") {
		if trim {
			l = strings.TrimSpace(l)
		}
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

func equalLines(got, want []string) error {
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		return fmt.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	return nil
}

func (w *world) pulledImagesAnnotation() ([]map[string]string, error) {
	if w.pull == nil {
		return nil, fmt.Errorf("no chart was pulled")
	}
	md, err := chartutil.LoadChartfile(filepath.Join(w.pull.dir, "Chart.yaml"))
	if err != nil {
		return nil, err
	}
	v, ok := md.Annotations["images"]
	if !ok {
		return nil, fmt.Errorf("Chart.yaml has no images annotation")
	}
	var out []map[string]string
	return out, yaml.Unmarshal([]byte(v), &out)
}

func registerAnnotationSteps(sc *godog.ScenarioContext, w *world) {
	sc.Step(`^the manifest has the annotation "([^"]*)"$`, func(key string) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		if _, ok := m.Annotations[key]; !ok {
			return fmt.Errorf("no annotation %s; annotations: %s", key, annotationNames(m.Annotations))
		}
		return nil
	})
	sc.Step(`^the manifest has no annotation "([^"]*)"$`, func(key string) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		if v, ok := m.Annotations[key]; ok {
			return fmt.Errorf("annotation %s is present: %s", key, v)
		}
		return nil
	})
	sc.Step(`^the manifest annotation "([^"]*)" contains "([^"]*)"$`, func(key, s string) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		if v, ok := m.Annotations[key]; !ok || !strings.Contains(v, s) {
			return fmt.Errorf("annotation %s = %q does not contain %q", key, m.Annotations[key], s)
		}
		return nil
	})
	sc.Step(`^the manifest annotation "([^"]*)" does not contain "([^"]*)"$`, func(key, s string) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		if v, ok := m.Annotations[key]; !ok {
			return fmt.Errorf("no annotation %s", key)
		} else if strings.Contains(v, s) {
			return fmt.Errorf("annotation %s still contains %q: %s", key, s, v)
		}
		return nil
	})
	sc.Step(`^the annotation "(rewritten|unmapped)" is present$`, func(kind string) error {
		_, err := w.entries(kind)
		return err
	})
	parseDoc := func(doc *godog.DocString) ([]imageEntry, error) {
		var want []imageEntry
		if err := json.Unmarshal([]byte(w.expand(doc.Content)), &want); err != nil {
			return nil, fmt.Errorf("doc string is not a JSON list: %w", err)
		}
		return want, nil
	}
	containsAll := func(kind string, doc *godog.DocString, exact bool) error {
		got, err := w.entries(kind)
		if err != nil {
			return err
		}
		want, err := parseDoc(doc)
		if err != nil {
			return err
		}
		if exact && len(got) != len(want) {
			return fmt.Errorf("%s has %d entries, want %d: %+v", kind, len(got), len(want), got)
		}
		for _, e := range want {
			if !slices.ContainsFunc(got, e.matches) {
				return fmt.Errorf("%s has no %+v; it is %+v", kind, e, got)
			}
		}
		return nil
	}
	sc.Step(`^the annotation "(rewritten|unmapped)" contains:$`, func(kind string, doc *godog.DocString) error {
		return containsAll(kind, doc, false)
	})
	sc.Step(`^the annotation "(rewritten|unmapped)" is exactly:$`, func(kind string, doc *godog.DocString) error {
		return containsAll(kind, doc, true)
	})
	// countEntries checks how many entries of kind match; want < 0 means at least one.
	countEntries := func(kind string, want int, desc string, match func(imageEntry) bool) error {
		got, err := w.entries(kind)
		if err != nil {
			return err
		}
		c := 0
		for _, e := range got {
			if match(e) {
				c++
			}
		}
		if (want < 0 && c == 0) || (want >= 0 && c != want) {
			return fmt.Errorf("%s has %d entries %s: %+v", kind, c, desc, got)
		}
		return nil
	}
	sc.Step(`^the annotation "unmapped" contains (\d+) entries with reason "([^"]*)"$`, func(n int, reason string) error {
		return countEntries("unmapped", n, fmt.Sprintf("with reason %s, want %d", reason, n), func(e imageEntry) bool { return e.Reason == reason })
	})
	sc.Step(`^the annotation "(rewritten|unmapped)" contains (\d+) entries$`, func(kind string, n int) error {
		return countEntries(kind, n, fmt.Sprintf("in total, want %d", n), func(imageEntry) bool { return true })
	})
	sc.Step(`^the annotation "unmapped" contains an entry from "([^"]*)" with reason "([^"]*)"$`, func(from, reason string) error {
		return countEntries("unmapped", -1, "from "+from+" with reason "+reason, func(e imageEntry) bool { return e.From == from && e.Reason == reason })
	})
	sc.Step(`^the annotation "unmapped" contains an entry from a path ending in "([^"]*)" with reason "([^"]*)"$`, func(suffix, reason string) error {
		return countEntries("unmapped", -1, "from *"+suffix+" with reason "+reason, func(e imageEntry) bool { return strings.HasSuffix(e.From, suffix) && e.Reason == reason })
	})
	sc.Step(`^the annotation "unmapped" contains an entry with reason "([^"]*)"$`, func(reason string) error {
		return countEntries("unmapped", -1, "with reason "+reason, func(e imageEntry) bool { return e.Reason == reason })
	})
	sc.Step(`^the annotation "rewritten" contains exactly one entry from "([^"]*)"$`, func(from string) error {
		return countEntries("rewritten", 1, "from "+from+", want 1", func(e imageEntry) bool { return e.From == from })
	})
	sc.Step(`^the annotation "rewritten" contains an entry to "([^"]*)"$`, func(to string) error {
		return countEntries("rewritten", -1, "to "+to, func(e imageEntry) bool { return e.To == to })
	})
	sc.Step(`^the annotation "rewritten" has no entry from "([^"]*)"$`, func(from string) error {
		return countEntries("rewritten", 0, "from "+from+", want none", func(e imageEntry) bool { return e.From == from })
	})
	sc.Step(`^neither annotation mentions "([^"]*)"$`, func(s string) error {
		m, err := w.okManifest()
		if err != nil {
			return err
		}
		for _, k := range []string{annRewritten, annUnmapped} {
			if strings.Contains(m.Annotations[k], s) {
				return fmt.Errorf("%s mentions %s: %s", k, s, m.Annotations[k])
			}
		}
		return nil
	})
	sc.Step(`^every "to" equals its "from" with the mapped registry host replaced by the target$`, func() error {
		got, err := w.entries("rewritten")
		if err != nil {
			return err
		}
		mapping, err := w.expectedMapping()
		if err != nil {
			return err
		}
		for _, e := range got {
			host, rest := splitRegistry(e.From)
			target, ok := mapping[host]
			if !ok {
				return fmt.Errorf("%s was rewritten but %s has no mapping", e.From, host)
			}
			want := target + "/" + rest
			if host == "docker.io" && !strings.Contains(strings.SplitN(rest, ":", 2)[0], "/") {
				want = target + "/library/" + rest
			}
			if e.To != want {
				return fmt.Errorf("to %s, want %s (from %s)", e.To, want, e.From)
			}
		}
		return nil
	})
	sc.Step(`^every image helm template renders from a "rewritten" entry equals that entry's "to"$`, func() error {
		got, err := w.entries("rewritten")
		if err != nil {
			return err
		}
		r, err := w.okRender()
		if err != nil {
			return err
		}
		// Repositories are compared, as templates may render a tag differently
		// from its source text (the edge fixture's tag 1.10 renders as 1.1).
		var repos []string
		for _, img := range r.images() {
			repos = append(repos, repositoryOf(img))
		}
		for _, e := range got {
			if slices.Contains(repos, repositoryOf(e.From)) {
				return fmt.Errorf("rendered %s unchanged, want %s", e.From, e.To)
			}
			if !slices.Contains(repos, repositoryOf(e.To)) {
				return fmt.Errorf("%s is not rendered as %s: %v", e.From, e.To, repos)
			}
		}
		return nil
	})
}

// repositoryOf is an image reference without its tag and digest.
func repositoryOf(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

// splitRegistry applies the registry rule of chapter 6: the first path segment
// is the registry when it contains "." or ":" or is localhost.
func splitRegistry(ref string) (host, rest string) {
	first, after, ok := strings.Cut(ref, "/")
	if ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		return first, after
	}
	return "docker.io", ref
}

// expectedMapping rebuilds the mapping the running proxy should use from its
// IMAGE_MIRRORS and, with HARBOR_URL, from the Harbor projects.
func (w *world) expectedMapping() (map[string]string, error) {
	m := map[string]string{}
	if w.proxy == nil {
		return nil, fmt.Errorf("the proxy is not running")
	}
	if w.proxy.env["HARBOR_URL"] != "" {
		projects, err := w.harbor.list("/api/v2.0/projects", w.harbor.adminUser, w.harbor.adminPass)
		if err != nil {
			return nil, err
		}
		regs, err := w.harbor.list("/api/v2.0/registries", w.harbor.adminUser, w.harbor.adminPass)
		if err != nil {
			return nil, err
		}
		for _, p := range projects {
			for _, r := range regs {
				if fmt.Sprint(r["id"]) == fmt.Sprint(p["registry_id"]) {
					host := hostOf(fmt.Sprint(r["url"]))
					switch host {
					case "index.docker.io", "registry-1.docker.io", "hub.docker.com":
						host = "docker.io"
					}
					m[host] = w.harbor.host() + "/" + fmt.Sprint(p["name"])
				}
			}
		}
	}
	for _, kv := range strings.Split(w.proxy.env["IMAGE_MIRRORS"], ",") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m, nil
}

func hostOf(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	h, _, _ := strings.Cut(u, "/")
	return h
}

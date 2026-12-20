package manifest

import (
	"maps"
	"slices"
	"strings"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"helm.sh/helm/v3/pkg/chart"
	"sigs.k8s.io/yaml"
)

// chartLayout is what a rewrite records of one chart directory to find, once
// the whole archive is read, image maps that got an implied docker.io although
// another chart's values give them a registry.
type chartLayout struct {
	name string
	// aliases maps a dependency name of Chart.yaml to its aliases.
	aliases map[string][]string
	values  images.Layout
	// nested are the base names of the charts/*.tgz archives of the chart.
	nested []string
}

func (r *rewriteResult) layout(dir string) *chartLayout {
	l := r.layouts[dir]
	if l == nil {
		l = &chartLayout{}
		r.layouts[dir] = l
	}
	return l
}

// recordChartYAML records the name and dependency aliases of a chart.
func (r *rewriteResult) recordChartYAML(dir string, data []byte) {
	var md chart.Metadata
	if yaml.Unmarshal(data, &md) != nil {
		return
	}
	l := r.layout(dir)
	l.name = md.Name
	for _, d := range md.Dependencies {
		if d != nil && d.Alias != "" {
			if l.aliases == nil {
				l.aliases = map[string][]string{}
			}
			l.aliases[d.Name] = append(l.aliases[d.Name], d.Alias)
		}
	}
}

// subchart is a chart in the charts directory of another, with the keys of
// the parent's values Helm passes to it.
type subchart struct {
	dir, parent string
	keys        []string
	// archive marks a charts/*.tgz subchart, whose values are not read.
	archive bool
}

// subcharts returns the subcharts of every recorded chart directory.
func (r *rewriteResult) subcharts() []subchart {
	var out []subchart
	for _, dir := range slices.Sorted(maps.Keys(r.layouts)) {
		l := r.layouts[dir]
		if parent, base, ok := splitSubchart(dir); ok && r.layouts[parent] != nil {
			name := l.name
			if name == "" {
				name = base
			}
			out = append(out, subchart{dir: dir, parent: parent, keys: r.layouts[parent].keys(name)})
		}
		for _, n := range l.nested {
			out = append(out, subchart{parent: dir, keys: l.keys(archiveChartName(n)), archive: true})
		}
	}
	return out
}

// keys returns the values keys of the dependency name: the name and its
// aliases. Both are kept because an alias need not replace the name.
func (l *chartLayout) keys(name string) []string {
	return append([]string{name}, l.aliases[name]...)
}

// splitSubchart splits a subchart directory such as demo/charts/postgresql
// into its parent directory and base name.
func splitSubchart(dir string) (parent, base string, ok bool) {
	i := strings.LastIndex(dir, "/charts/")
	if i < 0 || strings.Contains(dir[i+len("/charts/"):], "/") {
		return "", "", false
	}
	return dir[:i], dir[i+len("/charts/"):], true
}

// archiveChartName returns the chart name of an archive named
// <name>-<version>.tgz: the part before the first "-" followed by a digit.
func archiveChartName(file string) string {
	base := strings.TrimSuffix(file, ".tgz")
	for i := 0; i+1 < len(base); i++ {
		if base[i] == '-' && base[i+1] >= '0' && base[i+1] <= '9' {
			return base[:i]
		}
	}
	return base
}

// composedRegistries returns the images.ComposedKey of every image map that
// got an implied docker.io while another chart of the archive supplies its
// registry: a subchart's map with a registry key under the same values path
// (airflow overrides the repository of bitnami postgresql, whose templates
// prepend image.registry), a parent's override with a registry key, a
// chart-wide registry of the subchart or a global one of a parent, or a
// subchart archive whose values are not read.
func (r *rewriteResult) composedRegistries() map[string]bool {
	subs := r.subcharts()
	out := map[string]bool{}
	for _, f := range r.values {
		if !f.Implied {
			continue
		}
		for _, p := range f.Paths {
			if p != "" && (r.registryBelow(subs, f.Dir, p) || r.registryAbove(subs, f.Dir, p)) {
				out[images.ComposedKey(f.Dir, p)] = true
			}
		}
	}
	return out
}

func (r *rewriteResult) registryBelow(subs []subchart, dir, p string) bool {
	for _, s := range subs {
		if s.parent != dir {
			continue
		}
		for _, k := range s.keys {
			rest, ok := strings.CutPrefix(p, k+".")
			if !ok {
				continue
			}
			if s.archive {
				return true
			}
			v := r.layouts[s.dir].values
			if v.ChartRegistry || slices.Contains(v.Registries, rest) || r.registryBelow(subs, s.dir, rest) {
				return true
			}
		}
	}
	return false
}

func (r *rewriteResult) registryAbove(subs []subchart, dir, p string) bool {
	for _, s := range subs {
		if s.dir != dir || s.archive {
			continue
		}
		for _, k := range s.keys {
			pp := k + "." + p
			v := r.layouts[s.parent].values
			if v.GlobalRegistry || slices.Contains(v.Registries, pp) || r.registryAbove(subs, s.parent, pp) {
				return true
			}
		}
	}
	return false
}

// composedError ends a preparation whose values, written before the charts
// that follow them in the archive were read, gave image maps an implied
// docker.io that those charts compose with a registry of their own. The
// chart is prepared again with keys as images.Options.Composed.
type composedError struct{ keys map[string]bool }

func (e composedError) Error() string {
	return "image maps get their registry from another chart: " + strings.Join(slices.Sorted(maps.Keys(e.keys)), ", ")
}

// annotationWorkBudget bounds the bytes searched by the images annotation
// check of one chart; real charts need well under 1%.
const annotationWorkBudget = 256 << 20

// annotationCheck is the images annotation of chart directory dir as
// published and as rewritten.
type annotationCheck struct{ dir, before, after string }

// valuesOf returns the values findings that decide what chart directory dir
// renders: its own, and those of its parents under the keys Helm passes to
// it, which override its values, and under global.
func (r *rewriteResult) valuesOf(dir string) []images.Finding {
	prefixes := map[string][]string{dir: {""}}
	for d := dir; ; {
		parent, base, ok := splitSubchart(d)
		if !ok || r.layouts[parent] == nil {
			break
		}
		name := base
		if l := r.layouts[d]; l != nil && l.name != "" {
			name = l.name
		}
		for _, k := range r.layouts[parent].keys(name) {
			for _, p := range prefixes[d] {
				prefixes[parent] = append(prefixes[parent], k+"."+p)
			}
		}
		// Helm passes a parent's global values to every subchart.
		prefixes[parent] = append(prefixes[parent], "global.")
		d = parent
	}
	var out []images.Finding
	for _, f := range r.values {
		ps, ok := prefixes[f.Dir]
		if !ok {
			continue
		}
		if f.Dir == dir || slices.ContainsFunc(f.Paths, func(p string) bool {
			return slices.ContainsFunc(ps, func(pre string) bool { return strings.HasPrefix(p+".", pre) })
		}) {
			out = append(out, f)
		}
	}
	return out
}

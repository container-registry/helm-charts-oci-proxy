package manifest

import (
	"context"
	"fmt"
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

// subchart is a chart in the charts directory of another, with the name of
// the dependency the parent's values pass keys to.
type subchart struct {
	dir, parent, name string
	// archive marks a charts/*.tgz subchart, whose values are not read.
	archive bool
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
// subchart archive whose values are not read. It also returns every map
// rewritten by a prefix rule that a parent overrides only in part, see
// images.Finding.Coupled.
func (r *rewriteResult) composedRegistries(ctx context.Context) (map[string]bool, error) {
	c, err := r.composedIndex(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, f := range r.values {
		if f.Coupled && f.Reason == "" {
			for _, p := range f.Paths {
				found, err := c.overridden(f.Dir, p, f.Split)
				if err != nil {
					return nil, err
				}
				if found {
					out[images.ComposedKey(f.Dir, p)] = true
				}
			}
		}
		if !f.Implied {
			continue
		}
		for _, p := range f.Paths {
			if p == "" {
				continue
			}
			found, err := c.below(f.Dir, p)
			if err == nil && !found {
				found, err = c.above(f.Dir, p)
			}
			if err != nil {
				return nil, err
			}
			if found {
				out[images.ComposedKey(f.Dir, p)] = true
			}
		}
	}
	return out, nil
}

// composedIndex holds the subcharts and registry key paths of an archive
// indexed for composedRegistries. Its size is linear in the archive: keys are
// resolved to dependency names through the aliases of each Chart.yaml, never
// stored per subchart, since subcharts sharing a name share their aliases.
type composedIndex struct {
	r *rewriteResult
	w *annotationWork
	// children maps a chart directory and a dependency name to its
	// subcharts of that name.
	children map[string]map[string][]subchart
	// named maps a chart directory and an alias to the dependency names
	// that have it.
	named map[string]map[string][]string
	// parent is the subchart entry of a chart directory that is not an
	// archive.
	parent     map[string]subchart
	registries map[string]map[string]bool
	// references are the key paths of the image references of a chart.
	references map[string]map[string]bool
}

func (r *rewriteResult) composedIndex(ctx context.Context) (composedIndex, error) {
	c := composedIndex{
		r:          r,
		w:          &annotationWork{ctx: ctx, what: "finding registries of other charts"},
		children:   map[string]map[string][]subchart{},
		named:      map[string]map[string][]string{},
		parent:     map[string]subchart{},
		registries: map[string]map[string]bool{},
		references: map[string]map[string]bool{},
	}
	for _, f := range r.values {
		set := c.references[f.Dir]
		if set == nil {
			set = map[string]bool{}
			c.references[f.Dir] = set
		}
		for _, p := range f.Paths {
			set[p] = true
		}
	}
	add := func(s subchart) {
		byName := c.children[s.parent]
		if byName == nil {
			byName = map[string][]subchart{}
			c.children[s.parent] = byName
		}
		byName[s.name] = append(byName[s.name], s)
		if !s.archive {
			c.parent[s.dir] = s
		}
	}
	for dir, l := range r.layouts {
		for name, aliases := range l.aliases {
			for _, a := range aliases {
				if c.named[dir] == nil {
					c.named[dir] = map[string][]string{}
				}
				c.named[dir][a] = append(c.named[dir][a], name)
			}
		}
		if parent, base, ok := splitSubchart(dir); ok && r.layouts[parent] != nil {
			name := l.name
			if name == "" {
				name = base
			}
			add(subchart{dir: dir, parent: parent, name: name})
		}
		for _, n := range l.nested {
			add(subchart{parent: dir, name: archiveChartName(n), archive: true})
		}
		set := make(map[string]bool, len(l.values.Registries))
		for _, p := range l.values.Registries {
			set[p] = true
		}
		c.registries[dir] = set
	}
	return c, ctx.Err()
}

// below reports whether a subchart of dir gives the image map at values
// path p of dir a registry.
func (c composedIndex) below(dir, p string) (bool, error) {
	byName := c.children[dir]
	if byName == nil {
		return false, nil
	}
	// A key is a prefix of p ending before a dot; looking up each such
	// prefix keeps this independent of the number of subcharts.
	for i := 0; i < len(p); i++ {
		if p[i] != '.' {
			continue
		}
		k, rest := p[:i], p[i+1:]
		for _, name := range append([]string{k}, c.named[dir][k]...) {
			if err := c.w.spend(annotationStepCost + int64(i)); err != nil {
				return false, err
			}
			for _, s := range byName[name] {
				if s.archive {
					return true, nil
				}
				if err := c.w.spend(annotationStepCost); err != nil {
					return false, err
				}
				if c.r.layouts[s.dir].values.ChartRegistry || c.registries[s.dir][rest] {
					return true, nil
				}
				if found, err := c.below(s.dir, rest); found || err != nil {
					return found, err
				}
			}
		}
	}
	return false, nil
}

// above reports whether a parent of dir gives the image map at values path p
// of dir a registry.
func (c composedIndex) above(dir, p string) (bool, error) {
	s, ok := c.parent[dir]
	if !ok {
		return false, nil
	}
	pl := c.r.layouts[s.parent]
	if pl.values.GlobalRegistry {
		return true, nil
	}
	for _, k := range append([]string{s.name}, pl.aliases[s.name]...) {
		pp := k + "." + p
		// Aliases multiply the paths at every level.
		if err := c.w.spend(annotationStepCost + int64(len(pp))); err != nil {
			return false, err
		}
		if c.registries[s.parent][pp] {
			return true, nil
		}
		if found, err := c.above(s.parent, pp); found || err != nil {
			return found, err
		}
	}
	return false, nil
}

// overridden reports whether a parent of dir gives the image map at values
// path p of dir another registry or another repository but not both, or for a
// split map a global registry the templates may prepend instead.
func (c composedIndex) overridden(dir, p string, split bool) (bool, error) {
	s, ok := c.parent[dir]
	if !ok {
		return false, nil
	}
	pl := c.r.layouts[s.parent]
	if split && pl.values.GlobalRegistry {
		return true, nil
	}
	for _, k := range append([]string{s.name}, pl.aliases[s.name]...) {
		pp := k
		if p != "" {
			pp += "." + p
		}
		if err := c.w.spend(annotationStepCost + int64(len(pp))); err != nil {
			return false, err
		}
		if c.registries[s.parent][pp] != c.references[s.parent][pp] {
			return true, nil
		}
		if found, err := c.overridden(s.parent, pp, split); found || err != nil {
			return found, err
		}
	}
	return false, nil
}

// composedError ends a preparation whose values, written before the charts
// that follow them in the archive were read, gave image maps an implied
// docker.io that those charts compose with a registry of their own, or
// applied a prefix rule to one they override in part. The
// chart is prepared again with keys as images.Options.Composed.
type composedError struct{ keys map[string]bool }

func (e composedError) Error() string {
	return "image maps get their registry from another chart: " + strings.Join(slices.Sorted(maps.Keys(e.keys)), ", ")
}

// annotationWorkBudget bounds the work of the images annotation check of one
// chart, in bytes searched; real charts need well under 1%.
const annotationWorkBudget = 256 << 20

// annotationStepCost is what selecting the values of an annotation costs per
// finding or key prefix it looks at, in bytes searched: about the same time.
const annotationStepCost = 32

// annotationWork counts the work of the images annotation check.
type annotationWork struct {
	ctx context.Context
	// what names the check in the error that ends it.
	what string
	// int64: the products charged for untrusted charts overflow a 32-bit int.
	n int64
}

func (w *annotationWork) spend(n int64) error {
	before := w.n
	w.n += n
	if w.n > annotationWorkBudget {
		return fmt.Errorf("%s exceeds its work budget of %d bytes", w.what, annotationWorkBudget)
	}
	if w.n>>16 != before>>16 {
		return w.ctx.Err()
	}
	return nil
}

// annotationCheck is the images annotation of chart directory dir as
// published and as rewritten.
type annotationCheck struct{ dir, before, after string }

// valuesIndex holds the indexes of the values findings by chart directory,
// and by chart directory and the first key of each of their paths.
type valuesIndex struct {
	byDir   map[string][]int
	byFirst map[string]map[string][]int
	// picked marks the findings valuesOf selected in its call number pass.
	picked []int
	pass   int
}

func (r *rewriteResult) valuesIndex() valuesIndex {
	ix := valuesIndex{byDir: map[string][]int{}, byFirst: map[string]map[string][]int{}, picked: make([]int, len(r.values))}
	for i, f := range r.values {
		ix.byDir[f.Dir] = append(ix.byDir[f.Dir], i)
		first := ix.byFirst[f.Dir]
		if first == nil {
			first = map[string][]int{}
			ix.byFirst[f.Dir] = first
		}
		var seen []string
		for _, p := range f.Paths {
			k, _, _ := strings.Cut(p, ".")
			if !slices.Contains(seen, k) {
				seen = append(seen, k)
				first[k] = append(first[k], i)
			}
		}
	}
	return ix
}

func totalLen(ss []string) int64 {
	var n int64
	for _, s := range ss {
		n += int64(len(s))
	}
	return n
}

// valuesOf returns the values findings that decide what chart directory dir
// renders: its own, and those of its parents under the keys Helm passes to
// it, which override its values, and under global.
func (r *rewriteResult) valuesOf(ix *valuesIndex, dir string, w *annotationWork) ([]images.Finding, error) {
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
		keys := r.layouts[parent].keys(name)
		// Aliases multiply the prefixes at every level. Charged before they
		// are built, with their length, since all of them are held at once.
		nk, np := int64(len(keys)), int64(len(prefixes[d]))
		if err := w.spend(annotationStepCost*(nk*np+1) + np*totalLen(keys) + nk*totalLen(prefixes[d])); err != nil {
			return nil, err
		}
		for _, k := range keys {
			for _, p := range prefixes[d] {
				prefixes[parent] = append(prefixes[parent], k+"."+p)
			}
		}
		// Helm passes a parent's global values to every subchart.
		prefixes[parent] = append(prefixes[parent], "global.")
		d = parent
	}
	ix.pass++
	idx := slices.Clone(ix.byDir[dir])
	for _, i := range idx {
		ix.picked[i] = ix.pass
	}
	if err := w.spend(annotationStepCost * int64(len(idx))); err != nil {
		return nil, err
	}
	for d, ps := range prefixes {
		if d == dir {
			continue
		}
		for _, pre := range ps {
			k, _, _ := strings.Cut(pre, ".")
			for _, i := range ix.byFirst[d][k] {
				if err := w.spend(annotationStepCost); err != nil {
					return nil, err
				}
				if ix.picked[i] != ix.pass && slices.ContainsFunc(r.values[i].Paths, func(p string) bool {
					return strings.HasPrefix(p, pre) || p == pre[:len(pre)-1]
				}) {
					ix.picked[i] = ix.pass
					idx = append(idx, i)
				}
			}
		}
	}
	slices.Sort(idx)
	out := make([]images.Finding, len(idx))
	for j, i := range idx {
		out[j] = r.values[i]
	}
	return out, nil
}

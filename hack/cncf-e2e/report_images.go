package main

import (
	"fmt"
	"sort"
	"strings"
)

// ImageStats sums the rendered images of the charts that passed the proxy
// check. Images are counted once per chart.
type ImageStats struct {
	Charts       int            `json:"charts"`
	Rendered     int            `json:"rendered"`
	RenderFailed int            `json:"render_failed"`
	RewriteInfo  int            `json:"charts_with_rewrite_info"`
	Images       int            `json:"images"`
	PodSpec      int            `json:"pod_spec_images"`
	ByClass      map[string]int `json:"by_class"`
	// Mirrored counts images whose registry the proxy maps; MirroredRewritten
	// those of them it rewrote.
	Mirrored          int `json:"mirrored_images"`
	MirroredRewritten int `json:"mirrored_rewritten"`
	// RewriteCoverage is MirroredRewritten as a percentage of Mirrored, nil
	// when the run does not know the mirrored registries (-mirrors).
	RewriteCoverage *float64 `json:"rewrite_coverage_percent,omitempty"`
	// DiscoveryCoverage is the percentage of rendered images classified
	// rewritten, unmapped, unmapped-mirrored, doubled-registry or
	// wrong-reference among those and the missed ones, over charts with
	// rewrite info or, with -mirrors, all rendered charts.
	DiscoveryCoverage *float64 `json:"discovery_coverage_percent,omitempty"`
	// MissCauses counts the images of mirrored registries that were not
	// rewritten, by cause.
	MissCauses            map[string]int `json:"miss_causes,omitempty"`
	discFound, discMissed int
	expectRewrite         bool
}

const statsAll = "all"

func imageStats(results []Result) map[string]*ImageStats {
	out := map[string]*ImageStats{}
	get := func(k string) *ImageStats {
		s, ok := out[k]
		if !ok {
			s = &ImageStats{ByClass: map[string]int{}, MissCauses: map[string]int{}}
			out[k] = s
		}
		return s
	}
	for _, res := range results {
		// A chart can render before a later proxy check fails it.
		if res.Images == nil || res.Class != classOK {
			continue
		}
		ci := res.Images
		for _, k := range append([]string{statsAll}, res.Sets...) {
			s := get(k)
			s.Charts++
			if ci.RenderError != "" {
				s.RenderFailed++
				continue
			}
			s.Rendered++
			if ci.RewriteInfo {
				s.RewriteInfo++
			}
			s.expectRewrite = s.expectRewrite || ci.ExpectRewrite
			for _, im := range ci.Images {
				s.Images++
				s.ByClass[im.Class]++
				if im.PodSpec {
					s.PodSpec++
				}
				if im.Mirrored {
					s.Mirrored++
					if im.Class == imgRewritten {
						s.MirroredRewritten++
					}
				}
				if c := im.missCause(); c != "" {
					s.MissCauses[c]++
				}
				if ci.RewriteInfo || ci.ExpectRewrite {
					switch im.Class {
					case imgRewritten, imgUnmapped, imgUnmappedMirrored, imgDoubled, imgWrongReference:
						s.discFound++
					case imgMissed:
						s.discMissed++
					}
				}
			}
		}
	}
	for _, s := range out {
		if n := s.discFound + s.discMissed; n > 0 {
			v := 100 * float64(s.discFound) / float64(n)
			s.DiscoveryCoverage = &v
		}
		if s.expectRewrite && s.Mirrored > 0 {
			v := 100 * float64(s.MirroredRewritten) / float64(s.Mirrored)
			s.RewriteCoverage = &v
		}
	}
	return out
}

func percent(v *float64) string {
	if v == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", *v)
}

func (r *Report) imagesMarkdown(b *strings.Builder) {
	if !r.Images {
		return
	}
	targets := "none (taken from the rewritten annotation when present)"
	if len(r.MirrorTargets) > 0 {
		targets = "`" + strings.Join(r.MirrorTargets, "`, `") + "`"
	}
	fmt.Fprintf(b, "\n## Images\n\nRendered with `helm template` and default values from the chart pulled through the proxy. Mirror targets: %s.\n\n", targets)
	b.WriteString("Rewrite coverage = rendered images of mirrored registries that were rewritten / all rendered images of mirrored registries " +
		"(needs `-mirrors`). Discovery coverage = rendered images classified rewritten, unmapped, unmapped-mirrored, doubled-registry or " +
		"wrong-reference / those plus the missed ones.\n\n")
	b.WriteString("| Set | Charts | Rendered | Render failed | With rewrite info | Images | In pod specs |")
	for _, c := range imageClassOrder {
		fmt.Fprintf(b, " %s |", c)
	}
	b.WriteString(" Mirrored | Mirrored rewritten | Rewrite coverage | Discovery coverage |\n|---|---|---|---|---|---|---|")
	b.WriteString(strings.Repeat("---|", len(imageClassOrder)+4) + "\n")
	keys := append([]string{statsAll}, r.Sets...)
	for _, k := range keys {
		s, ok := r.ImageStats[k]
		if !ok {
			continue
		}
		fmt.Fprintf(b, "| %s | %d | %d | %d | %d | %d | %d |", k, s.Charts, s.Rendered, s.RenderFailed, s.RewriteInfo, s.Images, s.PodSpec)
		for _, c := range imageClassOrder {
			fmt.Fprintf(b, " %d |", s.ByClass[c])
		}
		fmt.Fprintf(b, " %d | %d | %s | %s |\n", s.Mirrored, s.MirroredRewritten, percent(s.RewriteCoverage), percent(s.DiscoveryCoverage))
	}
	if all := r.ImageStats[statsAll]; all != nil && len(all.MissCauses) > 0 {
		causes := make([]string, 0, len(all.MissCauses))
		for c := range all.MissCauses {
			causes = append(causes, c)
		}
		sort.Slice(causes, func(i, j int) bool {
			if all.MissCauses[causes[i]] != all.MissCauses[causes[j]] {
				return all.MissCauses[causes[i]] > all.MissCauses[causes[j]]
			}
			return causes[i] < causes[j]
		})
		b.WriteString("\n### Images of mirrored registries not rewritten, by cause\n\n| Cause | Images |\n|---|---|\n")
		for _, c := range causes {
			fmt.Fprintf(b, "| %s | %d |\n", c, all.MissCauses[c])
		}
	}

	var flagged []string
	for _, res := range r.Results {
		if res.Images == nil {
			continue
		}
		for _, im := range res.Images.Images {
			cause := im.missCause()
			if cause == "" && im.Class != imgMissed {
				continue
			}
			if cause == "" {
				cause = "not discovered, registry not mirrored"
			}
			flagged = append(flagged, fmt.Sprintf("| %s | %s | %s/%s %s | `%s` | %s |", im.Class, cause, strings.TrimSuffix(res.RepoURL, "/"), res.Chart, res.Version, im.Ref, strings.Join(im.Kinds, ", ")))
		}
	}
	if len(flagged) > 0 {
		b.WriteString("\n### Missed, unmapped-mirrored, doubled-registry and wrong-reference images\n\n| Class | Cause | Chart | Image | Kinds |\n|---|---|---|---|---|\n")
		b.WriteString(strings.Join(flagged, "\n") + "\n")
	}

	b.WriteString("\n### Per chart\n\n| Repository | Chart | Version | Sets | Images | Discovered | Mirrored | Mirrored rewritten |")
	for _, c := range imageClassOrder {
		fmt.Fprintf(b, " %s |", c)
	}
	b.WriteString(" Note |\n|---|---|---|---|---|---|---|---|" + strings.Repeat("---|", len(imageClassOrder)+1) + "\n")
	for _, res := range r.Results {
		if res.Images == nil {
			continue
		}
		counts := res.Images.counts()
		mirrored, rewritten := 0, 0
		for _, im := range res.Images.Images {
			if im.Mirrored {
				mirrored++
				if im.Class == imgRewritten {
					rewritten++
				}
			}
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | %d | %d | %d | %d |", res.RepoURL, res.Chart, res.Version, strings.Join(res.Sets, ","),
			len(res.Images.Images), res.Images.Discovered(), mirrored, rewritten)
		for _, c := range imageClassOrder {
			fmt.Fprintf(b, " %d |", counts[c])
		}
		note := res.Images.RenderError
		for _, e := range []string{res.Images.AnnotationError, res.Images.UpstreamError} {
			if e != "" {
				note = strings.TrimPrefix(note+"; "+e, "; ")
			}
		}
		fmt.Fprintf(b, " %s |\n", cell(note))
	}
}

func (r *Report) graduatedMarkdown(b *strings.Builder) {
	for _, d := range r.Discovery {
		if d.Set != setGraduated {
			continue
		}
		var lines []string
		for _, pm := range d.Projects {
			var repos, unverified []string
			for _, rm := range pm.Repositories {
				repos = append(repos, fmt.Sprintf("%s `%s` (%s, %d)", rm.Name, rm.URL, rm.Rule, rm.Packages))
			}
			for _, rm := range pm.Unverified {
				unverified = append(unverified, fmt.Sprintf("%s `%s` (%s)", rm.Name, rm.URL, rm.Rule))
			}
			if len(unverified) > 8 {
				unverified = append(unverified[:8], fmt.Sprintf("%d more in discovery-graduated.json", len(pm.Unverified)-8))
			}
			lines = append(lines, fmt.Sprintf("| %s | %s | %s |", pm.Project, mdEscape(strings.Join(repos, "; ")), mdEscape(strings.Join(unverified, "; "))))
		}
		fmt.Fprintf(b, "\n## CNCF graduated projects\n\n%d projects mapped to Artifact Hub repositories, %d without one.\n\n",
			len(d.Projects)-countUnmatchedListed(d), len(d.Unmatched))
		b.WriteString("| Project | Repositories (rule, packages) | Unverified organization matches, not checked |\n|---|---|---|\n")
		b.WriteString(strings.Join(lines, "\n") + "\n")
		if len(d.Unmatched) > 0 {
			fmt.Fprintf(b, "\nNo Artifact Hub Helm repository matched: %s.\n", strings.Join(d.Unmatched, ", "))
		}
		if len(d.NoPackages) > 0 {
			fmt.Fprintf(b, "\nMatched repositories list no Helm package: %s.\n", strings.Join(d.NoPackages, ", "))
		}
	}
}

// countUnmatchedListed counts projects listed only for their unverified matches.
func countUnmatchedListed(d DiscoverySummary) int {
	n := 0
	for _, pm := range d.Projects {
		if len(pm.Repositories) == 0 {
			n++
		}
	}
	return n
}

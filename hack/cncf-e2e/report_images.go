package main

import (
	"fmt"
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
	// walkFound and walkMissed count the images of charts with rewrite info
	// only, the scope of WalkCoverage.
	walkFound, walkMissed int
	// WalkCoverage is the percentage of rendered images in charts with rewrite
	// info that the proxy's values walk found (rewritten, unmapped or doubled),
	// nil when no chart carried rewrite info.
	WalkCoverage *float64 `json:"walk_coverage_percent,omitempty"`
}

const statsAll = "all"

func imageStats(results []Result) map[string]*ImageStats {
	out := map[string]*ImageStats{}
	get := func(k string) *ImageStats {
		s, ok := out[k]
		if !ok {
			s = &ImageStats{ByClass: map[string]int{}}
			out[k] = s
		}
		return s
	}
	for _, res := range results {
		// A chart can render before a later proxy check fails it.
		if res.Images == nil || res.Class != classOK {
			continue
		}
		for _, k := range append([]string{statsAll}, res.Sets...) {
			s := get(k)
			s.Charts++
			if res.Images.RenderError != "" {
				s.RenderFailed++
				continue
			}
			s.Rendered++
			if res.Images.RewriteInfo {
				s.RewriteInfo++
			}
			for _, im := range res.Images.Images {
				s.Images++
				s.ByClass[im.Class]++
				if im.PodSpec {
					s.PodSpec++
				}
				if res.Images.RewriteInfo {
					switch im.Class {
					case imgRewritten, imgUnmapped, imgDoubled:
						s.walkFound++
					case imgMissed:
						s.walkMissed++
					}
				}
			}
		}
	}
	for _, s := range out {
		if n := s.walkFound + s.walkMissed; n > 0 {
			v := 100 * float64(s.walkFound) / float64(n)
			s.WalkCoverage = &v
		}
	}
	return out
}

func (s *ImageStats) coverage() string {
	if s.WalkCoverage == nil {
		return "n/a (no rewrite info)"
	}
	return fmt.Sprintf("%.1f%%", *s.WalkCoverage)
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
	b.WriteString("| Set | Charts | Rendered | Render failed | With rewrite info | Images | In pod specs |")
	for _, c := range imageClassOrder {
		fmt.Fprintf(b, " %s |", c)
	}
	b.WriteString(" Walk coverage |\n|---|---|---|---|---|---|---|")
	b.WriteString(strings.Repeat("---|", len(imageClassOrder)+1) + "\n")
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
		fmt.Fprintf(b, " %s |\n", s.coverage())
	}

	var flagged []string
	for _, res := range r.Results {
		if res.Images == nil {
			continue
		}
		for _, im := range res.Images.Images {
			if im.Class == imgMissed || im.Class == imgDoubled {
				flagged = append(flagged, fmt.Sprintf("| %s | %s/%s %s | `%s` | %s |", im.Class, strings.TrimSuffix(res.RepoURL, "/"), res.Chart, res.Version, im.Ref, strings.Join(im.Kinds, ", ")))
			}
		}
	}
	if len(flagged) > 0 {
		b.WriteString("\n### Missed and doubled-registry images\n\n| Class | Chart | Image | Kinds |\n|---|---|---|---|\n")
		b.WriteString(strings.Join(flagged, "\n") + "\n")
	}

	b.WriteString("\n### Per chart\n\n| Repository | Chart | Version | Sets | Images |")
	for _, c := range imageClassOrder {
		fmt.Fprintf(b, " %s |", c)
	}
	b.WriteString(" Note |\n|---|---|---|---|---|" + strings.Repeat("---|", len(imageClassOrder)+1) + "\n")
	for _, res := range r.Results {
		if res.Images == nil {
			continue
		}
		counts := res.Images.counts()
		fmt.Fprintf(b, "| %s | %s | %s | %s | %d |", res.RepoURL, res.Chart, res.Version, strings.Join(res.Sets, ","), len(res.Images.Images))
		for _, c := range imageClassOrder {
			fmt.Fprintf(b, " %d |", counts[c])
		}
		note := res.Images.RenderError
		if res.Images.AnnotationError != "" {
			note = strings.TrimPrefix(note+"; "+res.Images.AnnotationError, "; ")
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

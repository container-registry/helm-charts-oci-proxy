package main

import (
	"fmt"
	"strings"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
)

// mirrors are the registries the proxy under test maps, from -mirrors (the
// proxy's IMAGE_MIRRORS), and the targets that count as rewritten.
type mirrors struct {
	targets []string
	// pairs are the source prefix and target of each -mirrors entry.
	pairs [][2]string
	// mapping is nil when the run does not know the sources, which leaves
	// rewrite coverage undefined.
	mapping *images.Mapping
}

// parseMirrors reads -mirrors with the proxy's own IMAGE_MIRRORS parser, so a
// value the proxy refuses is refused here too.
func parseMirrors(s string) (*mirrors, error) {
	mapping, err := images.ParseMirrors(s)
	if err != nil {
		return nil, err
	}
	m := &mirrors{mapping: mapping}
	for _, r := range mapping.Rules() {
		if r.Target != "" {
			m.targets = append(m.targets, r.Target)
			m.pairs = append(m.pairs, [2]string{r.Prefix, r.Target})
		}
	}
	return m, nil
}

// parseTarget reads a -mirror-target value with the proxy's target rule.
func parseTarget(v string) (string, error) {
	v = strings.TrimSuffix(strings.TrimSpace(v), "/")
	if !images.ValidTarget(v) {
		return "", fmt.Errorf("want host[:port][/path] whose host has a dot or a port or is localhost, got %q", v)
	}
	return v, nil
}

// mirrored reports whether a rendered reference is mapped.
func (m *mirrors) mirrored(ref string) bool {
	if m == nil {
		return false
	}
	repo, _, _ := images.SplitReference(normalizeRef(ref))
	host, path, _ := strings.Cut(repo, "/")
	target, _, _ := m.mapping.Find(host, path)
	return target != ""
}

// originals returns the upstream references a rewritten one can stand for,
// normalized: one per -mirrors target that starts it. Targets may overlap, so
// a reference can have more than one.
func (m *mirrors) originals(ref string) []string {
	var out []string
	for _, p := range m.pairs {
		if !hasPathPrefix(ref, p[1]) {
			continue
		}
		from := normalizeRef(p[0] + strings.TrimPrefix(ref, p[1]))
		// A longer rule, or an exclusion, may cover this source instead.
		repo, _, _ := images.SplitReference(from)
		host, path, _ := strings.Cut(repo, "/")
		if target, _, _ := m.mapping.Find(host, path); target == p[1] {
			out = append(out, from)
		}
	}
	return out
}

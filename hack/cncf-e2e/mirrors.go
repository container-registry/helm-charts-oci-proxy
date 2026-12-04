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
	// pairs are the source host and target of each -mirrors entry.
	pairs [][2]string
	// sources are canonical registry hosts; empty when the run does not know
	// them, which leaves rewrite coverage undefined.
	sources map[string]bool
}

// parseMirrors reads -mirrors with the proxy's own IMAGE_MIRRORS parser, so a
// value the proxy refuses is refused here too.
func parseMirrors(s string) (*mirrors, error) {
	mapping, err := images.ParseMirrors(s)
	if err != nil {
		return nil, err
	}
	m := &mirrors{sources: map[string]bool{}}
	for _, host := range mapping.Hosts() {
		target, _ := mapping.Lookup(host)
		m.sources[host] = true
		m.targets = append(m.targets, target)
		m.pairs = append(m.pairs, [2]string{host, target})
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

// mirrored reports whether the registry of a rendered reference is mapped.
func (m *mirrors) mirrored(ref string) bool {
	if m == nil {
		return false
	}
	host, _, _ := strings.Cut(normalizeRef(ref), "/")
	return m.sources[images.CanonicalHost(host)]
}

// originals returns the upstream references a rewritten one can stand for,
// normalized: one per -mirrors target that starts it. Targets may overlap, so
// a reference can have more than one.
func (m *mirrors) originals(ref string) []string {
	var out []string
	for _, p := range m.pairs {
		if hasPathPrefix(ref, p[1]) {
			out = append(out, normalizeRef(p[0]+strings.TrimPrefix(ref, p[1])))
		}
	}
	return out
}

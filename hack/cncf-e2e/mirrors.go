package main

import (
	"fmt"
	"strings"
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

func canonicalHost(h string) string {
	switch h = strings.ToLower(h); h {
	case "index.docker.io", "registry-1.docker.io", "hub.docker.com":
		return "docker.io"
	}
	return h
}

// parseMirrors reads IMAGE_MIRRORS syntax: comma-separated <host>=<target>.
func parseMirrors(s string) (*mirrors, error) {
	m := &mirrors{sources: map[string]bool{}}
	for _, e := range strings.Split(s, ",") {
		if e = strings.TrimSpace(e); e == "" {
			continue
		}
		host, target, ok := strings.Cut(e, "=")
		host, target = canonicalHost(strings.TrimSpace(host)), strings.TrimSuffix(strings.TrimSpace(target), "/")
		if !ok || host == "" || target == "" || strings.Contains(target, "://") {
			return nil, fmt.Errorf("mirror %q: want <registry host>=<host[:port][/path]>", e)
		}
		if m.sources[host] {
			return nil, fmt.Errorf("mirror %q: %s is mapped twice", e, host)
		}
		m.sources[host] = true
		m.targets = append(m.targets, target)
		m.pairs = append(m.pairs, [2]string{host, target})
	}
	return m, nil
}

// mirrored reports whether the registry of a rendered reference is mapped.
func (m *mirrors) mirrored(ref string) bool {
	if m == nil {
		return false
	}
	host, _, _ := strings.Cut(normalizeRef(ref), "/")
	return m.sources[canonicalHost(host)]
}

// original returns the upstream reference a rewritten one stands for,
// normalized, and false when it starts with no -mirrors target.
func (m *mirrors) original(ref string) (string, bool) {
	for _, p := range m.pairs {
		if hasPathPrefix(ref, p[1]) {
			return normalizeRef(p[0] + strings.TrimPrefix(ref, p[1])), true
		}
	}
	return "", false
}

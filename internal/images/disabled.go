package images

import (
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// components sets Component of every finding of the file. A finding is
// disabled when every place its map or string is used at is below, or is, a
// map with enabled: false.
func (s *scanner) components() {
	off := map[*yaml.Node]bool{}
	for i, n := range s.nodes {
		s.findings[i].Component = ComponentEnabled
		if s.disabled(n, off) {
			s.findings[i].Component = ComponentDisabled
		}
	}
}

// disabled reports whether n is only used in switched-off components. In
// doubt it says no: the image is then pre-warmed.
func (s *scanner) disabled(n *yaml.Node, off map[*yaml.Node]bool) bool {
	if d, seen := off[n]; seen {
		return d
	}
	off[n] = false
	ps := s.parents[n]
	it, inSequence := s.items[n]
	// A map merged with "<<" may be enabled by the one that merges it.
	merged := func(p parentKey) bool { return p.key == "<<" }
	if s.repeated[n] || slices.ContainsFunc(ps, merged) || inSequence && slices.ContainsFunc(s.parents[it.sequence], merged) {
		return false
	}
	d := s.switchedOff(n)
	if !d && len(ps) < maxPaths && (len(ps) > 0 || inSequence) {
		d = !inSequence || s.disabled(it.sequence, off)
		for _, p := range ps {
			d = d && p.mapping != nil && s.disabled(p.mapping, off)
		}
	}
	off[n] = d
	return d
}

// switchedOff reports whether n is a map with enabled: false. A quoted false
// is a string, which templates take as true.
func (s *scanner) switchedOff(n *yaml.Node) bool {
	if n.Kind != yaml.MappingNode {
		return false
	}
	v := s.fields[n]["enabled"]
	return v != nil && v.Kind == yaml.ScalarNode && v.ShortTag() == "!!bool" && strings.EqualFold(v.Value, "false")
}

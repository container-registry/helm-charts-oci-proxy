package images

import (
	"strings"

	"go.yaml.in/yaml/v3"
)

const library = "library/"

// splitReference is an image reference in values: the scalar that names the
// repository and, in a map with a registry key, the one in front of it.
type splitReference struct {
	// registry is nil when name holds the whole reference.
	registry, name *yaml.Node
	// host is the registry host as written, empty when docker.io is implied;
	// it starts registry, or name without one.
	host string
	// path is the repository path as written, across both scalars.
	path string
	// library marks an official Docker Hub image, whose path lacks library/.
	library bool
}

func (r splitReference) fullPath() string {
	if r.library {
		return library + r.path
	}
	return r.path
}

// registryPath returns the part of the path the registry scalar holds.
func (r splitReference) registryPath() string {
	if r.host == "" {
		return r.registry.Value
	}
	return strings.TrimPrefix(r.registry.Value[len(r.host):], "/")
}

// written returns how much of the path as written prefix covers.
func (r splitReference) written(prefix string) int {
	if r.library {
		return max(0, len(prefix)-len(library))
	}
	return len(prefix)
}

// replaced returns the length of the start of the reference as written that
// is replaced for a rule with prefix.
func (r splitReference) replaced(prefix string) int {
	n := r.written(prefix)
	if n > 0 && r.host != "" {
		n++
	}
	return len(r.host) + n
}

// edits returns the edits that replace host and prefix by target, and false
// when no repository would be left.
//
// A prefix that reaches into the repository scalar is replaced in both: as
// many trailing segments of target as it covers there go into the
// repository, the rest into the registry. docker.io/bitnami to
// harbor.example.com/hub/bitnamilegacy then leaves the registry key at
// harbor.example.com/hub, what the docker.io rule makes of it too.
func (r splitReference) edits(target, prefix string) ([]edit, bool) {
	n := r.written(prefix)
	if n == len(r.path) && !strings.Contains(target, "/") {
		return nil, false
	}
	if r.registry == nil {
		repl := target
		if prefix == "" && r.library {
			repl += "/" + strings.TrimSuffix(library, "/")
		}
		k := r.replaced(prefix)
		if k == 0 {
			repl += "/"
		}
		return []edit{{node: r.name, k: k, repl: repl}}, true
	}
	inRegistry := r.registryPath()
	if len(prefix) <= len(inRegistry) {
		repl, k := target, r.replaced(prefix)
		if k == 0 {
			repl += "/"
		}
		out := []edit{{node: r.registry, k: k, repl: repl}}
		if r.library && prefix == "" {
			out = append(out, edit{node: r.name, repl: library})
		}
		return out, true
	}
	covered := prefix
	if inRegistry != "" {
		covered = prefix[len(inRegistry)+1:]
		n -= len(inRegistry) + 1
	}
	head := ""
	for range strings.Count(covered, "/") + 1 {
		i := strings.LastIndexByte(target, '/')
		if i < 0 {
			break
		}
		target, head = target[:i], strings.TrimSuffix(target[i+1:]+"/"+head, "/")
	}
	out := []edit{{node: r.registry, k: len(r.registry.Value), repl: target}}
	switch {
	case n == 0 && head == "":
		return out, true
	case n == 0:
		head += "/"
	case head == "":
		n++ // the "/" after the replaced prefix
	}
	return append(out, edit{node: r.name, k: n, repl: head}), true
}

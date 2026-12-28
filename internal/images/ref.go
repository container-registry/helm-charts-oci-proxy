// Package images discovers the container image references of a Helm chart and
// rewrites their registry, in place, to a pull-through cache.
package images

import (
	"fmt"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"go.yaml.in/yaml/v3"
	sigsyaml "sigs.k8s.io/yaml"
)

// DockerHub is the canonical key of Docker Hub in a mapping.
const DockerHub = "docker.io"

// CanonicalHost lowercases a registry host, drops the trailing dots of a
// fully qualified name, also before a port, and folds the names Docker Hub is
// known by into docker.io. hub.docker.com is the URL a Harbor docker-hub
// endpoint carries.
func CanonicalHost(host string) string {
	h := strings.ToLower(host)
	if name, port, ok := strings.Cut(h, ":"); ok {
		h = strings.TrimRight(name, ".") + ":" + port
	} else {
		h = strings.TrimRight(h, ".")
	}
	switch h {
	case "index.docker.io", "registry-1.docker.io", "hub.docker.com":
		return DockerHub
	}
	return h
}

// splitHost splits a reference into the registry host and the rest when its
// first path segment is a registry: it contains "." or ":" or is localhost,
// the rule of go-containerregistry and the Docker CLI.
func splitHost(ref string) (host, rest string, ok bool) {
	first, after, found := strings.Cut(ref, "/")
	if found && isHost(first) {
		return first, after, true
	}
	return "", ref, false
}

func isHost(first string) bool {
	return strings.ContainsAny(first, ".:") || first == "localhost"
}

// SplitReference splits "repo[:tag][@digest]" into its parts. A ":" before the
// last "/" belongs to a registry port, not a tag.
func SplitReference(s string) (repo, tag, digest string) {
	repo, digest, _ = strings.Cut(s, "@")
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo, tag = repo[:i], repo[i+1:]
	}
	return repo, tag, digest
}

// validRepository reports whether repo, with or without a registry, is an
// image repository name.
func validRepository(repo string) bool {
	_, err := name.NewRepository(repo)
	return err == nil
}

// helmTag returns the text Helm renders for a tag value, and false for a
// value that renders no tag with tag | default .Chart.AppVersion: null, false,
// a numeric zero or no scalar. Helm reads values with sigs.k8s.io/yaml, a YAML 1.1 parser
// that turns every number into a float64 and yes into true, and a template
// prints it with %v: 1.20 renders as 1.2, 1000000 as 1e+06 and 012 as 10.
func helmTag(n *yaml.Node) (string, bool) {
	if n == nil || n.Kind != yaml.ScalarNode {
		return "", false
	}
	if n.Style != 0 && (n.Style != yaml.TaggedStyle || n.ShortTag() == "!!str") {
		return n.Value, true
	}
	var v any
	if sigsyaml.Unmarshal([]byte(n.Value), &v) != nil {
		return n.Value, true
	}
	switch v := v.(type) {
	case nil:
		return "", false
	case bool:
		if !v {
			return "", false
		}
		return "true", true
	case string:
		return v, true
	case float64:
		// sprig's default treats a numeric zero as empty.
		if v == 0 {
			return "", false
		}
		return fmt.Sprint(v), true
	default:
		return fmt.Sprint(v), true
	}
}

// singleSegment reports whether a Docker Hub repository path has no
// namespace, so that it needs "library/" in front of it.
func singleSegment(path string) bool {
	return path != "" && !strings.Contains(path, "/")
}

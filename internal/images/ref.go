// Package images discovers the container image references of a Helm chart and
// rewrites their registry, in place, to a pull-through cache.
package images

import (
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
)

// DockerHub is the canonical key of Docker Hub in a mapping.
const DockerHub = "docker.io"

// CanonicalHost lowercases a registry host and folds the names Docker Hub is
// known by into docker.io. hub.docker.com is the URL a Harbor docker-hub
// endpoint carries.
func CanonicalHost(host string) string {
	h := strings.ToLower(host)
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
	if found && (strings.ContainsAny(first, ".:") || first == "localhost") {
		return first, after, true
	}
	return "", ref, false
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

// singleSegment reports whether a Docker Hub repository path has no
// namespace, so that it needs "library/" in front of it.
func singleSegment(path string) bool {
	return path != "" && !strings.Contains(path, "/")
}

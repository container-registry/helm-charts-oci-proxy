package images

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Mapping is an immutable table from upstream repository prefixes to targets,
// host[:port][/path] prefixes that replace them. A prefix is a canonical
// registry host, or one with a repository path below it. A nil Mapping maps
// nothing.
type Mapping struct {
	m map[string]string
	// depth is the most path segments a prefix has.
	depth int
}

// excluded is the target of a prefix whose images are not rewritten.
const excluded = "-"

// NewMapping builds a mapping of registry hosts; keys are canonicalized.
func NewMapping(m map[string]string) *Mapping {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[CanonicalHost(k)] = v
	}
	return newMapping(out)
}

func newMapping(m map[string]string) *Mapping {
	out := &Mapping{m: m}
	for k := range m {
		out.depth = max(out.depth, strings.Count(k, "/"))
	}
	return out
}

// Lookup returns the target of a registry host as a whole.
func (s *Mapping) Lookup(host string) (string, bool) {
	if s == nil {
		return "", false
	}
	t, ok := s.m[CanonicalHost(host)]
	return t, ok && t != excluded
}

// Find returns the target of the longest prefix of repository path on host,
// matching whole path segments, and the path of that prefix, empty for the
// host itself. The target is empty for an excluded prefix. A Docker Hub
// official image has the path library/<name>.
func (s *Mapping) Find(host, path string) (target, prefix string, ok bool) {
	if s == nil {
		return "", "", false
	}
	host = CanonicalHost(host)
	target, ok = s.m[host]
	end := 0
	for range s.depth {
		if end >= len(path) {
			break
		}
		if i := strings.IndexByte(path[end:], '/'); i >= 0 {
			end += i
		} else {
			end = len(path)
		}
		if t, found := s.m[host+"/"+path[:end]]; found {
			target, prefix, ok = t, path[:end], true
		}
		end++
	}
	if target == excluded {
		target = ""
	}
	return target, prefix, ok
}

// below reports whether a prefix longer than path on host exists, so that
// path alone does not decide where a repository below it goes.
func (s *Mapping) below(host, path string) bool {
	if s == nil || s.depth == 0 {
		return false
	}
	p := CanonicalHost(host) + "/"
	if path != "" {
		p += path + "/"
	}
	for k := range s.m {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// Rule is one entry of a mapping; Target is empty for an excluded prefix.
type Rule struct{ Prefix, Target string }

// Rules returns the entries sorted by prefix.
func (s *Mapping) Rules() []Rule {
	if s == nil {
		return nil
	}
	var out []Rule
	for _, k := range slices.Sorted(maps.Keys(s.m)) {
		r := Rule{Prefix: k, Target: s.m[k]}
		if r.Target == excluded {
			r.Target = ""
		}
		out = append(out, r)
	}
	return out
}

func (s *Mapping) Len() int {
	if s == nil {
		return 0
	}
	return len(s.m)
}

// Source yields the mapping in effect for one chart preparation. It never
// fails: a source that cannot be read returns what it last read, or nothing.
type Source interface {
	Mapping(ctx context.Context) *Mapping
}

// Static is a fixed mapping, from IMAGE_MIRRORS.
type Static struct{ M *Mapping }

func (s Static) Mapping(context.Context) *Mapping { return s.M }

// Merged combines sources; for the same prefix the first source that has it
// wins, and among different prefixes the longest, whatever its source.
type Merged []Source

func (ms Merged) Mapping(ctx context.Context) *Mapping {
	out := map[string]string{}
	for i := len(ms) - 1; i >= 0; i-- {
		if s := ms[i].Mapping(ctx); s != nil {
			for k, v := range s.m {
				out[k] = v
			}
		}
	}
	return newMapping(out)
}

var (
	hostLabel   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`)
	pathSegment = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*$`)
)

// ValidHost reports whether s is a bare host[:port]: no scheme, path or
// credentials, and a port within 1..65535.
func ValidHost(s string) bool {
	host, port := s, ""
	if h, p, err := net.SplitHostPort(s); err == nil {
		host, port = h, p
		// Atoi alone accepts an empty port after SplitHostPort and a sign.
		if port == "" || strings.Trim(port, "0123456789") != "" {
			return false
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return false
		}
	} else if strings.Contains(s, ":") {
		return false
	}
	if host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return true
	}
	for _, l := range strings.Split(host, ".") {
		if !hostLabel.MatchString(l) {
			return false
		}
	}
	return true
}

// ValidTarget reports whether s is host[:port][/path], where every path
// segment is a valid repository path component. The host needs a dot or a
// port or is localhost: a reference starting with a single-label host such as
// mirror/cache/app is a Docker Hub repository. A bracketed IPv6 host is
// refused: spliced at the start of a plain YAML scalar, "[" opens a flow
// sequence and the values file no longer parses.
func ValidTarget(s string) bool {
	host, path, _ := strings.Cut(s, "/")
	if strings.HasPrefix(host, "[") || !isHost(host) || !ValidHost(host) {
		return false
	}
	if path == "" {
		return !strings.HasSuffix(s, "/")
	}
	return validPath(path)
}

func validPath(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if !pathSegment.MatchString(seg) {
			return false
		}
	}
	return true
}

// ParseMirrors parses IMAGE_MIRRORS: comma-separated
// <registry host>[/<repository prefix>]=<target>, with the target "-" for a
// prefix that is not rewritten.
// Every invalid entry is reported, not only the first.
func ParseMirrors(s string) (*Mapping, error) {
	m := map[string]string{}
	var errs []error
	for _, entry := range strings.Split(s, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		key, target, ok := strings.Cut(entry, "=")
		host, path, hasPath := strings.Cut(key, "/")
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("IMAGE_MIRRORS entry %q is not <registry host>[/<repository prefix>]=<target>", entry))
			continue
		case !isHost(host) || !ValidHost(host) || hasPath && !validPath(path):
			// A reference whose first segment is a single-label host is a
			// Docker Hub repository, so such a key would never match.
			errs = append(errs, fmt.Errorf("IMAGE_MIRRORS key %q is not a registry host with a dot or a port, or localhost, optionally with a repository prefix, such as quay.io or docker.io/bitnami", key))
		case target != excluded && !ValidTarget(target):
			errs = append(errs, fmt.Errorf("IMAGE_MIRRORS target %q of %s is not \"-\" or host[:port][/path] with a host name that has a dot or a port, localhost or an IPv4 address, such as harbor.example.com/quay-proxy", target, key))
		default:
			k := CanonicalHost(host)
			if hasPath {
				k += "/" + path
			}
			if _, dup := m[k]; dup {
				errs = append(errs, fmt.Errorf("IMAGE_MIRRORS maps %s more than once", k))
				continue
			}
			m[k] = target
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return newMapping(m), nil
}

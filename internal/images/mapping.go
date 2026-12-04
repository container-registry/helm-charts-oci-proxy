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

// Mapping is an immutable table from canonical upstream registry hosts to
// targets, host[:port][/path] prefixes that replace the host. A nil Mapping
// maps nothing.
type Mapping struct{ m map[string]string }

// NewMapping builds a mapping; keys are canonicalized.
func NewMapping(m map[string]string) *Mapping {
	out := &Mapping{m: make(map[string]string, len(m))}
	for k, v := range m {
		out.m[CanonicalHost(k)] = v
	}
	return out
}

func (s *Mapping) Lookup(host string) (string, bool) {
	if s == nil {
		return "", false
	}
	t, ok := s.m[CanonicalHost(host)]
	return t, ok
}

// Hosts returns the mapped registry hosts, sorted.
func (s *Mapping) Hosts() []string {
	if s == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(s.m))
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

// Merged combines sources; for the same host the first source that maps it
// wins.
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
	return &Mapping{m: out}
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
	for _, seg := range strings.Split(path, "/") {
		if !pathSegment.MatchString(seg) {
			return false
		}
	}
	return true
}

// ParseMirrors parses IMAGE_MIRRORS: comma-separated <registry host>=<target>.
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
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("IMAGE_MIRRORS entry %q is not <registry host>=<target>", entry))
			continue
		case !isHost(key) || !ValidHost(key):
			// A reference whose first segment is a single-label host is a
			// Docker Hub repository, so such a key would never match.
			errs = append(errs, fmt.Errorf("IMAGE_MIRRORS key %q is not a bare registry host with a dot or a port, or localhost, such as quay.io", key))
		case !ValidTarget(target):
			errs = append(errs, fmt.Errorf("IMAGE_MIRRORS target %q of %s is not host[:port][/path] with a host name that has a dot or a port, localhost or an IPv4 address, such as harbor.example.com/quay-proxy", target, key))
		default:
			k := CanonicalHost(key)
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
	return &Mapping{m: m}, nil
}

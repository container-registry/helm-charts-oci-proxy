package prewarm

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// Platform is os/architecture[/variant] as an image index names it.
type Platform struct{ OS, Arch, Variant string }

func (p Platform) String() string {
	return strings.TrimSuffix(p.OS+"/"+p.Arch+"/"+p.Variant, "/")
}

var platformName = regexp.MustCompile(`^[a-z0-9]+/[a-z0-9_]+(/[a-z0-9.]+)?$`)

// ParsePlatforms parses a comma-separated list of os/architecture[/variant].
func ParsePlatforms(s string) ([]Platform, error) {
	var out []Platform
	var errs []error
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !platformName.MatchString(f) {
			errs = append(errs, fmt.Errorf("entry %q is not <os>/<architecture>[/<variant>], such as linux/amd64", f))
			continue
		}
		parts := append(strings.Split(f, "/"), "")
		out = append(out, Platform{OS: parts[0], Arch: parts[1], Variant: parts[2]})
	}
	return out, errors.Join(errs...)
}

func platformList(ps []Platform) string {
	names := make([]string, len(ps))
	for i, p := range ps {
		names[i] = p.String()
	}
	return strings.Join(names, ", ")
}

// wants reports whether the index entry of platform is requested. An entry
// that names no platform, such as a nested index, is, because it may be the one
// a node pulls. Attestations are listed as unknown/unknown and are not.
func (p *Prewarmer) wants(platform *v1.Platform) bool {
	if len(p.cfg.Platforms) == 0 || platform == nil || platform.OS == "" && platform.Architecture == "" {
		return true
	}
	for _, f := range p.cfg.Platforms {
		if f.OS == platform.OS && f.Arch == platform.Architecture && (f.Variant == "" || f.Variant == platform.Variant) {
			return true
		}
	}
	return false
}

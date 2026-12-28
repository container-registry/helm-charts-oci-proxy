package images

import (
	"encoding/json"
	"slices"
	"strings"
)

// Reasons a reference is listed as unmapped.
const (
	ReasonNoMapping        = "no-mapping"
	ReasonNestedArchive    = "nested-archive"
	ReasonBlockScalar      = "block-scalar"
	ReasonEscaped          = "escaped"
	ReasonTemplate         = "template"
	ReasonImplicitDisabled = "implicit-registry-disabled"
	// ReasonImagesAnnotation marks every reference of a chart whose images
	// annotation cannot be rewritten to match its rewritten values; none of
	// its images is rewritten.
	ReasonImagesAnnotation = "images-annotation"
	// ReasonDockerHubRegistry marks a registry-only key naming Docker Hub
	// without a namespace: an official image needs "library/" in front of a
	// repository the key does not show.
	ReasonDockerHubRegistry = "docker-hub-registry-only"
	// ReasonSharedValue marks a reference whose registry or repository is a
	// YAML anchor that another image map reads and needs rewritten
	// differently, or not at all.
	ReasonSharedValue = "shared-value"
	// ReasonAmbiguous marks a map with registry, repository and image
	// strings, whose templates may compose them in more than one way.
	ReasonAmbiguous = "ambiguous-image-keys"
	// ReasonExcluded marks a reference under a prefix the operator excluded.
	ReasonExcluded = "excluded"
	// ReasonPrefixRule marks a reference a repository prefix rule may apply
	// to where the rewrite could send images elsewhere: a registry-only key
	// that does not show the repository, or a registry or repository key
	// that another part of the chart overrides alone.
	ReasonPrefixRule = "prefix-rule"
)

// Component is the state of the component an image belongs to.
type Component int

const (
	// ComponentUnknown is an image found outside values.yaml.
	ComponentUnknown Component = iota
	ComponentEnabled
	ComponentDisabled
)

// Finding is one image reference found in a chart, rewritten or not. Its
// reported form is completed by Resolve, because a reference without a tag is
// reported with the appVersion of its chart, which a packager may place after
// values.yaml in the archive.
type Finding struct {
	// Dir is the chart directory inside the archive the reference was found
	// in, such as "cert-manager" or "valkey/charts/common".
	Dir string
	// Base is the reference as written, without tag or digest when they came
	// from sibling keys; for a skipped value it is the value as written.
	Base string
	// Suffix is ":tag", "@digest" or both, as reported.
	Suffix string
	// NeedsAppVersion marks a reference without tag or digest. Its appVersion
	// tag is a guess: a template may add a "v" (metrics-server) or use another
	// default altogether (kubectl images).
	NeedsAppVersion bool
	// PrefixLen is the length of the start of Base that Target replaces: the
	// registry host, with the path of a prefix rule; 0 for an implicit
	// docker.io reference without one.
	PrefixLen int
	// Target is set when the reference was rewritten.
	Target string
	// Library marks a Docker Hub repository without namespace, which gets
	// "library/" in front of it.
	Library bool
	// Reason is set when the reference was not rewritten.
	Reason string
	// Host is the canonical registry host; empty for skipped values.
	Host string
	// Partial marks a finding that is not a pullable reference, see
	// Rewritten.Partial.
	Partial bool
	// Paths are the dot-separated key paths of the image map, or of the
	// string of a reference found by its key, in values.yaml: one per alias
	// that uses it, none inside sequences.
	Paths []string
	// At are the key paths reported to the operator: of the string that names
	// the image, also inside sequences, such as sidecars[0].image. Empty for a
	// finding outside values.yaml.
	At []string
	// Component tells whether values.yaml has the image under a map that is
	// switched off.
	Component Component
	// Implied marks a reference rewritten with an implied docker.io.
	Implied bool
	// Coupled marks a rewritten map whose registry key alone does not decide
	// the target, because prefix rules exist below it; Split one whose
	// repository key got a part of the target. Neither may be applied when
	// another chart overrides only one of the keys, a split one not even when
	// a chart-wide registry may replace the registry key.
	Coupled, Split bool
}

// Repositories returns the reference without tag and digest as written and,
// when it was rewritten, as rewritten.
func (f Finding) Repositories() (from, to string) {
	if f.Target == "" {
		return f.Base, ""
	}
	rest := f.Base
	if f.PrefixLen > 0 {
		// A registry-only finding is the host alone.
		rest = strings.TrimPrefix(f.Base[f.PrefixLen:], "/")
	}
	if f.Library {
		rest = "library/" + rest
	}
	if rest == "" {
		return f.Base, f.Target
	}
	return f.Base, f.Target + "/" + rest
}

// Rewritten is an entry of the rewritten annotation.
type Rewritten struct {
	From string `json:"from"`
	To   string `json:"to"`
	// TagAssumed marks a tag no value states: it is the chart's appVersion.
	TagAssumed bool `json:"tagAssumed,omitempty"`
	// Paths are the places in values.yaml the reference was found at, a
	// subchart's with its directory in front: "charts/grafana:image.repository".
	// They are bounded, see maxReportPaths.
	Paths []string `json:"paths,omitempty"`
	// Partial marks an entry that is not a pullable reference: a registry
	// from a registry-only key, or a repository whose tag or digest is a
	// template. It is reported but not pre-warmed.
	Partial bool `json:"-"`
	// Disabled marks an image that values.yaml has only under maps whose
	// enabled key is false. It is rewritten and reported like any other.
	Disabled bool `json:"-"`
}

// Unmapped is an entry of the unmapped annotation.
type Unmapped struct {
	From   string `json:"from"`
	Reason string `json:"reason"`
	// TagAssumed and Paths are as in Rewritten.
	TagAssumed bool     `json:"tagAssumed,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	// Host is not part of the annotation; auto-provisioning needs it.
	Host string `json:"-"`
}

// Report is what happened to the images of one chart, deduplicated, in the
// order they were found.
type Report struct {
	Rewritten []Rewritten
	Unmapped  []Unmapped
}

func (r Report) Empty() bool { return len(r.Rewritten) == 0 && len(r.Unmapped) == 0 }

// Bounds of the reported paths. A chart author controls the keys and how often
// a reference occurs, and registries refuse manifests of a few MiB; what does
// not fit is left out, the entry itself never is.
const (
	maxReportPaths     = 8
	maxReportPathLen   = 256
	maxReportPathBytes = 64 << 10
)

// pathBudget adds paths to entries until maxReportPathBytes of JSON is used.
type pathBudget struct{ used int }

func (b *pathBudget) add(paths *[]string, f Finding) {
	_, sub, _ := strings.Cut(f.Dir, "/")
	if sub != "" {
		sub += ":"
	}
	for _, at := range f.At {
		p := sub + at
		if len(p) > maxReportPathLen || len(*paths) >= maxReportPaths || slices.Contains(*paths, p) {
			continue
		}
		enc, _ := json.Marshal(p)
		if b.used+len(enc)+1 > maxReportPathBytes {
			continue
		}
		b.used += len(enc) + 1
		*paths = append(*paths, p)
	}
}

// Resolve turns findings into a report. appVersion returns the appVersion of
// a chart directory. Findings of the same reference become one entry with the
// paths of all; its tag is assumed only while none of them states it.
func Resolve(findings []Finding, appVersion func(dir string) string) Report {
	type key struct {
		from, to, reason, host string
		partial                bool
	}
	var r Report
	var paths pathBudget
	seen := map[key]int{}
	enabled := map[int]bool{}
	for _, f := range findings {
		suffix, assumed := f.Suffix, false
		if f.NeedsAppVersion {
			if v := appVersion(f.Dir); v != "" {
				suffix, assumed = ":"+v, true
			}
		}
		from := f.Base + suffix
		if f.Reason != "" {
			k := key{from: from, reason: f.Reason, host: f.Host}
			i, ok := seen[k]
			if !ok {
				i = len(r.Unmapped)
				seen[k] = i
				r.Unmapped = append(r.Unmapped, Unmapped{From: from, Reason: f.Reason, Host: f.Host, TagAssumed: assumed})
			}
			u := &r.Unmapped[i]
			u.TagAssumed = u.TagAssumed && assumed
			paths.add(&u.Paths, f)
			continue
		}
		_, to := f.Repositories()
		k := key{from: from, to: to + suffix, partial: f.Partial}
		i, ok := seen[k]
		if !ok {
			i = len(r.Rewritten)
			seen[k] = i
			r.Rewritten = append(r.Rewritten, Rewritten{From: from, To: to + suffix, TagAssumed: assumed, Partial: f.Partial})
		}
		e := &r.Rewritten[i]
		e.TagAssumed = e.TagAssumed && assumed
		enabled[i] = enabled[i] || f.Component == ComponentEnabled
		e.Disabled = !enabled[i] && (e.Disabled || f.Component == ComponentDisabled)
		paths.add(&e.Paths, f)
	}
	return r
}

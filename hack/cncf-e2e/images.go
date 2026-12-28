package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"
)

// Manifest annotations the proxy sets when it rewrites image references
// (docs/design/image-proxying-plan.md, "Manifest annotation").
const (
	annotationRewritten = "io.container-registry.chartproxy.images.rewritten"
	annotationUnmapped  = "io.container-registry.chartproxy.images.unmapped"
)

const (
	imgRewritten = "rewritten"
	imgUnmapped  = "unmapped"
	// imgUnmappedMirrored is an image listed as unmapped although the proxy
	// mirrors its registry: a miss, not a mapping gap.
	imgUnmappedMirrored = "unmapped-mirrored"
	imgMissed           = "missed"
	imgDoubled          = "doubled-registry"
	// imgWrongReference starts with a mirror target, but without it the
	// reference is none the upstream chart renders.
	imgWrongReference = "wrong-reference"
	imgNoInfo         = "no-rewrite-info"
)

var imageClassOrder = []string{imgRewritten, imgUnmapped, imgUnmappedMirrored, imgMissed, imgDoubled, imgWrongReference, imgNoInfo}

// RenderedImage is one distinct image reference in a chart's `helm template`
// output with default values.
type RenderedImage struct {
	Ref   string `json:"ref"`
	Class string `json:"class"`
	// PodSpec is true when the reference sits in containers, initContainers or
	// ephemeralContainers; false for any other `image:` field, such as a CR.
	PodSpec bool     `json:"pod_spec"`
	Kinds   []string `json:"kinds"`
	// Mirrored is true when the proxy mirrors the image's registry (-mirrors)
	// or a mirror target starts the reference or sits inside its path.
	Mirrored bool `json:"mirrored,omitempty"`
	// Reason is the reason of the unmapped entry the image matched.
	Reason string `json:"reason,omitempty"`
	// TestHook is true when every resource holding the image is a helm test
	// hook.
	TestHook bool `json:"test_hook,omitempty"`
}

// missCause names why an image of a mirrored registry was not rewritten;
// empty for one that was, or whose registry is not mirrored.
func (im RenderedImage) missCause() string {
	switch {
	case !im.Mirrored:
		return ""
	case im.Class == imgDoubled:
		return imgDoubled
	case im.Class == imgWrongReference:
		return "rewritten to a different reference"
	case im.Class == imgRewritten || im.Class == imgNoInfo:
		return ""
	case im.Class == imgUnmappedMirrored:
		return "unmapped: " + im.Reason
	case im.TestHook:
		return "not discovered: helm test hook"
	}
	return "not discovered"
}

type ChartImages struct {
	RenderError string `json:"render_error,omitempty"`
	RewriteInfo bool   `json:"rewrite_info"`
	// ExpectRewrite is true when the run knows the mirrored registries, so a
	// chart without rewrite annotations missed its images.
	ExpectRewrite bool `json:"expect_rewrite,omitempty"`
	// UpstreamError is set when the upstream chart, rendered to verify the
	// rewritten references, failed; they are then not verified.
	UpstreamError string          `json:"upstream_render_error,omitempty"`
	Rewritten     []RewriteEntry  `json:"annotation_rewritten,omitempty"`
	Unmapped      []UnmappedEntry `json:"annotation_unmapped,omitempty"`
	// AnnotationError is set when an annotation is present but does not decode.
	AnnotationError string          `json:"annotation_error,omitempty"`
	Images          []RenderedImage `json:"images,omitempty"`
}

type RewriteEntry struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type UnmappedEntry struct {
	From   string `json:"from"`
	Reason string `json:"reason"`
}

// Discovered counts the entries of both annotations: what the proxy's
// static discovery reported.
func (ci *ChartImages) Discovered() int { return len(ci.Rewritten) + len(ci.Unmapped) }

func (ci *ChartImages) counts() map[string]int {
	m := map[string]int{}
	for _, im := range ci.Images {
		m[im.Class]++
	}
	return m
}

// helmTemplate runs `helm template` on a pulled chart archive with default values.
func (k *checker) helmTemplate(tgz string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), k.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, k.helm, "template", "chartproxy-e2e", tgz)
	cmd.Env = k.helmEnv
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("helm template: %v: %s", err, oneLine(printable(stderr.Bytes()), 300))
	}
	return out, nil
}

// chartImages classifies the images of rendered manifests against the
// proxy's manifest annotations and the mirrors.
func chartImages(rendered []byte, annotations map[string]string, m *mirrors) *ChartImages {
	if m == nil {
		m = &mirrors{}
	}
	ci := &ChartImages{RewriteInfo: hasRewriteInfo(annotations), ExpectRewrite: len(m.pairs) > 0}
	var errs []string
	decode := func(key string, v any) {
		if raw := annotations[key]; raw != "" {
			if err := json.Unmarshal([]byte(raw), v); err != nil {
				errs = append(errs, key+": "+err.Error())
			}
		}
	}
	decode(annotationRewritten, &ci.Rewritten)
	decode(annotationUnmapped, &ci.Unmapped)
	ci.AnnotationError = strings.Join(errs, "; ")
	targets := m.targets
	if len(targets) == 0 {
		targets = rewriteTargets(ci.Rewritten)
	}
	imgs, err := extractImages(rendered)
	if err != nil {
		ci.RenderError = err.Error()
		return ci
	}
	for _, im := range imgs {
		ci.classify(&im, targets, m)
		ci.Images = append(ci.Images, im)
	}
	return ci
}

func hasRewriteInfo(annotations map[string]string) bool {
	_, rew := annotations[annotationRewritten]
	_, unm := annotations[annotationUnmapped]
	return rew || unm
}

// rewriteTargets derives the target hosts from the rewritten annotation when
// no -mirror-target is given.
func rewriteTargets(entries []RewriteEntry) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		if h, _ := splitHost(e.To); h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

// extractImages returns the distinct `image:` string values of every rendered
// document, sorted by reference.
func extractImages(rendered []byte) ([]RenderedImage, error) {
	docs, err := splitDocs(rendered)
	if err != nil {
		return nil, err
	}
	byRef := map[string]*RenderedImage{}
	for _, doc := range docs {
		var obj map[string]any
		if err := yaml.Unmarshal(doc, &obj); err != nil || obj == nil {
			continue
		}
		kind, _ := obj["kind"].(string)
		hook := testHook(obj)
		walkImages(obj, false, func(ref string, podSpec bool) {
			im, ok := byRef[ref]
			if !ok {
				im = &RenderedImage{Ref: ref, TestHook: true}
				byRef[ref] = im
			}
			im.TestHook = im.TestHook && hook
			im.PodSpec = im.PodSpec || podSpec
			if kind != "" && !slices.Contains(im.Kinds, kind) {
				im.Kinds = append(im.Kinds, kind)
			}
		})
	}
	out := make([]RenderedImage, 0, len(byRef))
	for _, im := range byRef {
		sort.Strings(im.Kinds)
		out = append(out, *im)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out, nil
}

func testHook(obj map[string]any) bool {
	md, _ := obj["metadata"].(map[string]any)
	ann, _ := md["annotations"].(map[string]any)
	hook, _ := ann["helm.sh/hook"].(string)
	return slices.ContainsFunc(strings.Split(hook, ","), func(h string) bool { return strings.HasPrefix(strings.TrimSpace(h), "test") })
}

var containerLists = map[string]bool{"containers": true, "initContainers": true, "ephemeralContainers": true}

func walkImages(v any, inContainer bool, emit func(string, bool)) {
	switch t := v.(type) {
	case map[string]any:
		for key, val := range t {
			if s, ok := val.(string); ok && key == "image" {
				if s = strings.TrimSpace(s); s != "" {
					emit(s, inContainer)
				}
				continue
			}
			walkImages(val, containerLists[key], emit)
		}
	case []any:
		for _, e := range t {
			walkImages(e, inContainer, emit)
		}
	}
}

// maxRenderedLine bounds one line of rendered output.
var maxRenderedLine = 64 << 20

// splitDocs splits a multi-document YAML stream at `---` lines.
func splitDocs(b []byte) ([][]byte, error) {
	var docs [][]byte
	var cur bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, min(1<<20, maxRenderedLine)), maxRenderedLine)
	for sc.Scan() {
		line := sc.Text()
		if t := strings.TrimRight(line, " \t"); t == "---" || strings.HasPrefix(line, "--- ") {
			if cur.Len() > 0 {
				docs = append(docs, append([]byte(nil), cur.Bytes()...))
				cur.Reset()
			}
			continue
		}
		cur.WriteString(line)
		cur.WriteByte('\n')
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("splitting the rendered output: %w", err)
	}
	if cur.Len() > 0 {
		docs = append(docs, cur.Bytes())
	}
	return docs, nil
}

// classify decides what the proxy did with one rendered image.
func (ci *ChartImages) classify(im *RenderedImage, targets []string, m *mirrors) {
	im.Class = classifyImage(im.Ref, targets)
	im.Mirrored = m.mirrored(im.Ref) || containsTarget(im.Ref, targets)
	if im.Class != "" {
		return
	}
	switch u, ok := matchUnmapped(im.Ref, ci.Unmapped); {
	case !ci.RewriteInfo && !ci.ExpectRewrite:
		im.Class = imgNoInfo
	case ok && im.Mirrored:
		im.Class, im.Reason = imgUnmappedMirrored, u.Reason
	case ok:
		im.Class, im.Reason = imgUnmapped, u.Reason
	default:
		im.Class = imgMissed
	}
}

// checkUpstream reclassifies rewritten images that, with the mirror target
// replaced by its registry, are not rendered by the upstream chart: the
// rewrite changed more than the registry. A doubled-registry image that
// starts with a target and is, with the target replaced, an upstream image is
// rewritten: its namespace has a dot, as in gcr.io/google.com/proj/tool.
func (ci *ChartImages) checkUpstream(upstream []byte, m *mirrors) error {
	up, err := extractImages(upstream)
	if err != nil {
		return err
	}
	refs := map[string]bool{}
	for _, im := range up {
		refs[normalizeRef(im.Ref)] = true
	}
	for i := range ci.Images {
		im := &ci.Images[i]
		origs := m.originals(im.Ref)
		upstream := slices.ContainsFunc(origs, func(o string) bool { return refs[o] })
		switch {
		case im.Class == imgRewritten && len(origs) > 0 && !upstream:
			im.Class = imgWrongReference
		case im.Class == imgDoubled && upstream:
			im.Class = imgRewritten
		}
	}
	return nil
}

// classifyImage returns doubled-registry or rewritten for an image that
// starts with a mirror target, empty for any other.
func classifyImage(ref string, targets []string) string {
	if doubledRegistry(ref, targets) {
		return imgDoubled
	}
	for _, t := range targets {
		if hasPathPrefix(ref, t) {
			return imgRewritten
		}
	}
	return ""
}

// containsTarget reports whether a mirror target starts the reference or
// sits inside its path, where a template prepended a registry to it.
func containsTarget(ref string, targets []string) bool {
	return slices.ContainsFunc(targets, func(t string) bool {
		t = strings.TrimSuffix(t, "/")
		return hasPathPrefix(ref, t) || strings.Contains(ref, "/"+t+"/")
	})
}

func hasPathPrefix(ref, prefix string) bool {
	prefix = strings.TrimSuffix(prefix, "/")
	rest, ok := strings.CutPrefix(ref, prefix)
	if !ok || rest == "" || rest[0] == '/' {
		return ok
	}
	// A target that is a whole repository ends at the tag or digest. After a
	// bare host the colon starts a port.
	return strings.Contains(prefix, "/") && (rest[0] == ':' || rest[0] == '@')
}

// knownRegistries are hosts that, found inside a repository path, mean a
// registry was prepended to a reference that already carried one.
var knownRegistries = map[string]bool{
	"docker.io": true, "index.docker.io": true, "registry-1.docker.io": true, "quay.io": true, "ghcr.io": true,
	"gcr.io": true, "registry.k8s.io": true, "k8s.gcr.io": true, "public.ecr.aws": true, "mcr.microsoft.com": true,
	"registry.gitlab.com": true, "docker.elastic.co": true, "nvcr.io": true, "cgr.dev": true,
}

// doubledRegistry reports a reference whose host repeats in its path, whose
// path holds a well-known registry host or the host of a mirror target (a
// template prepended a registry to a rewritten value, as in
// registry.k8s.io/harbor.example.com/...), or that has a registry host right
// after a mirror target prefix. A target host has a dot or a port or is
// localhost, so it is no ordinary repository path component.
func doubledRegistry(ref string, targets []string) bool {
	host, rest := splitHost(ref)
	if host == "" {
		return false
	}
	path := repoPart(rest)
	// The target's own path may name a registry, as in
	// mirror.example.com/quay.io; only what follows it is the image's.
	longest := ""
	for _, t := range targets {
		if t = strings.TrimSuffix(t, "/"); hasPathPrefix(ref, t) && len(t) > len(longest) {
			longest = t
		}
	}
	if _, tp, ok := strings.Cut(longest, "/"); ok {
		path = strings.TrimPrefix(strings.TrimPrefix(path, tp), "/")
	}
	parts := strings.Split(path, "/")
	for _, p := range parts {
		if p == host || knownRegistries[p] || strings.HasSuffix(p, ".gcr.io") || strings.HasSuffix(p, ".pkg.dev") {
			return true
		}
		for _, t := range targets {
			if th, _, _ := strings.Cut(t, "/"); p == th {
				return true
			}
		}
	}
	for _, t := range targets {
		if !hasPathPrefix(ref, t) {
			continue
		}
		after := strings.TrimPrefix(strings.TrimPrefix(ref, strings.TrimSuffix(t, "/")), "/")
		if h, _ := splitHost(after); h != "" && strings.Contains(h, ".") {
			return true
		}
	}
	return false
}

// splitHost returns the registry host of a reference when its first path
// component is one, following the docker rule: it has a dot or a port, or is
// localhost.
func splitHost(ref string) (host, rest string) {
	first, rest, ok := strings.Cut(ref, "/")
	if !ok {
		return "", ref
	}
	if strings.ContainsAny(first, ".:") || first == "localhost" {
		return first, rest
	}
	return "", ref
}

// repoPart strips the tag and digest.
func repoPart(s string) string {
	s, _, _ = strings.Cut(s, "@")
	if i := strings.LastIndex(s, ":"); i > strings.LastIndex(s, "/") {
		s = s[:i]
	}
	return s
}

// normalizeRef expands an implicit docker.io reference and its library/
// namespace, and folds docker.io aliases.
func normalizeRef(ref string) string {
	host, rest := splitHost(ref)
	switch host {
	case "", "index.docker.io", "registry-1.docker.io":
		host = "docker.io"
	}
	if host == "docker.io" && !strings.Contains(repoPart(rest), "/") {
		rest = "library/" + rest
	}
	return host + "/" + rest
}

// matchUnmapped matches a rendered reference against unmapped entries by
// repository, so a tag or digest the chart renders differently still matches.
// An implicit-registry-disabled entry has no registry because the templates
// prepend one from another key, so it matches the rendered path after any host.
// An entry of a registry-only key, a registry with an optional path and no
// tag, matches every reference under it.
func matchUnmapped(ref string, unmapped []UnmappedEntry) (UnmappedEntry, bool) {
	repo := repoPart(normalizeRef(ref))
	_, rest := splitHost(ref)
	for _, u := range unmapped {
		if u.From == "" {
			continue
		}
		if h, _ := splitHost(u.From + "/"); h != "" && !strings.ContainsAny(strings.TrimPrefix(u.From, h), ":@") &&
			strings.HasPrefix(ref, strings.TrimSuffix(u.From, "/")+"/") {
			return u, true
		}
		if repoPart(normalizeRef(u.From)) == repo || u.Reason == "implicit-registry-disabled" && repoPart(u.From) == repoPart(rest) {
			return u, true
		}
	}
	return UnmappedEntry{}, false
}

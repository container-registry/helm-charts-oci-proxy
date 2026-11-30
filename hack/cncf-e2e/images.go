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
	imgMissed    = "missed"
	imgDoubled   = "doubled-registry"
	imgNoInfo    = "no-rewrite-info"
)

var imageClassOrder = []string{imgRewritten, imgUnmapped, imgMissed, imgDoubled, imgNoInfo}

// RenderedImage is one distinct image reference in a chart's `helm template`
// output with default values.
type RenderedImage struct {
	Ref   string `json:"ref"`
	Class string `json:"class"`
	// PodSpec is true when the reference sits in containers, initContainers or
	// ephemeralContainers; false for any other `image:` field, such as a CR.
	PodSpec bool     `json:"pod_spec"`
	Kinds   []string `json:"kinds"`
}

type ChartImages struct {
	RenderError string          `json:"render_error,omitempty"`
	RewriteInfo bool            `json:"rewrite_info"`
	Rewritten   []RewriteEntry  `json:"annotation_rewritten,omitempty"`
	Unmapped    []UnmappedEntry `json:"annotation_unmapped,omitempty"`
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
// proxy's manifest annotations and the mirror targets.
func chartImages(rendered []byte, annotations map[string]string, targets []string) *ChartImages {
	ci := &ChartImages{RewriteInfo: hasRewriteInfo(annotations)}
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
	if len(targets) == 0 {
		targets = rewriteTargets(ci.Rewritten)
	}
	imgs, err := extractImages(rendered)
	if err != nil {
		ci.RenderError = err.Error()
		return ci
	}
	for _, im := range imgs {
		im.Class = classifyImage(im.Ref, ci.RewriteInfo, targets, ci.Unmapped)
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
		walkImages(obj, false, func(ref string, podSpec bool) {
			im, ok := byRef[ref]
			if !ok {
				im = &RenderedImage{Ref: ref}
				byRef[ref] = im
			}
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

// classifyImage decides what the proxy did with one rendered image.
func classifyImage(ref string, rewriteInfo bool, targets []string, unmapped []UnmappedEntry) string {
	if doubledRegistry(ref, targets) {
		return imgDoubled
	}
	for _, t := range targets {
		if hasPathPrefix(ref, t) {
			return imgRewritten
		}
	}
	if !rewriteInfo {
		return imgNoInfo
	}
	if inUnmapped(ref, unmapped) {
		return imgUnmapped
	}
	return imgMissed
}

func hasPathPrefix(ref, prefix string) bool {
	prefix = strings.TrimSuffix(prefix, "/")
	return ref == prefix || strings.HasPrefix(ref, prefix+"/")
}

// knownRegistries are hosts that, found inside a repository path, mean a
// registry was prepended to a reference that already carried one.
var knownRegistries = map[string]bool{
	"docker.io": true, "index.docker.io": true, "registry-1.docker.io": true, "quay.io": true, "ghcr.io": true,
	"gcr.io": true, "registry.k8s.io": true, "k8s.gcr.io": true, "public.ecr.aws": true, "mcr.microsoft.com": true,
	"registry.gitlab.com": true, "docker.elastic.co": true, "nvcr.io": true, "cgr.dev": true,
}

// doubledRegistry reports a reference whose host repeats in its path, whose
// path holds a well-known registry host, or that has a registry host right
// after a mirror target prefix.
func doubledRegistry(ref string, targets []string) bool {
	host, rest := splitHost(ref)
	if host == "" {
		return false
	}
	parts := strings.Split(repoPart(rest), "/")
	for _, p := range parts {
		if p == host || knownRegistries[p] || strings.HasSuffix(p, ".gcr.io") || strings.HasSuffix(p, ".pkg.dev") {
			return true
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

// inUnmapped matches a rendered reference against unmapped entries by
// repository, so a tag or digest the chart renders differently still matches.
// An implicit-registry-disabled entry has no registry because the templates
// prepend one from another key, so it matches the rendered path after any host.
func inUnmapped(ref string, unmapped []UnmappedEntry) bool {
	repo := repoPart(normalizeRef(ref))
	_, rest := splitHost(ref)
	for _, u := range unmapped {
		if u.From == "" {
			continue
		}
		if repoPart(normalizeRef(u.From)) == repo ||
			u.Reason == "implicit-registry-disabled" && repoPart(u.From) == repoPart(rest) {
			return true
		}
	}
	return false
}

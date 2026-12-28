package images

import (
	"bytes"
	"context"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// AnnotationKeys are the Chart.yaml annotations that list a chart's images as
// a YAML list of {name, image}. Bitnami's common.errors.insecureImages reads
// "images". helm.sh/images is HIP-0015, a draft that Artifact Hub, hauler and
// Zarf read; its entries may add dependency and other fields.
var AnnotationKeys = []string{"images", "artifacthub.io/images", "helm.sh/images"}

// RewriteChartYAML rewrites the registries in the image annotations of a
// Chart.yaml in place and returns its appVersion. It never fails: Helm does
// not parse these annotations, so one that cannot be read is left as it is.
// It returns the splices sorted by offset, none when nothing is rewritten.
func RewriteChartYAML(ctx context.Context, src []byte, dir string, opt Options) (splices []Splice, findings []Finding, appVersion string) {
	body := bytes.TrimPrefix(src, utf8BOM)
	var doc yaml.Node
	if yaml.Unmarshal(body, &doc) != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, ""
	}
	top := ownFields(doc.Content[0])
	if v := top["appVersion"]; v != nil && v.Kind == yaml.ScalarNode {
		appVersion = v.Value
	}
	ann := top["annotations"]
	if ann == nil || ann.Kind != yaml.MappingNode {
		return nil, nil, appVersion
	}
	text := newSource(body)
	var edits []edit
	annFields := ownFields(ann)
	for _, key := range AnnotationKeys {
		v := strScalar(annFields[key])
		if v == nil {
			continue
		}
		f, e := annotation(ctx, text, v, dir, opt)
		findings = append(findings, f...)
		edits = append(edits, e...)
	}
	if len(edits) == 0 {
		return nil, findings, appVersion
	}
	splices, err := text.splices(edits, len(src)-len(body))
	if err != nil {
		return nil, nil, appVersion
	}
	return splices, findings, appVersion
}

// AnnotationConflicts returns the references of values findings that a
// chart's images annotation lists as published (before) but that it no longer
// lists the way the rewritten values render them (after). Bitnami's
// common.errors.insecureImages fails such a chart; like it, the check matches
// substrings of the annotation text, so it holds for an annotation the
// rewrite could not parse or locate.
func AnnotationConflicts(values []Finding, before, after string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range values {
		from, to := f.Repositories()
		if from == "" || seen[from] || !strings.Contains(before, from) {
			continue
		}
		if to == "" {
			to = from
		}
		if !strings.Contains(after, to) {
			seen[from] = true
			out = append(out, from)
		}
	}
	return out
}

func ownFields(n *yaml.Node) map[string]*yaml.Node {
	out := map[string]*yaml.Node{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if k := n.Content[i]; k.Kind == yaml.ScalarNode {
			if _, dup := out[k.Value]; !dup {
				out[k.Value] = resolve(n.Content[i+1])
			}
		}
	}
	return out
}

// annotation rewrites the image entries of one annotation value. The value is
// a YAML document of its own; its edits are computed on that text and then
// moved to the position of the text inside Chart.yaml.
func annotation(ctx context.Context, chart *source, v *yaml.Node, dir string, opt Options) ([]Finding, []edit) {
	var doc yaml.Node
	if yaml.Unmarshal([]byte(v.Value), &doc) != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.SequenceNode {
		return nil, nil
	}
	s := newScanner(ctx, []byte(v.Value), dir, opt)
	for _, item := range doc.Content[0].Content {
		if s.err = s.spend(1); s.err != nil {
			return nil, nil
		}
		if item = resolve(item); item != nil && item.Kind == yaml.MappingNode {
			if img := strScalar(ownFields(item)["image"]); img != nil {
				s.image(map[string]*yaml.Node{"image": img}, "", nil)
			}
		}
	}
	s.finish()
	if s.err != nil {
		return nil, nil
	}
	moved := make([]edit, 0, len(s.edits))
	place := chart.placement(v, s.text)
	for _, e := range s.edits {
		off, ok := -1, place != nil
		if ok {
			off, ok = place(e.off, e.k)
		}
		if !ok {
			return markSkipped(s.findings, v), nil
		}
		e.off = off
		moved = append(moved, e)
	}
	return s.findings, moved
}

// markSkipped reports the rewritable findings of an annotation whose text
// cannot be located in Chart.yaml as skipped.
func markSkipped(fs []Finding, v *yaml.Node) []Finding {
	reason := ReasonEscaped
	if v.Style&yaml.FoldedStyle != 0 {
		reason = ReasonBlockScalar
	}
	for i := range fs {
		if fs[i].Reason == "" {
			fs[i].Reason, fs[i].Target, fs[i].Library = reason, "", false
		}
	}
	return fs
}

// placement maps an offset in the text of scalar v to the offset in s where
// that byte is written, for literal block scalars and for single-line scalars
// written without escapes. It returns nil for other scalars.
func (s *source) placement(v *yaml.Node, inner *source) func(off, n int) (int, bool) {
	text := inner.b
	switch {
	case v.Style&yaml.LiteralStyle != 0:
		return func(off, n int) (int, bool) {
			line := sort.Search(len(inner.lineStarts), func(i int) bool { return inner.lineStarts[i] > off }) - 1
			// A literal block's content starts on the line after its indicator.
			src := v.Line + line
			if line < 0 || src >= len(s.lineStarts) {
				return 0, false
			}
			innerLine := inner.line(line)
			srcLine := s.line(src)
			indent := len(srcLine) - len(innerLine)
			if indent < 0 || !bytes.HasSuffix(srcLine, innerLine) || strings.Trim(string(srcLine[:indent]), " ") != "" {
				return 0, false
			}
			col := off - inner.lineStarts[line]
			if col+n > len(innerLine) {
				return 0, false
			}
			return s.lineStarts[src] + indent + col, true
		}
	case v.Style&yaml.FoldedStyle == 0 && !bytes.ContainsAny(text, "\r\n"):
		start, ok := s.valueOffset(v)
		if !ok || start+len(text) > len(s.b) || !bytes.Equal(s.b[start:start+len(text)], text) {
			return nil
		}
		return func(off, _ int) (int, bool) { return start + off, true }
	}
	return nil
}

// line returns line i without its line break.
func (s *source) line(i int) []byte {
	end := len(s.b)
	if i+1 < len(s.lineStarts) {
		end = s.lineStarts[i+1]
	}
	return bytes.TrimRight(s.b[s.lineStarts[i]:end], "\r\n\u0085  ")
}

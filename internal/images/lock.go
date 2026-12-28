package images

import (
	"bytes"
	"context"

	"go.yaml.in/yaml/v3"
)

// RewriteLock rewrites the registries in an Images.lock, the file in which
// Distribution Tooling for Helm (dt) and charts-syncer list a chart's images
// with their digests per platform. Only the image of each entry changes, as
// in dt's own relocation; digests do not depend on the registry. A file that
// is not an images lock is left alone. dir is as in RewriteValues.
func RewriteLock(ctx context.Context, src []byte, dir string, opt Options) ([]Splice, []Finding, error) {
	body := bytes.TrimPrefix(src, utf8BOM)
	var doc yaml.Node
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return nil, nil, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, nil
	}
	top := ownFields(doc.Content[0])
	list := top["images"]
	if kind := strScalar(top["kind"]); kind == nil || kind.Value != "ImagesLock" || list == nil || list.Kind != yaml.SequenceNode {
		return nil, nil, nil
	}
	s := newScanner(ctx, body, dir, opt)
	s.imageList(list)
	if s.err != nil {
		return nil, nil, s.err
	}
	for i := range s.findings {
		// A lock names the reference that was resolved, with or without a tag.
		s.findings[i].NeedsAppVersion = false
	}
	splices, err := s.text.splices(s.edits, len(src)-len(body))
	if err != nil {
		return nil, nil, err
	}
	return splices, s.findings, nil
}

// imageList scans a list of {image: <reference>} entries.
func (s *scanner) imageList(list *yaml.Node) {
	for _, item := range list.Content {
		if s.err = s.spend(1); s.err != nil {
			return
		}
		if item = resolve(item); item == nil || item.Kind != yaml.MappingNode {
			continue
		}
		fields := ownFields(item)
		if fields["image"] == nil && fields["<<"] != nil {
			if fields, s.err = s.mappingFields(item, 0); s.err != nil {
				return
			}
		}
		if img := strScalar(fields["image"]); img != nil {
			s.image(map[string]*yaml.Node{"image": img}, "", nil)
		}
	}
	s.finish()
}

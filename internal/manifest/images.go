package manifest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"expvar"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
)

// Annotations of the served OCI manifest that list what happened to a chart's
// images.
const (
	AnnotationImagesRewritten = proxyAnnotationPrefix + "images.rewritten"
	AnnotationImagesUnmapped  = proxyAnnotationPrefix + "images.unmapped"
)

// proxyAnnotationPrefix starts every manifest annotation only the proxy sets.
const proxyAnnotationPrefix = "io.container-registry.chartproxy."

var (
	imagesRewritten      = expvar.NewInt("images_rewritten")
	imagesUnmapped       = expvar.NewInt("images_unmapped")
	imageRewriteFailures = expvar.NewInt("image_rewrite_failures")
)

// rewritePlan is the rewrite every chart prepared now gets. The image mapping
// is read once per preparation, so a chart is rewritten with one snapshot.
func (m *Manifests) rewritePlan(ctx context.Context) rewritePlan {
	var p rewritePlan
	if m.config.RewriteDependencies {
		p.proxyHost = m.config.ProxyHost
	}
	if ic := m.config.Images; ic != nil {
		p.images = &images.Options{Mapping: ic.Source.Mapping(ctx), Implicit: ic.Implicit}
	}
	return p
}

// imageAnnotations returns the manifest annotations of a report; an empty
// list has no annotation.
func imageAnnotations(r images.Report) map[string]string {
	out := map[string]string{}
	if len(r.Rewritten) > 0 {
		b, _ := json.Marshal(r.Rewritten)
		out[AnnotationImagesRewritten] = string(b)
	}
	if len(r.Unmapped) > 0 {
		b, _ := json.Marshal(r.Unmapped)
		out[AnnotationImagesUnmapped] = string(b)
	}
	return out
}

// maxImageReports bounds the remembered reports; past it the table starts
// over, which only repeats a log line and the counters.
const maxImageReports = 16384

// reportChanged records the report of a chart version and reports whether it
// differs from the one recorded before. A version is prepared again every
// MANIFEST_CACHE_TTL; an unchanged result needs no second log line.
func (m *Manifests) reportChanged(key string, r images.Report) bool {
	a := imageAnnotations(r)
	// A digest keeps an entry small however many images a chart has.
	sum := sha256.Sum256([]byte(a[AnnotationImagesRewritten] + "\x00" + a[AnnotationImagesUnmapped]))
	m.reportsMu.Lock()
	defer m.reportsMu.Unlock()
	if m.reports[key] == sum {
		return false
	}
	if len(m.reports) >= maxImageReports {
		clear(m.reports)
	}
	m.reports[key] = sum
	return true
}

// imagesPrepared counts and logs the images of a prepared chart, one line per
// chart, only when the result changed since the version was last prepared.
// Pre-warming and provisioning see every preparation, so a failed attempt is
// retried; the Prewarmer skips references pending or recently warmed, and
// provisioning spaces its own retries.
func (m *Manifests) imagesPrepared(repoKey, version string, r images.Report) {
	if r.Empty() {
		return
	}
	ic := m.config.Images
	if ic.Provision != nil && len(r.Unmapped) > 0 {
		ic.Provision.Provision(r.Unmapped)
	}
	if ic.Prewarm != nil && len(r.Rewritten) > 0 {
		ic.Prewarm.Enqueue(r.Rewritten)
	}
	if !m.reportChanged(repoKey+"\x00"+version, r) {
		return
	}
	imagesRewritten.Add(int64(len(r.Rewritten)))
	imagesUnmapped.Add(int64(len(r.Unmapped)))
	m.log.Printf("images of %s %s: %d rewritten, %d unmapped", repoKey, version, len(r.Rewritten), len(r.Unmapped))
}

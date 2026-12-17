package manifest

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path/filepath"

	stderrors "errors"

	"github.com/container-registry/helm-charts-oci-proxy/internal/errors"
	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	helmregistry "helm.sh/helm/v3/pkg/registry"
	"helm.sh/helm/v3/pkg/repo"
)

type hashingReader struct {
	r io.Reader
	d digest.Digester
	n int64
}

func newHashingReader(r io.Reader) *hashingReader {
	d := digest.SHA256.Digester()
	return &hashingReader{r: io.TeeReader(r, d.Hash()), d: d}
}

func (c *hashingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func upstreamError(format string, a ...any) *errors.RegError {
	return &errors.RegError{Status: http.StatusBadGateway, Code: "UPSTREAM_ERROR", Message: fmt.Sprintf(format, a...)}
}

func layerDescriptor(downloadURL string, d digest.Digest, size int64) ocispec.Descriptor {
	return ocispec.Descriptor{
		MediaType:   helmregistry.ChartLayerMediaType,
		Digest:      d,
		Size:        size,
		Annotations: map[string]string{ocispec.AnnotationTitle: filepath.Clean(filepath.Base(downloadURL))},
	}
}

// prepareStreamed builds the OCI manifest for a chart version from a single
// streamed read of its tarball: the bytes are hashed and counted as they pass,
// the chart is validated on the way, and only the config blob and the manifest
// are kept. The chart is rewritten by plan in the same pass. The layer is
// served later by streaming it from the upstream again.
func (m *Manifests) prepareStreamed(ctx context.Context, repoKey string, chartVer *repo.ChartVersion, downloadURL, reference string, plan rewritePlan) *errors.RegError {
	body, err := m.openUpstream(ctx, downloadURL)
	if err != nil {
		return downloadError(err, "MANIFEST_UNKNOWN")
	}
	defer body.Close()

	counter := newHashingReader(io.LimitReader(body, maxDownloadSize+1))
	br := bufio.NewReader(counter)

	magic, err := br.Peek(2)
	if err != nil && err != io.EOF {
		return upstreamError("reading upstream %s: %v", downloadURL, err)
	}
	// Some hosts answer 200 with an HTML page for missing files; packaging that
	// would hand clients a chart that cannot be installed.
	if !isGzip(magic) {
		return upstreamError("upstream %s did not return a gzip chart archive", downloadURL)
	}
	// served is the archive clients get: the upstream's or its rewrite.
	served := counter
	var archive io.Reader = br
	var rw *rewriteReader
	if plan.active() {
		rw = rewriteStream(ctx, struct {
			io.Reader
			io.Closer
		}{br, body}, plan, m.log)
		defer rw.Close()
		served = newHashingReader(rw)
		archive = served
	}
	chartMeta, err := readChartMetadata(archive)
	invalid := err != nil
	if err == nil {
		// The layer digest covers every byte, including what follows the tar
		// end. A rewrite can still fail here, after the last entry.
		_, err = io.Copy(io.Discard, archive)
	}
	if err != nil {
		if rw != nil {
			rw.Close()
		}
		if counter.n > maxDownloadSize {
			return upstreamError("upstream %s response exceeds %d bytes", downloadURL, maxDownloadSize)
		}
		if ce, ok := rw.composed(); ok && plan.images != nil {
			opt := *plan.images
			before := len(opt.Composed)
			opt.Composed = maps.Clone(opt.Composed)
			if opt.Composed == nil {
				opt.Composed = map[string]bool{}
			}
			maps.Copy(opt.Composed, ce.keys)
			// Each pass only takes rewrites away, so a pass that finds nothing new
			// cannot happen; the guard keeps a bug from preparing forever.
			if len(opt.Composed) > before {
				plan.images = &opt
				return m.prepareStreamed(ctx, repoKey, chartVer, downloadURL, reference, plan)
			}
		}
		if rw != nil {
			// Only a chart that is served without its image rewrite counts as an
			// image rewrite failure; one that fails anyway is not valid.
			ie, ok := rw.imagesFailed()
			// Longer image references can push a chart over Helm's total size
			// limit, so an invalid rewritten chart gets one try without them.
			if !ok && stderrors.Is(err, errChartTooLarge) && plan.images != nil && rw.res.modified() {
				ie, ok = imageError{error: err}, true
			}
			if ok {
				plan.images, plan.imagesDropped = nil, ie.dropped
				if rerr := m.prepareStreamed(ctx, repoKey, chartVer, downloadURL, reference, plan); rerr != nil {
					return rerr
				}
				imageRewriteFailures.Add(1)
				m.log.Printf("warning: failed to rewrite the images of %s, serving them unchanged: %v", downloadURL, ie)
				return nil
			}
		}
		// A chart whose dependencies cannot be rewritten is served as published.
		if rw != nil && rw.failed() {
			m.log.Printf("warning: failed to rewrite dependencies of %s, serving the original: %v", downloadURL, err)
			return m.prepareStreamed(ctx, repoKey, chartVer, downloadURL, reference, rewritePlan{imagesDropped: plan.imagesDropped})
		}
		if invalid {
			return upstreamError("upstream %s did not return a valid chart archive: %v", downloadURL, err)
		}
		return upstreamError("reading upstream %s: %v", downloadURL, err)
	}
	if counter.n > maxDownloadSize {
		return upstreamError("upstream %s response exceeds %d bytes", downloadURL, maxDownloadSize)
	}
	m.checkIndexDigest(chartVer, counter.d.Digest().Encoded())
	layer := &blob{urls: []string{downloadURL}, source: counter.d.Digest()}
	report := images.Report{Unmapped: plan.imagesDropped}
	if rw != nil {
		if plan.images != nil {
			report = rw.res.report()
		}
		if rw.res.modified() {
			layer.replace = rw.res.replace
		} else {
			// A chart without anything to rewrite keeps the upstream's bytes.
			served = counter
		}
	}
	layer.digest, layer.size = served.d.Digest(), served.n
	desc := layerDescriptor(downloadURL, layer.digest, layer.size)
	if rerr := m.storeChart(repoKey, chartVer, reference, chartMeta, desc, layer, imageAnnotations(report)); rerr != nil {
		return rerr
	}
	if plan.images != nil || plan.imagesDropped != nil {
		m.imagesPrepared(repoKey, chartVer.Version, report)
	}
	return nil
}

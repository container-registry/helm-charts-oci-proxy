package manifest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"sigs.k8s.io/yaml"
)

// Logger interface for logging
type Logger interface {
	Printf(format string, v ...interface{})
}

// rewriteValues is images.RewriteValues; tests replace it to inject failures.
var rewriteValues = images.RewriteValues

// rewriteLock is images.RewriteLock, replaceable for the same reason.
var rewriteLock = images.RewriteLock

// rewritePlan is what a chart archive is rewritten with. The zero plan
// rewrites nothing.
type rewritePlan struct {
	// proxyHost is the host dependency repositories are pointed at.
	proxyHost string
	// images rewrites image references when set.
	images *images.Options
	// imagesDropped is reported when images is nil because the image
	// rewrite of this chart was dropped.
	imagesDropped []images.Unmapped
}

func (p rewritePlan) active() bool { return p.proxyHost != "" || p.images != nil }

// rewriteResult is what a rewrite changed.
type rewriteResult struct {
	// replace holds the splices of every rewritten entry by its index in the
	// archive. It is stored with the layer, so a blob GET applies the same
	// splices instead of rewriting again, and only the replaced bytes are
	// held, not the files.
	replace map[int][]images.Splice
	// findings are the image references found; appVersions holds the
	// appVersion of every chart directory, to resolve their tags.
	findings    []images.Finding
	appVersions map[string]string
	// values are the findings of values.yaml files, and annotations the
	// images annotation of every Chart.yaml as published and as rewritten.
	values      []images.Finding
	annotations []annotationCheck
	// layouts are what each chart directory tells about its image
	// registries, see composedRegistries.
	layouts map[string]*chartLayout
}

func (r rewriteResult) modified() bool { return len(r.replace) > 0 }

func (r rewriteResult) report() images.Report {
	return images.Resolve(r.findings, func(dir string) string { return r.appVersions[dir] })
}

// rewriteReader yields a rewritten chart archive while the archive it reads
// from streams in.
type rewriteReader struct {
	*io.PipeReader
	src  io.Closer
	done chan struct{}
	// res is valid once Read returned io.EOF.
	res rewriteResult
	err error // valid after Close
}

// rewriteError is a failure of the rewrite itself on an archive that was read
// fine, such as an entry archive/tar reads but cannot write.
type rewriteError struct{ error }

func (e rewriteError) Unwrap() error { return e.error }

// imageError is a chart whose images cannot be rewritten safely. The chart is
// then served with its images unchanged and dropped reported as unmapped.
type imageError struct {
	error
	dropped []images.Unmapped
}

func (e imageError) Unwrap() error { return e.error }

// failed reports whether the rewrite itself failed. Call it after Close.
func (r *rewriteReader) failed() bool {
	var re rewriteError
	return stderrors.As(r.err, &re)
}

// composed returns the composedError the rewrite ended with, if any. Call it
// after Close.
func (r *rewriteReader) composed() (composedError, bool) {
	var ce composedError
	ok := r != nil && stderrors.As(r.err, &ce)
	return ce, ok
}

// imagesFailed returns the failure of the image rewrite, if it failed. Call
// it after Close.
func (r *rewriteReader) imagesFailed() (imageError, bool) {
	var ie imageError
	ok := stderrors.As(r.err, &ie)
	return ie, ok
}

// Close stops the rewrite and returns once it no longer reads src, so a
// caller may inspect what src counted.
func (r *rewriteReader) Close() error {
	r.PipeReader.Close()
	err := r.src.Close()
	<-r.done
	return err
}

// rewriteStream rewrites the chart archive src as it is read. src is read to
// its end, so a hash taken while it streams covers every byte.
func rewriteStream(ctx context.Context, src io.ReadCloser, plan rewritePlan, log Logger) *rewriteReader {
	return streamArchive(src, func(dst io.Writer, src io.Reader) (res rewriteResult, err error) {
		// The rewrite parses untrusted chart content on its own goroutine,
		// where a panic would end the process. The chart is then served as
		// published; a panic in image code is caught by guardImages first.
		defer func() {
			if r := recover(); r != nil {
				log.Printf("panic rewriting a chart: %v\n%s", r, debug.Stack())
				err = rewriteError{fmt.Errorf("panic: %v", r)}
			}
		}()
		return rewriteChart(ctx, dst, src, plan, log)
	})
}

// replayStream substitutes the entries a preparation rewrote. The bytes equal
// the preparation's: an entry's content is built by images.Apply in both, and
// copyArchive compresses the same tar stream to the same bytes however its
// entries were read.
func replayStream(src io.ReadCloser, replace map[int][]images.Splice) *rewriteReader {
	return streamArchive(src, func(dst io.Writer, src io.Reader) (_ rewriteResult, err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("panic replaying a rewritten chart: %v", r)
			}
		}()
		err = copyArchive(dst, src, func(i int, hd *tar.Header, r io.Reader) (io.Reader, int64, error) {
			sp, ok := replace[i]
			if !ok {
				return nil, 0, nil
			}
			data, err := readEntry(hd, r)
			if err != nil {
				return nil, 0, err
			}
			if err := checkSplices(data, sp); err != nil {
				return nil, 0, fmt.Errorf("%s: %w", hd.Name, err)
			}
			out := images.Apply(data, sp)
			return bytes.NewReader(out), int64(len(out)), nil
		})
		return rewriteResult{replace: replace}, err
	})
}

// checkSplices fails splices that do not fit data, which happens only when the
// upstream changed its archive since the preparation. verifyLayer would reject
// the result anyway; failing here keeps images.Apply from panicking.
func checkSplices(data []byte, sp []images.Splice) error {
	pos := 0
	for _, s := range sp {
		if s.Off < pos || s.Len < 0 || s.Off+s.Len > len(data) {
			return stderrors.New("entry does not match its rewritten ranges")
		}
		pos = s.Off + s.Len
	}
	return nil
}

func streamArchive(src io.ReadCloser, rewrite func(io.Writer, io.Reader) (rewriteResult, error)) *rewriteReader {
	pr, pw := io.Pipe()
	r := &rewriteReader{PipeReader: pr, src: src, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		res, err := rewrite(pw, src)
		if err == nil {
			_, err = io.Copy(io.Discard, src)
		}
		r.res, r.err = res, err
		pw.CloseWithError(err)
	}()
	return r
}

// entryEditor returns the content of entry i and its size, or a nil reader
// to copy the entry from r unread.
type entryEditor func(i int, hd *tar.Header, r io.Reader) (io.Reader, int64, error)

// copyArchive copies the chart archive src to dst with the entries edit
// replaces. Entry order and every other header field are kept. The copy is
// always recompressed, which gives the same bytes for the same tar stream.
// Entries without data, such as links, are not edited.
func copyArchive(dst io.Writer, src io.Reader, edit entryEditor) error {
	zr, err := gzip.NewReader(src)
	if err != nil {
		return err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	zw := gzip.NewWriter(dst)
	// compress/flate output depends on where Writes end, and an entry is
	// written whole when edited but in the chunks the upstream's decompressor
	// returns when copied. Fixed-size writes make the output depend on the
	// tar stream alone, so a replay reproduces its preparation.
	bw := &blockWriter{w: zw, buf: make([]byte, 0, 32<<10)}
	tw := tar.NewWriter(bw)
	// io.Copy would allocate a 32 KiB buffer for every entry.
	buf := make([]byte, 32<<10)
	for i := 0; ; i++ {
		hd, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		var data io.Reader = tr
		var content io.Reader
		var size int64
		if !headerOnly(hd.Typeflag) {
			content, size, err = edit(i, hd, tr)
			if err != nil {
				return err
			}
		}
		if content != nil {
			h := *hd
			h.Size = size
			hd = &h
			data = content
		}
		if err := tw.WriteHeader(hd); err != nil {
			// A reader that stopped reading closes the pipe; only a header
			// archive/tar refuses to write is the rewrite's own failure.
			if stderrors.Is(err, io.ErrClosedPipe) {
				return err
			}
			return rewriteError{err}
		}
		if _, err := io.CopyBuffer(tw, data, buf); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := bw.flush(); err != nil {
		return err
	}
	return zw.Close()
}

// headerOnly reports the entry types archive/tar reads and writes without
// data, whatever size their header gives.
func headerOnly(flag byte) bool {
	switch flag {
	case tar.TypeLink, tar.TypeSymlink, tar.TypeChar, tar.TypeBlock, tar.TypeDir, tar.TypeFifo:
		return true
	}
	return false
}

// blockWriter passes what is written to w in writes of exactly cap(buf)
// bytes; flush writes the rest.
type blockWriter struct {
	w   io.Writer
	buf []byte
}

func (b *blockWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if len(b.buf) == 0 && len(p) >= cap(b.buf) {
			if _, err := b.w.Write(p[:cap(b.buf)]); err != nil {
				return 0, err
			}
			p = p[cap(b.buf):]
			continue
		}
		c := copy(b.buf[len(b.buf):cap(b.buf)], p)
		b.buf = b.buf[:len(b.buf)+c]
		p = p[c:]
		if len(b.buf) == cap(b.buf) {
			if err := b.flush(); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

func (b *blockWriter) flush() error {
	if len(b.buf) == 0 {
		return nil
	}
	_, err := b.w.Write(b.buf)
	b.buf = b.buf[:0]
	return err
}

// checkAnnotations fails a chart whose images annotation would no longer list
// the images its rewritten values render, and reports every reference the
// rewrite would have changed as dropped.
func (r rewriteResult) checkAnnotations(ctx context.Context) error {
	var conflicts []string
	seen := map[string]bool{}
	w := &annotationWork{ctx: ctx, what: "checking the images annotations"}
	ix := r.valuesIndex()
	for _, a := range r.annotations {
		if err := ctx.Err(); err != nil {
			return err
		}
		values, err := r.valuesOf(&ix, a.dir, w)
		if err == nil {
			// Each finding is searched for in both texts; an untrusted chart
			// could otherwise make this quadratic in its size.
			err = w.spend(int64(len(values)) * (annotationStepCost + int64(len(a.before)) + int64(len(a.after))))
		}
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			return imageError{error: err, dropped: r.dropped()}
		}
		for _, c := range images.AnnotationConflicts(values, a.before, a.after) {
			if !seen[c] {
				seen[c] = true
				conflicts = append(conflicts, c)
			}
		}
	}
	if len(conflicts) == 0 {
		return nil
	}
	return imageError{
		error:   fmt.Errorf("the images annotation of Chart.yaml cannot be rewritten to match values.yaml for %s", strings.Join(conflicts, ", ")),
		dropped: r.dropped(),
	}
}

// dropped reports every reference the image rewrite would have changed as
// unmapped, for a chart served with its images unchanged.
func (r rewriteResult) dropped() []images.Unmapped {
	rep := r.report()
	dropped := make([]images.Unmapped, 0, len(rep.Rewritten)+len(rep.Unmapped))
	seen := map[string]bool{}
	for _, rw := range rep.Rewritten {
		if !seen[rw.From] {
			seen[rw.From] = true
			dropped = append(dropped, images.Unmapped{From: rw.From, Reason: images.ReasonImagesAnnotation, TagAssumed: rw.TagAssumed, Paths: rw.Paths})
		}
	}
	// The annotation entry that could not be rewritten names the same
	// reference; the reason that applies to it is the one above.
	for _, u := range rep.Unmapped {
		if !seen[u.From] {
			dropped = append(dropped, u)
		}
	}
	return dropped
}

// rewriteChart copies the chart archive src to dst with the dependency
// repositories of the chart's own Chart.yaml pointed at plan.proxyHost (a
// subchart's charts/<x>/Chart.yaml keeps its dependencies), and with the image
// registries of every chart directory's values.yaml, images annotations and
// Images.lock rewritten by plan.images.
func rewriteChart(ctx context.Context, dst io.Writer, src io.Reader, plan rewritePlan, log Logger) (rewriteResult, error) {
	res := rewriteResult{replace: map[int][]images.Splice{}, appVersions: map[string]string{}, layouts: map[string]*chartLayout{}}
	err := copyArchive(dst, src, func(i int, hd *tar.Header, r io.Reader) (io.Reader, int64, error) {
		content, err := rewriteEntry(ctx, &res, i, hd, r, plan, log)
		if content == nil || err != nil {
			return nil, 0, err
		}
		return bytes.NewReader(content), int64(len(content)), nil
	})
	if err == nil && plan.images != nil && (plan.images.Implicit || slices.ContainsFunc(res.values, func(f images.Finding) bool { return f.Coupled })) {
		err = guardImages(log, func() error {
			keys, err := res.composedRegistries(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return err
				}
				return imageError{error: err, dropped: res.dropped()}
			}
			if len(keys) > 0 {
				return composedError{keys: keys}
			}
			return nil
		})
	}
	if err == nil && plan.images != nil {
		err = guardImages(log, func() error { return res.checkAnnotations(ctx) })
	}
	return res, err
}

// guardImages runs image code, which parses untrusted chart content. Its
// panic fails only the image rewrite, so the chart is served with its images
// unchanged rather than without any rewrite.
func guardImages(log Logger, f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic rewriting the images of a chart: %v\n%s", r, debug.Stack())
			err = imageError{error: fmt.Errorf("panic: %v", r)}
		}
	}()
	return f()
}

// rewriteEntry returns the content of entry i, rewritten when plan applies to
// it, or nil for an entry it does not read. The splices are recorded in res.
func rewriteEntry(ctx context.Context, res *rewriteResult, i int, hd *tar.Header, r io.Reader, plan rewritePlan, log Logger) ([]byte, error) {
	top, rel := splitEntry(hd.Name)
	rel = path.Clean(rel)
	dir, file := path.Split(rel)
	dir = path.Clean(dir)
	chartDir := path.Join(top, dir)
	switch {
	case file == "Chart.yaml" && (dir == "." || plan.images != nil && isChartDir(dir)):
		data, err := readEntry(hd, r)
		if err != nil {
			return nil, err
		}
		var splices []images.Splice
		out := data
		if plan.images != nil {
			err := guardImages(log, func() error {
				var found []images.Finding
				var appVersion string
				splices, found, appVersion = images.RewriteChartYAML(ctx, data, chartDir, *plan.images)
				res.recordChartYAML(chartDir, data)
				res.findings = append(res.findings, found...)
				res.appVersions[chartDir] = appVersion
				out = images.Apply(data, splices)
				if err := withinFileLimit(hd.Name, out); err != nil {
					return err
				}
				if err := stillParses(hd.Name, out, splices); err != nil {
					return err
				}
				if before := imagesAnnotation(data); before != "" {
					res.annotations = append(res.annotations, annotationCheck{dir: chartDir, before: before, after: imagesAnnotation(out)})
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
		// The dependency rewrite encodes the whole file again, so it
		// replaces the file; Chart.yaml is small.
		if dir == "." && plan.proxyHost != "" {
			if deps, ok := rewriteDependencies(out, plan.proxyHost, log); ok {
				out = deps
				splices = []images.Splice{{Off: 0, Len: len(data), Repl: string(deps)}}
			}
		}
		if len(splices) > 0 {
			res.replace[i] = splices
		}
		return out, nil
	case file == "values.yaml" && plan.images != nil && isChartDir(dir):
		data, err := readEntry(hd, r)
		if err != nil {
			return nil, err
		}
		var out []byte
		err = guardImages(log, func() (err error) {
			out, err = rewriteValuesEntry(ctx, res, i, hd.Name, chartDir, data, *plan.images)
			return err
		})
		return out, err
	case file == "Images.lock" && plan.images != nil && isChartDir(dir):
		if hd.Size > loader.MaxDecompressedFileSize {
			log.Printf("warning: %s is served with its images unchanged: larger than the maximum file size %d", hd.Name, loader.MaxDecompressedFileSize)
			return nil, nil
		}
		data, err := readEntry(hd, r)
		if err != nil {
			return nil, err
		}
		return rewriteLockEntry(ctx, res, i, hd.Name, chartDir, data, *plan.images, log)
	case plan.images != nil && strings.HasSuffix(file, ".tgz") && path.Base(dir) == "charts" && isChartDir(path.Dir(dir)):
		res.findings = append(res.findings, images.Finding{Dir: chartDir, Base: hd.Name, Reason: images.ReasonNestedArchive})
		// chartDir is the charts directory here; the archive belongs to its parent.
		l := res.layout(path.Dir(chartDir))
		l.nested = append(l.nested, file)
	}
	return nil, nil
}

// rewriteValuesEntry rewrites the images of values.yaml entry i and records
// its splices and findings in res.
func rewriteValuesEntry(ctx context.Context, res *rewriteResult, i int, name, chartDir string, data []byte, opt images.Options) ([]byte, error) {
	splices, found, layout, err := rewriteValues(ctx, data, chartDir, opt)
	if err != nil {
		// A file Helm cannot load either makes the chart invalid however its
		// images are handled; serving it without them would fail the same way.
		var values map[string]any
		if yaml.Unmarshal(data, &values) != nil {
			return data, nil
		}
		return nil, imageError{error: fmt.Errorf("%s: %w", name, err)}
	}
	res.findings = append(res.findings, found...)
	res.values = append(res.values, found...)
	res.layout(chartDir).values = layout
	if len(splices) == 0 {
		return data, nil
	}
	out := images.Apply(data, splices)
	if err := withinFileLimit(name, out); err != nil {
		return nil, err
	}
	if err := stillParses(name, out, splices); err != nil {
		return nil, err
	}
	res.replace[i] = splices
	return out, nil
}

// rewriteLockEntry rewrites the images of Images.lock entry i and records its
// splices and findings in res. Helm does not read the file, so one that cannot
// be rewritten is served as published and costs the chart nothing else.
func rewriteLockEntry(ctx context.Context, res *rewriteResult, i int, name, chartDir string, data []byte, opt images.Options, log Logger) ([]byte, error) {
	var splices []images.Splice
	var found []images.Finding
	out := data
	err := guardImages(log, func() (err error) {
		if splices, found, err = rewriteLock(ctx, data, chartDir, opt); err != nil {
			return err
		}
		out = images.Apply(data, splices)
		if err := withinFileLimit(name, out); err != nil {
			return err
		}
		return stillParses(name, out, splices)
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		log.Printf("warning: %s is served with its images unchanged: %v", name, err)
		return data, nil
	}
	res.findings = append(res.findings, found...)
	if len(splices) > 0 {
		res.replace[i] = splices
	}
	return out, nil
}

// withinFileLimit fails a file the image rewrite made larger than Helm's
// per-file limit, so the chart is served with its images unchanged.
func withinFileLimit(name string, out []byte) error {
	if int64(len(out)) > loader.MaxDecompressedFileSize {
		return imageError{error: fmt.Errorf("%s is larger than the maximum file size %d after rewriting", name, loader.MaxDecompressedFileSize)}
	}
	return nil
}

// imagesAnnotation returns the annotation Bitnami's
// common.errors.insecureImages reads, as Helm loads it.
func imagesAnnotation(chartYAML []byte) string {
	var md struct {
		Annotations map[string]string `json:"annotations"`
	}
	if yaml.Unmarshal(chartYAML, &md) != nil {
		return ""
	}
	return md.Annotations["images"]
}

// stillParses checks a file the image rewrite changed with the YAML parser
// Helm loads it with. A target the validation missed must not turn a chart
// Helm accepts into one it rejects; the chart is then served with its images
// unchanged.
func stillParses(name string, out []byte, splices []images.Splice) error {
	if len(splices) == 0 {
		return nil
	}
	var v any
	if err := yaml.Unmarshal(out, &v); err != nil {
		return imageError{error: fmt.Errorf("%s no longer parses after rewriting its images: %w", name, err)}
	}
	return nil
}

// isChartDir reports whether dir, relative to the chart's top directory, is
// the chart itself (".") or a subchart directory: charts/<x>[/charts/<y>...].
func isChartDir(dir string) bool {
	if dir == "." {
		return true
	}
	parts := strings.Split(dir, "/")
	if len(parts)%2 != 0 {
		return false
	}
	for i := 0; i < len(parts); i += 2 {
		if parts[i] != "charts" || parts[i+1] == "" || parts[i+1] == "." || parts[i+1] == ".." {
			return false
		}
	}
	return true
}

func readEntry(hd *tar.Header, r io.Reader) ([]byte, error) {
	if hd.Size > loader.MaxDecompressedFileSize {
		return nil, fmt.Errorf("%s is larger than the maximum file size %d", hd.Name, loader.MaxDecompressedFileSize)
	}
	return io.ReadAll(r)
}

// rewriteDependencies points the dependency repositories of a Chart.yaml at
// proxyHost and reports false when there is nothing to rewrite. A Chart.yaml
// that does not parse is left to readChartMetadata, which rejects the chart.
func rewriteDependencies(data []byte, proxyHost string, log Logger) ([]byte, bool) {
	var md chart.Metadata
	if err := yaml.Unmarshal(data, &md); err != nil {
		return nil, false
	}
	modified := false
	for _, dep := range md.Dependencies {
		if dep == nil || !shouldRewriteURL(dep.Repository) {
			continue
		}
		newURL, wasOCI, err := rewriteDependencyURL(dep.Repository, proxyHost)
		if err != nil {
			log.Printf("warning: failed to rewrite dependency %s URL %s: %v", dep.Name, dep.Repository, err)
			continue
		}
		if wasOCI {
			log.Printf("debug: rewriting OCI dependency %s URL %s (proxy may not support OCI-to-OCI proxying yet)", dep.Name, dep.Repository)
		}
		dep.Repository = newURL
		modified = true
	}
	if !modified {
		return nil, false
	}
	out, err := yaml.Marshal(&md)
	return out, err == nil
}

// rewriteDependencyURL transforms a dependency repository URL to go through the proxy.
// Returns (newURL, wasOCI, error) where wasOCI indicates if the original was an OCI URL.
//
// Transformation: https://<host>/<path> -> oci://<proxy-host>/<host>/<path>
func rewriteDependencyURL(originalURL string, proxyHost string) (string, bool, error) {
	if originalURL == "" {
		return "", false, fmt.Errorf("empty URL")
	}

	parsed, err := url.Parse(originalURL)
	if err != nil {
		return "", false, fmt.Errorf("failed to parse URL: %w", err)
	}

	wasOCI := false
	var host, path string

	switch parsed.Scheme {
	case "https", "http":
		host = parsed.Host
		path = strings.TrimPrefix(parsed.Path, "/")
	case "oci":
		wasOCI = true
		host = parsed.Host
		path = strings.TrimPrefix(parsed.Path, "/")
	default:
		return "", false, fmt.Errorf("unsupported scheme: %s", parsed.Scheme)
	}

	// Build new URL: oci://<proxy-host>/<original-host>/<path>
	var newURL string
	if path != "" {
		newURL = fmt.Sprintf("oci://%s/%s/%s", proxyHost, host, path)
	} else {
		newURL = fmt.Sprintf("oci://%s/%s", proxyHost, host)
	}

	return newURL, wasOCI, nil
}

// shouldRewriteURL returns true if the repository URL should be rewritten.
// URLs that should NOT be rewritten:
// - Empty URLs
// - file:// URLs (local dependencies)
// - @alias or alias: references (Helm repo aliases)
func shouldRewriteURL(repoURL string) bool {
	if repoURL == "" {
		return false
	}

	// Check for Helm repo alias references
	if strings.HasPrefix(repoURL, "@") || strings.HasPrefix(repoURL, "alias:") {
		return false
	}

	// Check for file:// URLs
	if strings.HasPrefix(repoURL, "file://") || strings.HasPrefix(repoURL, "file:") {
		return false
	}

	return true
}

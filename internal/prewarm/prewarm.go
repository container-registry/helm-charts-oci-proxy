// Package prewarm requests rewritten images through their pull-through cache
// in the background, so the cache holds them before the first install.
package prewarm

import (
	"bytes"
	"context"
	"errors"
	"expvar"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

var (
	prewarmRequests = expvar.NewInt("prewarm_requests")
	prewarmFailures = expvar.NewInt("prewarm_failures")
	prewarmDropped  = expvar.NewInt("prewarm_dropped")
)

const (
	// prewarmQueue bounds the references waiting for a worker.
	prewarmQueue = 1024
	// prewarmTimeout bounds the work for one reference, blobs included.
	prewarmTimeout = 10 * time.Minute
	// warmedFor is how long a warmed reference is not requested again.
	warmedFor = 10 * time.Minute
	// maxWarmed bounds the set of recently warmed references.
	maxWarmed = 10000
)

// Reference selects what is requested for an image reference that carries
// both a tag and a digest. A reference with only one of them is requested by
// that one.
type Reference string

const (
	ReferenceTag Reference = "tag"
	// ReferenceDigest requests what a container runtime pulls; after the tag
	// moved, the tag names another image.
	ReferenceDigest Reference = "digest"
	ReferenceBoth   Reference = "both"
)

// ParseReference accepts exactly tag, digest or both.
func ParseReference(s string) (Reference, error) {
	switch r := Reference(s); r {
	case ReferenceTag, ReferenceDigest, ReferenceBoth:
		return r, nil
	}
	return "", fmt.Errorf("must be one of tag, digest, both, got %q", s)
}

type Config struct {
	Concurrency int
	// Blobs also requests the config and layer blobs of every image.
	Blobs bool
	// Reference applies to references with a tag and a digest; empty means
	// ReferenceDigest.
	Reference Reference
	// Platforms limits which platform manifests of an index are requested;
	// empty means all.
	Platforms []Platform
	// SkipDisabled leaves out images of components that are switched off.
	SkipDisabled bool
	// Registry returns how to reach a target registry host; nil means
	// anonymously over HTTPS.
	Registry func(host string) Access
	Log      interface{ Printf(string, ...any) }
}

// Access is how a target registry host is reached.
type Access struct {
	Auth authn.Authenticator
	// Insecure allows plain HTTP.
	Insecure bool
	// SameHost keeps credentials from leaving the registry host. Without it
	// they also go to the token service the registry names.
	SameHost bool
}

// Prewarmer requests rewritten images through their targets in the
// background. Its workers stop with the context it was started with.
type Prewarmer struct {
	cfg   Config
	queue chan images.Rewritten

	mu      sync.Mutex
	pending map[string]bool
	warmed  map[string]time.Time
}

// New starts cfg.Concurrency workers that stop with ctx.
func New(ctx context.Context, cfg Config) *Prewarmer {
	if cfg.Reference == "" {
		cfg.Reference = ReferenceDigest
	}
	if cfg.Registry == nil {
		cfg.Registry = func(string) Access { return Access{Auth: authn.Anonymous} }
	}
	p := &Prewarmer{
		cfg: cfg, queue: make(chan images.Rewritten, prewarmQueue),
		pending: map[string]bool{}, warmed: map[string]time.Time{},
	}
	for range max(cfg.Concurrency, 1) {
		go p.work(ctx)
	}
	return p
}

// Enqueue queues references that are not partial, left out by SkipDisabled,
// queued or recently warmed already. It never blocks; a reference that does
// not fit is dropped and counted.
func (p *Prewarmer) Enqueue(refs []images.Rewritten) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for _, r := range refs {
		if r.Partial || p.cfg.SkipDisabled && r.Disabled || p.pending[r.To] || now.Sub(p.warmed[r.To]) < warmedFor {
			continue
		}
		select {
		case p.queue <- r:
			p.pending[r.To] = true
		default:
			prewarmDropped.Add(1)
		}
	}
}

func (p *Prewarmer) work(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-p.queue:
			prewarmRequests.Add(1)
			wctx, cancel := context.WithTimeout(ctx, prewarmTimeout)
			err := p.warm(wctx, r)
			cancel()
			if err != nil {
				prewarmFailures.Add(1)
				host, _, _ := strings.Cut(r.To, "/")
				p.cfg.Log.Printf("warning: pre-warming %s failed: %s", r.To, redact(err.Error(), p.cfg.Registry(host).Auth))
			}
			p.done(r.To, err == nil)
		}
	}
}

// done ends the work on key. Only a warmed key is held back for warmedFor; a
// failed one is tried again by the next Enqueue that names it.
func (p *Prewarmer) done(key string, warmed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.pending, key)
	if !warmed {
		return
	}
	now := time.Now()
	if len(p.warmed) >= maxWarmed {
		for k, t := range p.warmed {
			if now.Sub(t) >= warmedFor {
				delete(p.warmed, k)
			}
		}
		if len(p.warmed) >= maxWarmed {
			clear(p.warmed)
		}
	}
	p.warmed[key] = now
}

// warmRefs lists the references requested for a rewritten image, following
// mode when it has both a tag and a digest. One with neither is requested as
// latest, which is what a container runtime pulls for it.
func warmRefs(to string, mode Reference) []string {
	repo, tag, digest := images.SplitReference(to)
	switch {
	case tag != "" && digest != "":
		switch mode {
		case ReferenceTag:
			return []string{repo + ":" + tag}
		case ReferenceBoth:
			return []string{repo + ":" + tag, repo + "@" + digest}
		}
		return []string{repo + "@" + digest}
	case tag != "":
		return []string{repo + ":" + tag}
	case digest != "":
		return []string{repo + "@" + digest}
	}
	return []string{repo + ":latest"}
}

// alternativeTag returns the other spelling of a version tag, with or without
// a leading "v", and "" for a tag that is no version.
func alternativeTag(tag string) string {
	digit := func(s string) bool { return s != "" && s[0] >= '0' && s[0] <= '9' }
	switch {
	case digit(tag):
		return "v" + tag
	case strings.HasPrefix(tag, "v") && digit(tag[1:]):
		return tag[1:]
	}
	return ""
}

// missingTag reports whether err is the registry's 404 for the manifest of
// ref itself, not for its ping, its token service or anything ref refers to.
func missingTag(err error, ref name.Reference) bool {
	var te *transport.Error
	return errors.As(err, &te) && te.StatusCode == http.StatusNotFound &&
		te.Request != nil && strings.HasSuffix(te.Request.URL.Path, "/manifests/"+ref.Identifier())
}

func (p *Prewarmer) warm(ctx context.Context, r images.Rewritten) error {
	refs := warmRefs(r.To, p.cfg.Reference)
	host, _, _ := strings.Cut(refs[0], "/")
	access := p.cfg.Registry(host)
	var opts []name.Option
	if access.Insecure {
		opts = append(opts, name.Insecure)
	}
	// One puller per rewritten image: it shares the token handshake between
	// its references, the index, its platform manifests and blobs, and is
	// dropped afterwards, as a long-lived puller keeps every repository it saw.
	rt := remote.DefaultTransport
	if access.SameHost {
		rt = sameHostTransport{host: host, next: rt}
	}
	puller, err := remote.NewPuller(remote.WithTransport(newThrottleTransport(rt)), remote.WithRetryStatusCodes(retryStatusCodes...),
		remote.WithAuth(access.Auth), remote.WithUserAgent("helm-charts-oci-proxy"))
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range refs {
		ref, err := name.ParseReference(s, opts...)
		if err == nil {
			err = p.warmRef(ctx, puller, ref)
		}
		// Templates render appVersion as is or with a "v" added or removed.
		if r.TagAssumed && ref != nil && missingTag(err, ref) {
			err = fmt.Errorf("%w (the tag is assumed from appVersion)", err)
			if alt := alternativeTag(ref.Identifier()); alt != "" {
				other := ref.Context().Tag(alt)
				if aerr := p.warmRef(ctx, puller, other); aerr != nil {
					err = errors.Join(err, fmt.Errorf("%s: %w", other, aerr))
				} else {
					err = nil
				}
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s, err))
		}
	}
	return errors.Join(errs...)
}

func (p *Prewarmer) warmRef(ctx context.Context, puller *remote.Puller, ref name.Reference) error {
	desc, err := puller.Get(ctx, ref)
	if err != nil {
		return err
	}
	return p.warmDesc(ctx, puller, ref.Context(), desc, map[string]bool{}, 0)
}

// maxIndexDepth bounds nested image indexes, which the OCI spec allows.
const maxIndexDepth = 4

// warmDesc warms the platform manifests of an index, also inside nested
// indexes, and the blobs of an image manifest.
func (p *Prewarmer) warmDesc(ctx context.Context, puller *remote.Puller, repo name.Repository, desc *remote.Descriptor, seen map[string]bool, depth int) error {
	if !desc.MediaType.IsIndex() {
		return p.blobs(ctx, puller, repo, desc)
	}
	if depth >= maxIndexDepth {
		return fmt.Errorf("image indexes nested deeper than %d", maxIndexDepth)
	}
	idx, err := v1.ParseIndexManifest(bytes.NewReader(desc.Manifest))
	if err != nil {
		return err
	}
	var errs []error
	skipped, matched := 0, false
	for _, m := range idx.Manifests {
		if !m.MediaType.IsImage() && !m.MediaType.IsIndex() {
			continue
		}
		if !p.wants(m.Platform) {
			skipped++
			continue
		}
		matched = true
		if seen[m.Digest.String()] {
			continue
		}
		seen[m.Digest.String()] = true
		child, err := puller.Get(ctx, repo.Digest(m.Digest.String()))
		if err == nil {
			err = p.warmDesc(ctx, puller, repo, child, seen, depth+1)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("platform %s: %w", m.Digest, err))
			// Every remaining request would fail the same way.
			if ctx.Err() != nil {
				break
			}
		}
	}
	if skipped > 0 && !matched {
		return fmt.Errorf("none of its %d platforms is %s", skipped, platformList(p.cfg.Platforms))
	}
	return errors.Join(errs...)
}

// blobs requests the config and layers of an image manifest when blobs are
// pre-warmed, reading each to its end so the cache stores it.
func (p *Prewarmer) blobs(ctx context.Context, puller *remote.Puller, repo name.Repository, desc *remote.Descriptor) error {
	if !p.cfg.Blobs || !desc.MediaType.IsImage() {
		return nil
	}
	m, err := v1.ParseManifest(bytes.NewReader(desc.Manifest))
	if err != nil {
		return err
	}
	for _, b := range append([]v1.Descriptor{m.Config}, m.Layers...) {
		l, err := puller.Layer(ctx, repo.Digest(b.Digest.String()))
		if err != nil {
			return err
		}
		rc, err := l.Compressed()
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

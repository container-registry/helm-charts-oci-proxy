package manifest

import (
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
)

// DefaultPrepareConcurrency is used when Config.PrepareConcurrency is zero.
const DefaultPrepareConcurrency = 4

// DefaultCacheTTL is used when Config.CacheTTL is zero.
const DefaultCacheTTL = time.Minute

type Config struct {
	Debug bool
	// CacheTTL is how long a prepared version is served before it is
	// prepared again. Zero means the default.
	CacheTTL           time.Duration
	IndexCacheTTL      time.Duration
	IndexCacheMaxCost  int64 // ristretto MaxCost of the index cache
	IndexErrorCacheTTL time.Duration
	// PrepareConcurrency bounds chart preparations running at once. Zero means
	// the default.
	PrepareConcurrency int

	// AllowPrivateNetworks permits upstream downloads from private, loopback,
	// and link-local addresses (e.g. proxying an internal chart repository).
	// Off by default as an SSRF guard.
	AllowPrivateNetworks bool

	// RewriteDependencies enables rewriting of chart dependency URLs to point
	// through the proxy. It applies to every request: prepared charts are shared
	// by all clients, so no request may choose it.
	RewriteDependencies bool
	// ProxyHost is the hostname used for rewritten dependency URLs. Rewriting
	// is off while it is empty.
	ProxyHost string

	// Images enables image rewriting when set. Like RewriteDependencies it
	// applies to every request.
	Images *ImageConfig
}

// ImageConfig configures image rewriting.
type ImageConfig struct {
	// Source yields the mapping in effect when a chart is prepared.
	Source images.Source
	// Implicit rewrites references without a registry as docker.io.
	Implicit bool
	// Prewarm, when set, is handed the rewritten references of a prepared
	// chart version when they differ from its previous preparation, so a
	// reference it dropped is offered again only after the result changes.
	// It must not block.
	Prewarm interface{ Enqueue([]images.Rewritten) }
	// Provision, when set, is handed the references without a mapping. It
	// must not block.
	Provision interface{ Provision([]images.Unmapped) }
}

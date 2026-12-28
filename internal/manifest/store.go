package manifest

import (
	"expvar"
	"slices"
	"strings"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/errors"
	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/opencontainers/go-digest"
)

// record is everything kept for one chart version: its manifest, the config
// blob and where the layer comes from. It is stored under the version and the
// manifest digest. A failed preparation is a record with err set, so a sweep
// over a missing version reaches the upstream once per INDEX_ERROR_CACHE_TTL.
type record struct {
	manifest []byte
	digest   string
	config   *blob
	layer    *blob
	err      *errors.RegError
	// A manifest is served until the first cleanup after expires; a failure
	// is ignored from expires on.
	expires time.Time
	// retry delays preparing an expired version again after a refresh that
	// failed; until then the expired record is served. Guarded by Manifests.mu.
	retry time.Time
}

type blob struct {
	digest digest.Digest
	size   int64
	data   []byte // the config
	// Versions of a repository that publish the same tarball share one layer,
	// so every URL that served it is tried. Guarded by Manifests.mu.
	urls []string
	// replace holds the splices the layer applies to the upstream's archive
	// entries, by entry index; nil serves the upstream bytes. source is the
	// digest of the upstream bytes they apply to.
	replace map[int][]images.Splice
	source  digest.Digest
}

// maxFailures bounds the keys that hold a failure. A failure that does not fit
// is not cached; a manifest always is, because its blobs are served from it.
const maxFailures = 16384

// expireInterval spaces the scans insert runs while failures are at the bound,
// so a sweep of missing versions does not scan every record on each insert.
const expireInterval = time.Second

var recordExpireScans = expvar.NewInt("record_expire_scans")

func (m *Manifests) lookup(repo, ref string) *record {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r := m.records[repo][ref]
	if r != nil && r.err != nil && time.Now().After(r.expires) {
		return nil
	}
	return r
}

func (m *Manifests) insert(repo string, r *record, refs ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.err != nil && m.failures+len(refs) > maxFailures {
		if now := time.Now(); now.After(m.nextExpire) {
			m.nextExpire = now.Add(expireInterval)
			m.expire(now)
		}
		if m.failures+len(refs) > maxFailures {
			return
		}
	}
	entries := m.records[repo]
	if entries == nil {
		entries = map[string]*record{}
		m.records[repo] = entries
	}
	if r.layer != nil {
		for _, o := range entries {
			if o.layer != nil && o.layer.digest == r.layer.digest && o.layer.source == r.layer.source {
				for _, u := range r.layer.urls {
					if !slices.Contains(o.layer.urls, u) {
						o.layer.urls = append(o.layer.urls, u)
					}
				}
				r.layer = o.layer
				break
			}
		}
	}
	for _, ref := range refs {
		old := entries[ref]
		// A concurrent preparation can store the chart under a digest that
		// another one just failed to resolve; the failure must not hide it.
		// An expired version is prepared again, so its failure is kept.
		if r.err != nil && old != nil && old.err == nil &&
			(strings.HasPrefix(ref, string(digest.SHA256)+":") || !time.Now().After(old.expires)) {
			continue
		}
		if old != nil && old.err != nil {
			m.failures--
		}
		if r.err != nil {
			m.failures++
		}
		entries[ref] = r
	}
}

// deferRetry keeps the expired record of ref served for INDEX_ERROR_CACHE_TTL
// after preparing it again failed, and reports whether there is one.
func (m *Manifests) deferRetry(repo, ref string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[repo][ref]
	if r == nil || r.err != nil {
		return false
	}
	r.retry = time.Now().Add(m.config.IndexErrorCacheTTL)
	return true
}

func (m *Manifests) fail(repo, ref string, err *errors.RegError) {
	if m.config.IndexErrorCacheTTL <= 0 {
		return
	}
	m.insert(repo, &record{err: err, expires: time.Now().Add(m.config.IndexErrorCacheTTL)}, ref)
}

// m.mu must be held.
func (m *Manifests) expire(now time.Time) {
	recordExpireScans.Add(1)
	for repo, entries := range m.records {
		for ref, r := range entries {
			if now.After(r.expires) {
				delete(entries, ref)
				if r.err != nil {
					m.failures--
				}
			}
		}
		if len(entries) == 0 {
			delete(m.records, repo)
		}
	}
}

func (m *Manifests) cleanup() {
	if m.config.Debug {
		m.log.Println("cleanup cycle")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expire(time.Now())
}

func (m *Manifests) names(repo string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []string
	for ref, r := range m.records[repo] {
		if r.err == nil {
			out = append(out, ref)
		}
	}
	return out
}

func hasManifest(entries map[string]*record) bool {
	for _, r := range entries {
		if r.err == nil {
			return true
		}
	}
	return false
}

// Only repo's records are searched, so a blob is served under the repository
// whose manifest references it.
func (m *Manifests) findBlob(repo string, d digest.Digest) (blob, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, r := range m.records[repo] {
		for _, b := range []*blob{r.config, r.layer} {
			if b != nil && b.digest == d {
				c := *b
				c.urls = slices.Clone(b.urls)
				return c, true
			}
		}
	}
	return blob{}, false
}

func (m *Manifests) demote(repo string, d digest.Digest, url string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.records[repo] {
		if r.layer != nil && r.layer.digest == d {
			if i := slices.Index(r.layer.urls, url); i >= 0 {
				r.layer.urls = append(slices.Delete(r.layer.urls, i, i+1), url)
			}
			return
		}
	}
}

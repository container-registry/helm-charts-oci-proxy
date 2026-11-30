package harbor

import (
	"context"
	"expvar"
	"sync"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"golang.org/x/sync/singleflight"
)

var mappingErrors = expvar.NewInt("harbor_mapping_errors")

// fetchTimeout bounds one read of the mapping; a chart preparation waits for it.
const fetchTimeout = 15 * time.Second

// Logger is the subset of the proxy's logger used here.
type Logger interface {
	Printf(format string, v ...any)
}

// Source is the image mapping read from Harbor, cached for a TTL. A failed
// read is counted and answered with the last mapping read successfully, or
// with none; the failure is cached for the TTL too, so a Harbor outage costs
// one request per TTL, not one per chart.
type Source struct {
	c   *Client
	ttl time.Duration
	log Logger
	sf  singleflight.Group

	mu       sync.Mutex
	current  *images.Mapping
	lastGood *images.Mapping
	fetched  time.Time
	// gen counts Invalidate calls, so a read that was in flight during one
	// is not cached as fresh.
	gen uint64
}

func NewSource(c *Client, ttl time.Duration, log Logger) *Source {
	return &Source{c: c, ttl: ttl, log: log}
}

func (s *Source) Mapping(ctx context.Context) *images.Mapping {
	if cur, ok := s.fresh(); ok {
		return cur
	}
	v, _, _ := s.sf.Do("mapping", func() (any, error) {
		// A caller that missed just before an earlier flight finished.
		if cur, ok := s.fresh(); ok {
			return cur, nil
		}
		s.mu.Lock()
		gen := s.gen
		s.mu.Unlock()
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
		defer cancel()
		m, err := s.c.ProxyCaches(fctx)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.gen == gen {
			s.fetched = time.Now()
		}
		if err != nil {
			mappingErrors.Add(1)
			s.log.Printf("warning: cannot read the image mapping from Harbor %s, using the last one read: %v", s.c.Host(), err)
			s.current = s.lastGood
		} else {
			s.current = images.NewMapping(m)
			s.lastGood = s.current
		}
		return s.current, nil
	})
	snap, _ := v.(*images.Mapping)
	return snap
}

func (s *Source) fresh() (*images.Mapping, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current, !s.fetched.IsZero() && time.Since(s.fetched) < s.ttl
}

// Invalidate makes the next Mapping call read Harbor again.
func (s *Source) Invalidate() {
	s.mu.Lock()
	s.gen++
	s.fetched = time.Time{}
	s.mu.Unlock()
}

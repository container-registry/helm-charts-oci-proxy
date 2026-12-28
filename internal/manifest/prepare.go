package manifest

import (
	"context"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/errors"
	"github.com/opencontainers/go-digest"
)

// prepareTimeout bounds one shared chart preparation. The work is detached from
// the first caller's request, because every concurrent caller of the same
// version waits for it and the result is cached for all of them.
const prepareTimeout = 2 * time.Minute

func (m *Manifests) manifest(ctx context.Context, repo, target string) (*record, *errors.RegError) {
	if r := m.current(repo, target); r != nil {
		return r, nil
	}
	if err := m.prepare(ctx, repo, target); err != nil {
		if r := m.lookup(repo, target); r != nil && r.err == nil && !gone(err) {
			return r, nil
		}
		return nil, err
	}
	// The flight just stored the record; with a short MANIFEST_CACHE_TTL it
	// may already have expired, and preparing again would never end.
	if r := m.lookup(repo, target); r != nil && r.err == nil {
		return r, nil
	}
	return nil, resultNotFound(repo, target)
}

// current returns the prepared record of ref. A version whose record expired
// is prepared again, so a changed upstream or image mapping reaches it after
// MANIFEST_CACHE_TTL. If that fails other than with 404 or 403, the expired
// record is served until the cleanup removes it, and the version is prepared
// again only after INDEX_ERROR_CACHE_TTL. A manifest digest resolves until the
// cleanup after it expired, so a client that resolved the version just before
// still gets it.
func (m *Manifests) current(repo, ref string) *record {
	r := m.lookup(repo, ref)
	if r == nil || r.err != nil {
		return nil
	}
	if strings.HasPrefix(ref, string(digest.SHA256)+":") {
		return r
	}
	now := time.Now()
	m.mu.RLock()
	retry := r.retry
	m.mu.RUnlock()
	if now.After(r.expires) && !now.Before(retry) {
		return nil
	}
	return r
}

// gone reports a failure that says the upstream no longer has the version, so
// an expired record of it must not be served.
func gone(err *errors.RegError) bool {
	return err.Status == http.StatusNotFound || err.Status == http.StatusForbidden
}

// prepare runs prepareChart once per (repo, reference), however many requests
// ask for it at the same time, and at most PrepareConcurrency at once because
// each one holds an upstream connection.
func (m *Manifests) prepare(ctx context.Context, repo, reference string) *errors.RegError {
	if rerr := m.failed(repo, reference); rerr != nil {
		return rerr
	}
	ch := m.prepares.DoChan(repo+"\x00"+reference, func() (_ interface{}, err error) {
		// singleflight re-panics on a new goroutine, where nothing can recover
		// it and the whole process would exit.
		defer func() {
			if r := recover(); r != nil {
				m.log.Printf("panic preparing %s %s: %v\n%s", repo, reference, r, debug.Stack())
				err = errors.RegErrInternal(fmt.Errorf("preparing %s %s failed", repo, reference))
			}
		}()
		// A caller that missed just before an earlier flight finished.
		if m.prepared(repo, reference, true) {
			return nil, nil
		}
		if rerr := m.failed(repo, reference); rerr != nil {
			return nil, rerr
		}
		workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), prepareTimeout)
		defer cancel()
		select {
		case m.slots <- struct{}{}:
			defer func() { <-m.slots }()
		case <-workCtx.Done():
			return nil, &errors.RegError{
				Status:  http.StatusServiceUnavailable,
				Code:    "UNAVAILABLE",
				Message: fmt.Sprintf("too many chart preparations in progress for %s %s", repo, reference),
			}
		}
		rerr := m.prepareChart(workCtx, repo, reference)
		// A version constraint such as 1.0 is stored under the version it
		// resolved to; without caching the 404, every request would repeat the
		// download. What the flight stored counts even if it expired since.
		if rerr == nil && !m.prepared(repo, reference, false) {
			rerr = resultNotFound(repo, reference)
		}
		if rerr != nil {
			if gone(rerr) {
				m.fail(repo, reference, rerr)
			} else if m.deferRetry(repo, reference) {
				m.log.Printf("warning: serving the expired %s %s, preparing it again failed: %v", repo, reference, rerr)
			}
			return nil, rerr
		}
		return nil, nil
	})
	select {
	case res := <-ch:
		if res.Err == nil {
			return nil
		}
		if rerr, ok := res.Err.(*errors.RegError); ok {
			return rerr
		}
		return errors.RegErrInternal(res.Err)
	case <-ctx.Done():
		// nginx's code for a client that went away; it is only ever logged.
		return &errors.RegError{Status: 499, Code: "CLIENT_CLOSED_REQUEST", Message: ctx.Err().Error()}
	}
}

// prepared reports whether a record is stored for reference; with expiry, an
// expired one does not count.
func (m *Manifests) prepared(repo, reference string, expiry bool) bool {
	if reference == "" {
		return len(m.names(repo)) > 0
	}
	if expiry {
		return m.current(repo, reference) != nil
	}
	r := m.lookup(repo, reference)
	return r != nil && r.err == nil
}

func (m *Manifests) failed(repo, reference string) *errors.RegError {
	if r := m.lookup(repo, reference); r != nil {
		return r.err
	}
	return nil
}

func resultNotFound(repo, target string) *errors.RegError {
	return &errors.RegError{
		Status:  http.StatusNotFound,
		Code:    "MANIFEST_UNKNOWN",
		Message: fmt.Sprintf("Chart prepare's result not found: %v, %v", repo, target),
	}
}

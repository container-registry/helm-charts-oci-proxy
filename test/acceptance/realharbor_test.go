//go:build acceptance

package acceptance

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

const (
	pathProjects   = "/api/v2.0/projects"
	pathRegistries = "/api/v2.0/registries"
)

// sharedHarbor stands between a scenario and a real Harbor other people use
// too. An existing proxy cache for quay.io would win over the scenario's own
// and get its pre-warmed images, so existing ones are shown as ordinary
// projects. They keep their place in the lists, as paging depends on it.
type sharedHarbor struct {
	rp *httputil.ReverseProxy

	mu sync.Mutex
	// existing and created hold "projects/<name>" and "registries/<name>".
	existing map[string]bool
	created  []string
}

func newSharedHarbor(base string) (*sharedHarbor, error) {
	target, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	s := &sharedHarbor{}
	s.rp = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			// The transport then decompresses, so modify sees plain JSON.
			r.Out.Header.Del("Accept-Encoding")
		},
		ModifyResponse: s.modify,
	}
	return s, nil
}

func (s *sharedHarbor) setExisting(names map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.existing = names
}

func (s *sharedHarbor) exists(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.existing[key]
}

func (s *sharedHarbor) createdNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.created...)
}

func (s *sharedHarbor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	kind := strings.TrimPrefix(r.URL.Path, "/api/v2.0/")
	if r.Method != http.MethodPost || (r.URL.Path != pathProjects && r.URL.Path != pathRegistries) {
		s.rp.ServeHTTP(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var in struct {
		Name        string `json:"name"`
		ProjectName string `json:"project_name"`
	}
	_ = json.Unmarshal(body, &in)
	rec := &statusRecorder{ResponseWriter: w}
	s.rp.ServeHTTP(rec, r)
	if rec.status == http.StatusCreated {
		s.mu.Lock()
		s.created = append(s.created, kind+"/"+in.Name+in.ProjectName)
		s.mu.Unlock()
	}
}

func (s *sharedHarbor) modify(resp *http.Response) error {
	path := resp.Request.URL.Path
	if resp.Request.Method != http.MethodGet || resp.StatusCode != http.StatusOK ||
		(path != pathProjects && path != pathRegistries) {
		return nil
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	resp.Body.Close()
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	kind := strings.TrimPrefix(path, "/api/v2.0/")
	s.mu.Lock()
	for _, it := range items {
		name, _ := it["name"].(string)
		if !s.existing[kind+"/"+name] {
			continue
		}
		if path == pathProjects {
			it["registry_id"] = 0
		} else {
			it["url"] = ""
		}
	}
	s.mu.Unlock()
	out, err := json.Marshal(items)
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
	return nil
}

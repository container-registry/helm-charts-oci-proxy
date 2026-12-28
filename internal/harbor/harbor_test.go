package harbor

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
)

// fakeAPI serves paged /projects and /registries, caps page_size at 100 like
// Harbor, and accepts POSTs with 409 on duplicate names.
type fakeAPI struct {
	mu         sync.Mutex
	projects   []map[string]any
	registries []map[string]any
	down       atomic.Bool
	gets       atomic.Int32
	posts      []string
	// onGet, when set, runs before a list request is answered.
	onGet func(path string)
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.down.Load() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	if u, p, ok := r.BasicAuth(); !ok || u != "robot$x" || p != "secret" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodGet && f.onGet != nil {
		f.onGet(r.URL.Path)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var items *[]map[string]any
	switch r.URL.Path {
	case "/api/v2.0/projects":
		items = &f.projects
	case "/api/v2.0/registries":
		items = &f.registries
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b, _ := json.Marshal(body)
		f.posts = append(f.posts, r.URL.Path+" "+string(b))
		name := fmt.Sprint(body["name"])
		if r.URL.Path == "/api/v2.0/projects" {
			name = fmt.Sprint(body["project_name"])
		}
		if msg := harborNameError(r.URL.Path, name); msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		// Harbor's googlegcr adapter reports Unhealthy without a credential,
		// and creating an unhealthy endpoint fails.
		if r.URL.Path == "/api/v2.0/registries" && body["type"] == "google-gcr" && body["credential"] == nil {
			http.Error(w, "the registry is unhealthy", http.StatusBadRequest)
			return
		}
		for _, it := range *items {
			if it["name"] == name {
				http.Error(w, "exists", http.StatusConflict)
				return
			}
		}
		body["name"] = name
		body["id"] = len(*items) + 1
		body["project_id"] = len(*items) + 1
		*items = append(*items, body)
		w.WriteHeader(http.StatusCreated)
		return
	}
	f.gets.Add(1)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if page < 1 || size < 1 || size > 100 {
		http.Error(w, "bad page", http.StatusUnprocessableEntity)
		return
	}
	var all []map[string]any
	q := strings.TrimPrefix(r.URL.Query().Get("q"), "name=")
	for _, it := range *items {
		if q == "" || it["name"] == q {
			all = append(all, it)
		}
	}
	start, end := min((page-1)*size, len(all)), min(page*size, len(all))
	_ = json.NewEncoder(w).Encode(append([]map[string]any{}, all[start:end]...))
}

func newFake(t *testing.T) (*fakeAPI, *Client) {
	f := &fakeAPI{}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	c, err := NewClient(srv.URL, "robot$x", "secret")
	if err != nil {
		t.Fatal(err)
	}
	c.http = srv.Client()
	return f, c
}

func (f *fakeAPI) addProxy(project string, projectID, regID int, upstream string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.registries = append(f.registries, map[string]any{"id": regID, "name": "r" + strconv.Itoa(regID), "url": upstream})
	f.projects = append(f.projects, map[string]any{"project_id": projectID, "name": project, "registry_id": regID})
}

func TestProxyCachesAcrossPagesWithFolding(t *testing.T) {
	f, c := newFake(t)
	for i := range 150 {
		f.projects = append(f.projects, map[string]any{"project_id": 1000 + i, "name": fmt.Sprintf("p%d", i)})
		f.registries = append(f.registries, map[string]any{"id": 1000 + i, "url": fmt.Sprintf("https://r%d.example.com", i)})
	}
	f.addProxy("quay-proxy", 5000, 5000, "https://quay.io")
	f.addProxy("dockerhub-proxy", 5001, 5001, "https://hub.docker.com")
	f.addProxy("quay-newer", 5002, 5002, "https://quay.io/")
	m, err := c.ProxyCaches(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	host := c.Host()
	want := map[string]string{"quay.io": host + "/quay-proxy", "docker.io": host + "/dockerhub-proxy"}
	if fmt.Sprint(m) != fmt.Sprint(want) {
		t.Errorf("mapping %v, want %v", m, want)
	}
}

func TestSourceTTLAndLastGood(t *testing.T) {
	f, c := newFake(t)
	f.addProxy("quay-proxy", 2, 1, "https://quay.io")
	s := NewSource(c, time.Hour, log.New(io.Discard, "", 0))
	// Moving the fetch time back expires the TTL without sleeping, so a slow
	// runner cannot expire it early.
	expire := func() {
		s.mu.Lock()
		s.fetched = s.fetched.Add(-2 * time.Hour)
		s.mu.Unlock()
	}
	lookup := func() (string, bool) {
		return s.Mapping(t.Context()).Lookup("quay.io")
	}
	if p, ok := lookup(); !ok || !strings.HasSuffix(p, "/quay-proxy") {
		t.Fatalf("first read: %s %v", p, ok)
	}
	gets := f.gets.Load()
	lookup()
	if f.gets.Load() != gets {
		t.Error("read Harbor again within the TTL")
	}
	f.down.Store(true)
	before := mappingErrors.Value()
	expire()
	if p, ok := lookup(); !ok || !strings.HasSuffix(p, "/quay-proxy") {
		t.Errorf("Harbor down: want the last good mapping, got %s %v", p, ok)
	}
	if mappingErrors.Value() != before+1 {
		t.Errorf("harbor_mapping_errors %d, want %d", mappingErrors.Value(), before+1)
	}
	lookup()
	if mappingErrors.Value() != before+1 {
		t.Error("a failed read was retried within the TTL")
	}
	f.down.Store(false)
	f.mu.Lock()
	f.projects = nil
	f.mu.Unlock()
	expire()
	if _, ok := lookup(); ok {
		t.Error("deleted project still mapped after the TTL")
	}
}

// An Invalidate while a read is in flight, such as after the provisioner
// created a project, must not be overwritten by that read's older result.
func TestSourceInvalidateDuringFetch(t *testing.T) {
	f, c := newFake(t)
	s := NewSource(c, time.Hour, log.New(io.Discard, "", 0))
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	// The projects were read before the project below exists.
	f.onGet = func(path string) {
		if path == "/api/v2.0/registries" {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
	}
	done := make(chan struct{})
	go func() { defer close(done); s.Mapping(t.Context()) }()
	<-entered
	f.addProxy("quay-proxy", 2, 1, "https://quay.io")
	s.Invalidate()
	// A call after Invalidate must not join the read still in flight.
	joined := make(chan bool)
	go func() {
		_, ok := s.Mapping(t.Context()).Lookup("quay.io")
		joined <- ok
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	<-done
	if !<-joined {
		t.Error("a call made after Invalidate returned the read that started before it")
	}
	if _, ok := s.Mapping(t.Context()).Lookup("quay.io"); !ok {
		t.Error("the read that started before Invalidate was cached for the TTL")
	}
}

func TestSourceDownFromTheStart(t *testing.T) {
	f, c := newFake(t)
	f.down.Store(true)
	s := NewSource(c, time.Minute, log.New(io.Discard, "", 0))
	if s.Mapping(t.Context()).Len() != 0 {
		t.Error("mapping without a successful read")
	}
}

func TestSourceConcurrentReadsShareOneFetch(t *testing.T) {
	f, c := newFake(t)
	f.addProxy("quay-proxy", 2, 1, "https://quay.io")
	s := NewSource(c, time.Minute, log.New(io.Discard, "", 0))
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); s.Mapping(t.Context()) }()
	}
	wg.Wait()
	if got := f.gets.Load(); got != 2 {
		t.Errorf("%d list requests, want 2 (projects and registries once)", got)
	}
}

func TestEnsureProxyCacheIdempotent(t *testing.T) {
	f, c := newFake(t)
	for range 2 {
		if _, err := c.EnsureProxyCache(t.Context(), "registry.example.com:5000"); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.registries) != 1 || len(f.projects) != 1 {
		t.Fatalf("registries %v projects %v", f.registries, f.projects)
	}
	r, p := f.registries[0], f.projects[0]
	if r["name"] != "auto-registry-example-com-5000" || r["type"] != "docker-registry" || r["url"] != "https://registry.example.com:5000" {
		t.Errorf("registry %v", r)
	}
	md, _ := p["metadata"].(map[string]any)
	if p["name"] != "proxy-registry-example-com-5000" || fmt.Sprint(p["registry_id"]) != fmt.Sprint(r["id"]) ||
		md["public"] != "false" || md["max_upstream_conn"] != "-1" {
		t.Errorf("project %v", p)
	}
	for host, typ := range map[string]string{"docker.io": "docker-hub", "ghcr.io": "github-ghcr", "gcr.io": "docker-registry", "quay.io": "docker-registry"} {
		if got, _ := endpoint(host); got != typ {
			t.Errorf("%s: type %s, want %s", host, got, typ)
		}
	}
}

type lineLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *lineLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

func (l *lineLog) Printf(f string, v ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(f, v...))
	l.mu.Unlock()
}

func TestProvisionerSkipsCloudRegistriesAndDedups(t *testing.T) {
	f, c := newFake(t)
	lg := &lineLog{}
	src := NewSource(c, time.Minute, lg)
	src.Mapping(t.Context())
	p := NewProvisioner(t.Context(), c, src, ProvisionConfig{Allow: []string{"*"}}, lg)
	p.Provision([]images.Unmapped{
		{From: "123456789012.dkr.ecr.eu-central-1.amazonaws.com/app:1", Reason: images.ReasonNoMapping, Host: "123456789012.dkr.ecr.eu-central-1.amazonaws.com"},
		{From: "example.azurecr.io/app:1", Reason: images.ReasonNoMapping, Host: "example.azurecr.io"},
		{From: "quay.io/a:1", Reason: images.ReasonNoMapping, Host: "quay.io"},
		{From: "quay.io/b:1", Reason: images.ReasonNoMapping, Host: "quay.io"},
		{From: "nginx:1", Reason: images.ReasonImplicitDisabled, Host: "docker.io"},
	})
	got := waitPosts(t, f, 2)
	time.Sleep(100 * time.Millisecond)
	if got = posts(f); len(got) != 2 || !strings.Contains(got[0], "auto-quay-io") || !strings.Contains(got[1], "proxy-quay-io") {
		t.Errorf("posts %v", got)
	}
	all := lg.String()
	for _, h := range []string{"123456789012.dkr.ecr.eu-central-1.amazonaws.com", "example.azurecr.io"} {
		if !strings.Contains(all, h) {
			t.Errorf("log does not name %s:\n%s", h, all)
		}
	}
	if strings.Contains(strings.ToLower(all), "error") {
		t.Errorf("log has an error:\n%s", all)
	}
}

func TestParseURL(t *testing.T) {
	for _, ok := range []string{"https://harbor.example.com", "http://harbor.example.com:8080/"} {
		if _, err := ParseURL(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"harbor.example.com", "ftp://h.example.com", "https://h.example.com/path", "https://u:p@h.example.com", "https://h.example.com?x=1", "https://h.example.com:", "http://[fd00::1]:5000", "https://[::1]", "http://harbor"} {
		if _, err := ParseURL(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	for _, secret := range []string{"https://robot:s3cret@h.example.com", "https://robot:s3cret@h.example.com/path?token=s3cret", "h%zz://robot:s3cret@h"} {
		if _, err := ParseURL(secret); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("error for %s leaks the secret: %v", secret, err)
		}
	}
}

// Harbor's google-gcr type needs a service account key; anonymous gcr.io is
// an ordinary registry, like eu.gcr.io.
func TestEnsureProxyCacheGCR(t *testing.T) {
	f, c := newFake(t)
	if _, err := c.EnsureProxyCache(t.Context(), "gcr.io"); err != nil {
		t.Fatal(err)
	}
	if r := f.registries[0]; r["type"] != "docker-registry" || r["url"] != "https://gcr.io" {
		t.Errorf("registry %v", r)
	}
}

// When the first mapping read fails, as when Harbor restarts with the proxy,
// every Harbor-proxied host looks unmapped. Provisioning then created
// duplicates such as proxy-quay-io next to the operator's quay-proxy, which
// the lowest-id rule never uses.
func TestProvisionerWaitsForAMappingRead(t *testing.T) {
	f, c := newFake(t)
	f.addProxy("quay-proxy", 2, 1, "https://quay.io")
	lg := &lineLog{}
	src := NewSource(c, time.Hour, lg)
	f.down.Store(true)
	if src.Mapping(t.Context()).Len() != 0 {
		t.Fatal("mapping without a read")
	}
	f.down.Store(false)
	p := NewProvisioner(t.Context(), c, src, ProvisionConfig{Allow: []string{"*"}}, lg)
	p.Provision(unmappedHosts("quay.io"))
	time.Sleep(200 * time.Millisecond)
	if got := posts(f); len(got) != 0 {
		t.Errorf("provisioned before the mapping was read: %v", got)
	}
}

// A proxy cache that exists under another name is used, not duplicated.
func TestEnsureProxyCacheUsesAnExistingProject(t *testing.T) {
	f, c := newFake(t)
	f.addProxy("quay-proxy", 2, 1, "https://quay.io")
	project, err := c.EnsureProxyCache(t.Context(), "QUAY.io")
	if err != nil || project != "quay-proxy" {
		t.Errorf("project %q, err %v", project, err)
	}
	if got := posts(f); len(got) != 0 {
		t.Errorf("created %v", got)
	}
}

// harborProjectName is Harbor's project name rule (src/pkg/project/manager.go).
var harborProjectName = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*$`)

// harborNameError applies Harbor's create-time name checks: registry names
// up to 64 bytes (controller/registry), project names by regex, up to 255.
func harborNameError(path, name string) string {
	switch {
	case path == "/api/v2.0/registries" && len(name) > 64:
		return "the max length of name is 64"
	case path == "/api/v2.0/projects" && (len(name) > 255 || !harborProjectName.MatchString(name)):
		return "project name is not in lower case or contains illegal characters"
	}
	return ""
}

// Names Harbor rejects left an endpoint without a project and a failing
// retry every few minutes: xn-- labels and doubled hyphens break the project
// name rule, long hosts the 64-byte registry name limit.
func TestEnsureProxyCacheNamesHarborAccepts(t *testing.T) {
	long := strings.Repeat("a", 40) + "." + strings.Repeat("b", 30) + ".example.com"
	for _, host := range []string{"xn--bcher-kva.ch", "my--registry.example.com", long, long + ":5000", "[fd00::1]:5000"} {
		f, c := newFake(t)
		project, err := c.EnsureProxyCache(t.Context(), host)
		if err != nil {
			t.Errorf("%s: %v", host, err)
			continue
		}
		if !harborProjectName.MatchString(project) || !strings.HasPrefix(project, "proxy-") {
			t.Errorf("%s: project %q", host, project)
		}
		if r := f.registries[0]; len(fmt.Sprint(r["name"])) > 64 || r["url"] != "https://"+host {
			t.Errorf("%s: registry %v", host, r)
		}
	}
	// Truncated names stay distinct.
	_, c := newFake(t)
	a, errA := c.EnsureProxyCache(t.Context(), long)
	b, errB := c.EnsureProxyCache(t.Context(), long+":5000")
	if errA != nil || errB != nil || a == b {
		t.Errorf("%q %v, %q %v", a, errA, b, errB)
	}
	if Slug("quay.io") != "quay-io" || Slug("registry.example.com:5000") != "registry-example-com-5000" {
		t.Error("names of ordinary hosts changed")
	}
}

// QUAY.IO. resolves like quay.io; it gets quay.io's names and URL.
func TestProvisionerNormalizesHosts(t *testing.T) {
	f, c := newFake(t)
	p := NewProvisioner(t.Context(), c, nil, ProvisionConfig{Allow: []string{"quay.io"}}, &lineLog{})
	p.Provision(unmappedHosts("QUAY.IO.", "quay.io"))
	got := waitPosts(t, f, 2)
	time.Sleep(100 * time.Millisecond)
	if got = posts(f); len(got) != 2 || !strings.Contains(got[0], `"name":"auto-quay-io"`) || !strings.Contains(got[0], `"url":"https://quay.io"`) {
		t.Errorf("posts %v", got)
	}
}

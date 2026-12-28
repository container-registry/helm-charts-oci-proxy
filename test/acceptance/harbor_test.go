//go:build acceptance

package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Harbor's API rejects page_size above 100 (swagger maximum).
const harborMaxPageSize = 100

type hProject struct {
	ProjectID    int               `json:"project_id"`
	Name         string            `json:"name"`
	RegistryID   int               `json:"registry_id"`
	Metadata     map[string]string `json:"metadata"`
	CreationTime string            `json:"creation_time"`
}

type hRegistry struct {
	ID         int             `json:"id"`
	Name       string          `json:"name"`
	Type       string          `json:"type"`
	URL        string          `json:"url"`
	Insecure   bool            `json:"insecure"`
	Status     string          `json:"status"`
	Credential *hRegCredential `json:"credential,omitempty"`
}

type hRegCredential struct {
	AccessKey    string `json:"access_key"`
	AccessSecret string `json:"access_secret"`
}

type hUser struct {
	password string
	admin    bool
}

// fakeHarbor implements the subset of the Harbor v2.0 API the feature uses:
// paged project and registry lists, creation with 409 on conflicts, basic
// auth, and a token-protected /v2/ registry that records what was pulled.
type fakeHarbor struct {
	reg *recordingRegistry

	mu           sync.Mutex
	projects     []*hProject
	registries   []*hRegistry
	nextProject  int
	nextRegistry int
	users        map[string]hUser
	tokens       map[string]string
	down         bool
	creates      []string
}

func newFakeHarbor() *fakeHarbor {
	return &fakeHarbor{
		reg:          newRecordingRegistry(),
		nextProject:  2, // project 1 is "library" in every Harbor
		nextRegistry: 1,
		users:        map[string]hUser{"admin": {password: "Harbor12345", admin: true}},
		tokens:       map[string]string{},
		projects: []*hProject{{ProjectID: 1, Name: "library", Metadata: map[string]string{"public": "true"},
			CreationTime: time.Now().UTC().Format(time.RFC3339)}},
	}
}

func (h *fakeHarbor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	down := h.down
	h.mu.Unlock()
	if down {
		http.Error(w, "503 Service Unavailable", http.StatusServiceUnavailable)
		return
	}
	switch {
	case r.URL.Path == "/service/token":
		h.token(w, r)
	case r.URL.Path == "/v2" || strings.HasPrefix(r.URL.Path, "/v2/"):
		h.registryGate(w, r)
	case r.URL.Path == "/api/v2.0/ping":
		io.WriteString(w, "Pong")
	case strings.HasPrefix(r.URL.Path, "/api/v2.0/"):
		h.api(w, r)
	default:
		http.NotFound(w, r)
	}
}

func harborError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": code, "message": msg}}})
}

// user returns the authenticated user, "" for an anonymous request, or ok=false
// for wrong credentials.
func (h *fakeHarbor) user(r *http.Request) (string, hUser, bool) {
	name, pass, has := r.BasicAuth()
	if !has {
		return "", hUser{}, true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	u, ok := h.users[name]
	if !ok || u.password != pass {
		return "", hUser{}, false
	}
	return name, u, true
}

func (h *fakeHarbor) token(w http.ResponseWriter, r *http.Request) {
	name, _, ok := h.user(r)
	if !ok {
		harborError(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid credentials")
		return
	}
	if name == "" {
		name = "anonymous"
	}
	tok := fmt.Sprintf("tok-%s-%d", name, time.Now().UnixNano())
	h.mu.Lock()
	h.tokens[tok] = name
	h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"token": tok, "access_token": tok, "expires_in": 1800})
}

func (h *fakeHarbor) registryGate(w http.ResponseWriter, r *http.Request) {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	h.mu.Lock()
	_, ok := h.tokens[tok]
	h.mu.Unlock()
	if !ok {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="https://%s/service/token",service="harbor-registry"`, r.Host))
		harborError(w, http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized")
		return
	}
	h.reg.ServeHTTP(w, r)
}

// tokenUser maps a recorded Authorization header back to the user the token
// was issued to.
func (h *fakeHarbor) tokenUser(authorization string) string {
	tok, _ := strings.CutPrefix(authorization, "Bearer ")
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tokens[tok]
}

func (h *fakeHarbor) api(w http.ResponseWriter, r *http.Request) {
	name, u, ok := h.user(r)
	if !ok || name == "" {
		harborError(w, http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized")
		return
	}
	seg := splitEscaped(strings.TrimPrefix(r.URL.EscapedPath(), "/api/v2.0/"))
	switch {
	case r.Method == http.MethodPost && !u.admin:
		harborError(w, http.StatusForbidden, "FORBIDDEN", "forbidden")
	case len(seg) == 1 && seg[0] == "projects" && r.Method == http.MethodGet:
		h.listProjects(w, r)
	case len(seg) == 1 && seg[0] == "projects" && r.Method == http.MethodHead:
		if h.project(r.URL.Query().Get("project_name")) == nil {
			w.WriteHeader(http.StatusNotFound)
		}
	case len(seg) == 1 && seg[0] == "projects" && r.Method == http.MethodPost:
		h.createProject(w, r)
	case len(seg) == 2 && seg[0] == "projects" && r.Method == http.MethodGet:
		if p := h.project(seg[1]); p != nil {
			writeJSON(w, p)
		} else {
			harborError(w, http.StatusNotFound, "NOT_FOUND", "project not found")
		}
	case len(seg) == 2 && seg[0] == "projects" && r.Method == http.MethodDelete:
		h.deleteProject(w, seg[1])
	case len(seg) == 3 && seg[0] == "projects" && seg[2] == "repositories":
		repos, _ := h.pulled(seg[1])
		var out []map[string]any
		for _, n := range repos {
			out = append(out, map[string]any{"name": n})
		}
		paginate(w, r, out)
	case len(seg) == 5 && seg[0] == "projects" && seg[2] == "repositories" && seg[4] == "artifacts":
		_, tags := h.pulled(seg[1])
		var out []map[string]any
		for _, t := range tags[seg[1]+"/"+seg[3]] {
			out = append(out, map[string]any{"tags": []map[string]string{{"name": t}}})
		}
		paginate(w, r, out)
	case len(seg) == 1 && seg[0] == "registries" && r.Method == http.MethodGet:
		h.listRegistries(w, r)
	case len(seg) == 1 && seg[0] == "registries" && r.Method == http.MethodPost:
		h.createRegistry(w, r)
	case len(seg) == 2 && seg[0] == "registries" && r.Method == http.MethodGet:
		id, _ := strconv.Atoi(seg[1])
		if reg := h.registryByID(id); reg != nil {
			writeJSON(w, reg)
		} else {
			harborError(w, http.StatusNotFound, "NOT_FOUND", "registry not found")
		}
	default:
		harborError(w, http.StatusNotFound, "NOT_FOUND", r.Method+" "+r.URL.Path)
	}
}

// splitEscaped splits an escaped path and unescapes each segment twice,
// because Harbor double-encodes repository names in URLs.
func splitEscaped(p string) []string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range parts {
		for range 2 {
			if u, err := url.PathUnescape(s); err == nil {
				s = u
			}
		}
		parts[i] = s
	}
	return parts
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func paginate[T any](w http.ResponseWriter, r *http.Request, items []T) {
	q := r.URL.Query()
	page, size := 1, 10
	if v := q.Get("page"); v != "" {
		page, _ = strconv.Atoi(v)
	}
	if v := q.Get("page_size"); v != "" {
		size, _ = strconv.Atoi(v)
	}
	if page < 1 || size < 1 || size > harborMaxPageSize {
		harborError(w, http.StatusUnprocessableEntity, "UNPROCESSABLE_ENTITY", fmt.Sprintf("page_size should be between 1 and %d", harborMaxPageSize))
		return
	}
	start := min((page-1)*size, len(items))
	end := min(start+size, len(items))
	w.Header().Set("X-Total-Count", strconv.Itoa(len(items)))
	var links []string
	if page > 1 {
		links = append(links, fmt.Sprintf(`<%s?page=%d&page_size=%d>; rel="prev"`, r.URL.Path, page-1, size))
	}
	if end < len(items) {
		links = append(links, fmt.Sprintf(`<%s?page=%d&page_size=%d>; rel="next"`, r.URL.Path, page+1, size))
	}
	if len(links) > 0 {
		w.Header().Set("Link", strings.Join(links, " , "))
	}
	out := items[start:end]
	if out == nil {
		out = []T{}
	}
	writeJSON(w, out)
}

// nameFilter applies the name filters of Harbor list endpoints: name= (fuzzy)
// and q=name=<exact> or q=name=~<fuzzy>.
func nameFilter(r *http.Request) func(string) bool {
	q := r.URL.Query()
	if v := q.Get("name"); v != "" {
		return func(n string) bool { return strings.Contains(n, v) }
	}
	for _, part := range strings.Split(q.Get("q"), ",") {
		if v, ok := strings.CutPrefix(part, "name=~"); ok {
			return func(n string) bool { return strings.Contains(n, v) }
		}
		if v, ok := strings.CutPrefix(part, "name="); ok {
			return func(n string) bool { return n == v }
		}
	}
	return func(string) bool { return true }
}

func (h *fakeHarbor) listProjects(w http.ResponseWriter, r *http.Request) {
	match := nameFilter(r)
	h.mu.Lock()
	var out []hProject
	for _, p := range h.projects {
		if match(p.Name) {
			out = append(out, *p)
		}
	}
	h.mu.Unlock()
	paginate(w, r, out)
}

func (h *fakeHarbor) listRegistries(w http.ResponseWriter, r *http.Request) {
	match := nameFilter(r)
	h.mu.Lock()
	var out []hRegistry
	for _, reg := range h.registries {
		if match(reg.Name) {
			out = append(out, *reg)
		}
	}
	h.mu.Unlock()
	paginate(w, r, out)
}

func (h *fakeHarbor) project(nameOrID string) *hProject {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.projects {
		if p.Name == nameOrID || strconv.Itoa(p.ProjectID) == nameOrID {
			return p
		}
	}
	return nil
}

func (h *fakeHarbor) registryByID(id int) *hRegistry {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, reg := range h.registries {
		if reg.ID == id {
			return reg
		}
	}
	return nil
}

// harborProjectName is Harbor's project name rule (src/pkg/project/manager.go).
var harborProjectName = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*$`)

var harborRegistryTypes = map[string]bool{
	"docker-hub": true, "github-ghcr": true, "google-gcr": true, "docker-registry": true, "quay": true,
	"harbor": true, "aws-ecr": true, "azure-acr": true, "gitlab": true, "jfrog-artifactory": true,
}

// proxyCacheTypes is PERMITTED_REGISTRY_TYPES_FOR_PROXY_CACHE as the
// container-registry fork ships it; quay is compiled in but not permitted.
var proxyCacheTypes = map[string]bool{
	"docker-hub": true, "harbor": true, "azure-acr": true, "ali-acr": true, "aws-ecr": true,
	"google-gcr": true, "docker-registry": true, "github-ghcr": true, "jfrog-artifactory": true,
}

func (h *fakeHarbor) createRegistry(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req hRegistry
	if err := json.Unmarshal(body, &req); err != nil || req.Name == "" || req.URL == "" || !harborRegistryTypes[req.Type] {
		harborError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid registry: "+string(body))
		return
	}
	if len(req.Name) > 64 {
		harborError(w, http.StatusBadRequest, "BAD_REQUEST", "the max length of name is 64")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.creates = append(h.creates, "POST /api/v2.0/registries "+string(body))
	// Harbor health-checks an endpoint before creating it; its googlegcr
	// adapter is unhealthy without a credential.
	if req.Type == "google-gcr" && (req.Credential == nil || req.Credential.AccessKey == "" || req.Credential.AccessSecret == "") {
		harborError(w, http.StatusBadRequest, "BAD_REQUEST", "the registry is unhealthy")
		return
	}
	for _, reg := range h.registries {
		if reg.Name == req.Name {
			harborError(w, http.StatusConflict, "CONFLICT", "registry "+req.Name+" already exists")
			return
		}
	}
	req.ID = h.nextRegistry
	h.nextRegistry++
	req.Status = "healthy"
	h.registries = append(h.registries, &req)
	w.Header().Set("Location", fmt.Sprintf("/api/v2.0/registries/%d", req.ID))
	w.WriteHeader(http.StatusCreated)
}

func (h *fakeHarbor) createProject(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		ProjectName string         `json:"project_name"`
		RegistryID  *int           `json:"registry_id"`
		Metadata    map[string]any `json:"metadata"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ProjectName == "" {
		harborError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid project: "+string(body))
		return
	}
	if len(req.ProjectName) > 255 || !harborProjectName.MatchString(req.ProjectName) {
		harborError(w, http.StatusBadRequest, "BAD_REQUEST", "project name is not in lower case or contains illegal characters")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.creates = append(h.creates, "POST /api/v2.0/projects "+string(body))
	for _, p := range h.projects {
		if p.Name == req.ProjectName {
			harborError(w, http.StatusConflict, "CONFLICT", "project "+req.ProjectName+" already exists")
			return
		}
	}
	p := &hProject{ProjectID: h.nextProject, Name: req.ProjectName, Metadata: map[string]string{"public": "false"},
		CreationTime: time.Now().UTC().Format(time.RFC3339)}
	for k, v := range req.Metadata {
		p.Metadata[k] = fmt.Sprint(v)
	}
	if req.RegistryID != nil && *req.RegistryID != 0 {
		var reg *hRegistry
		for _, r := range h.registries {
			if r.ID == *req.RegistryID {
				reg = r
			}
		}
		if reg == nil {
			harborError(w, http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("registry %d not found", *req.RegistryID))
			return
		}
		if !proxyCacheTypes[reg.Type] {
			harborError(w, http.StatusBadRequest, "BAD_REQUEST", "bad request: unsupported registry type "+reg.Type)
			return
		}
		p.RegistryID = *req.RegistryID
	}
	h.nextProject++
	h.projects = append(h.projects, p)
	w.Header().Set("Location", fmt.Sprintf("/api/v2.0/projects/%d", p.ProjectID))
	w.WriteHeader(http.StatusCreated)
}

func (h *fakeHarbor) deleteProject(w http.ResponseWriter, nameOrID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, p := range h.projects {
		if p.Name == nameOrID || strconv.Itoa(p.ProjectID) == nameOrID {
			h.projects = append(h.projects[:i], h.projects[i+1:]...)
			return
		}
	}
	harborError(w, http.StatusNotFound, "NOT_FOUND", "project not found")
}

var manifestPath = regexp.MustCompile(`^/v2/([^/]+)/(.+)/manifests/([^/]+)$`)

// pulled emulates a proxy cache project storing what was pulled through it:
// repositories and tags with a successful manifest GET.
func (h *fakeHarbor) pulled(project string) ([]string, map[string][]string) {
	repos := map[string]bool{}
	tags := map[string][]string{}
	for _, q := range h.reg.snapshot() {
		m := manifestPath.FindStringSubmatch(q.Path)
		if q.Method != http.MethodGet || q.Status != http.StatusOK || m == nil || m[1] != project {
			continue
		}
		repo := m[1] + "/" + m[2]
		repos[repo] = true
		if !strings.HasPrefix(m[3], "sha256:") {
			tags[repo] = append(tags[repo], m[3])
		}
	}
	names := make([]string, 0, len(repos))
	for n := range repos {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, tags
}

func (h *fakeHarbor) createRequests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.creates...)
}

// harborAPI is the test's own client for Harbor, fake or real. Steps that
// check Harbor state go through the API, so they hold for both.
type harborAPI struct {
	base                 string
	adminUser, adminPass string
	robotUser, robotPass string
	client               *http.Client
	// preexisting holds the project and registry names a real Harbor had
	// before the scenario, so tearDown removes only what the scenario made.
	preexisting map[string]bool
}

func realHarborFromEnv(client *http.Client) (*harborAPI, error) {
	a := &harborAPI{
		base:      strings.TrimSuffix(os.Getenv("ACCEPTANCE_HARBOR_URL"), "/"),
		adminUser: os.Getenv("ACCEPTANCE_HARBOR_ADMIN_USERNAME"),
		adminPass: os.Getenv("ACCEPTANCE_HARBOR_ADMIN_PASSWORD"),
		robotUser: os.Getenv("ACCEPTANCE_HARBOR_ROBOT_NAME"),
		robotPass: os.Getenv("ACCEPTANCE_HARBOR_ROBOT_SECRET"),
		client:    client,
	}
	if a.base == "" || a.adminUser == "" || a.adminPass == "" || a.robotUser == "" || a.robotPass == "" {
		return nil, fmt.Errorf("@harbor scenarios need ACCEPTANCE_HARBOR_URL, ACCEPTANCE_HARBOR_ADMIN_USERNAME, " +
			"ACCEPTANCE_HARBOR_ADMIN_PASSWORD, ACCEPTANCE_HARBOR_ROBOT_NAME and ACCEPTANCE_HARBOR_ROBOT_SECRET")
	}
	return a, nil
}

func (a *harborAPI) host() string {
	u, err := url.Parse(a.base)
	if err != nil {
		return a.base
	}
	return u.Host
}

func (a *harborAPI) do(method, path, user, pass string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, a.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.SetBasicAuth(user, pass)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

// list reads every page of a list endpoint.
func (a *harborAPI) list(path, user, pass string) ([]map[string]any, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []map[string]any
	for page := 1; ; page++ {
		status, body, err := a.do(http.MethodGet, fmt.Sprintf("%s%spage=%d&page_size=%d", path, sep, page, harborMaxPageSize), user, pass, nil)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("GET %s: %d %s", path, status, body)
		}
		var items []map[string]any
		if err := json.Unmarshal(body, &items); err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) < harborMaxPageSize {
			return all, nil
		}
	}
}

func (a *harborAPI) findByName(kind, name string) (map[string]any, error) {
	items, err := a.list("/api/v2.0/"+kind+"?q="+url.QueryEscape("name="+name), a.adminUser, a.adminPass)
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		if it["name"] == name {
			return it, nil
		}
	}
	return nil, nil
}

func (a *harborAPI) countByName(kind, name string) (int, error) {
	items, err := a.list("/api/v2.0/"+kind, a.adminUser, a.adminPass)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, it := range items {
		if it["name"] == name {
			n++
		}
	}
	return n, nil
}

func (a *harborAPI) createRegistry(name, typ, upstream string) error {
	status, body, err := a.do(http.MethodPost, "/api/v2.0/registries", a.adminUser, a.adminPass,
		map[string]any{"name": name, "type": typ, "url": upstream, "insecure": false})
	if err != nil {
		return err
	}
	if status != http.StatusCreated && status != http.StatusConflict {
		return fmt.Errorf("create registry %s: %d %s", name, status, body)
	}
	return nil
}

// addProxyCache does what step 1 of chapter 3 does with curl.
func (a *harborAPI) addProxyCache(project, endpoint, typ, upstream string) error {
	if err := a.createRegistry(endpoint, typ, upstream); err != nil {
		return err
	}
	reg, err := a.findByName("registries", endpoint)
	if err != nil || reg == nil {
		return fmt.Errorf("registry %s not found after creation: %v", endpoint, err)
	}
	status, body, err := a.do(http.MethodPost, "/api/v2.0/projects", a.adminUser, a.adminPass, map[string]any{
		"project_name": project, "registry_id": reg["id"], "metadata": map[string]string{"public": "true"},
	})
	if err != nil {
		return err
	}
	if status != http.StatusCreated && status != http.StatusConflict {
		return fmt.Errorf("create project %s: %d %s", project, status, body)
	}
	return nil
}

func (a *harborAPI) deleteProject(name string) error {
	status, body, err := a.do(http.MethodDelete, "/api/v2.0/projects/"+url.PathEscape(name), a.adminUser, a.adminPass, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("delete project %s: %d %s", name, status, body)
	}
	return nil
}

func (a *harborAPI) names() (map[string]bool, error) {
	out := map[string]bool{}
	for _, kind := range []string{"projects", "registries"} {
		items, err := a.list("/api/v2.0/"+kind, a.adminUser, a.adminPass)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			out[kind+"/"+fmt.Sprint(it["name"])] = true
		}
	}
	return out, nil
}

// cleanUp deletes the projects, with their repositories, and then the
// registry endpoints a scenario created on a real Harbor.
func (a *harborAPI) cleanUp() error {
	now, err := a.names()
	if err != nil {
		return err
	}
	var errs []error
	for _, kind := range []string{"projects", "registries"} {
		for key := range now {
			name, ok := strings.CutPrefix(key, kind+"/")
			if !ok || a.preexisting[key] {
				continue
			}
			if kind == "projects" {
				// Proxy cache fills still running re-create repositories after
				// they are deleted, which makes the project delete fail.
				errs = append(errs, within(5*time.Minute, func() error { return a.deleteProjectWithRepos(name) }))
				continue
			}
			reg, err := a.findByName("registries", name)
			if err != nil || reg == nil {
				errs = append(errs, err)
				continue
			}
			errs = append(errs, a.deleteOK(fmt.Sprintf("/api/v2.0/registries/%v", reg["id"])))
		}
	}
	return errors.Join(errs...)
}

func (a *harborAPI) deleteOK(path string) error {
	status, body, err := a.do(http.MethodDelete, path, a.adminUser, a.adminPass, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("DELETE %s: %d %s", path, status, body)
	}
	return nil
}

func (a *harborAPI) deleteProjectWithRepos(name string) error {
	repos, err := a.list("/api/v2.0/projects/"+url.PathEscape(name)+"/repositories", a.adminUser, a.adminPass)
	if err != nil {
		return err
	}
	for _, r := range repos {
		repo := strings.TrimPrefix(fmt.Sprint(r["name"]), name+"/")
		if err := a.deleteOK("/api/v2.0/projects/" + url.PathEscape(name) + "/repositories/" + url.PathEscape(url.PathEscape(repo))); err != nil {
			return err
		}
	}
	return a.deleteOK("/api/v2.0/projects/" + url.PathEscape(name))
}

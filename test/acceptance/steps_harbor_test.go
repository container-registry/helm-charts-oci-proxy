//go:build acceptance

package acceptance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cucumber/godog"
	"sigs.k8s.io/yaml"
)

var errFakeOnly = errors.New("this step needs the hermetic fake Harbor; it cannot be arranged on a real Harbor (@harbor)")

func (w *world) registryNamed(which string) (*recordingRegistry, error) {
	if which == "the static mirror" {
		return w.mirror, nil
	}
	if w.fake == nil {
		return nil, errFakeOnly
	}
	return w.fake.reg, nil
}

const registryName = `(Harbor's registry|the static mirror)`

func registerHarborSteps(sc *godog.ScenarioContext, w *world) {
	sc.Step(`^Harbor has these proxy cache projects:$`, func(t *godog.Table) error {
		for i, row := range t.Rows {
			if i == 0 {
				continue
			}
			c := row.Cells
			if w.shared != nil && (w.shared.exists("projects/"+c[0].Value) || w.shared.exists("registries/"+c[1].Value)) {
				return fmt.Errorf("the project %s or the endpoint %s exists in this Harbor already, and is not touched", c[0].Value, c[1].Value)
			}
			if err := w.harbor.addProxyCache(c[0].Value, c[1].Value, c[2].Value, c[3].Value); err != nil {
				return err
			}
		}
		return nil
	})
	sc.Step(`^a Harbor system robot "([^"]*)" with the permissions project:list and registry:list$`, func(name string) error {
		if w.fake == nil {
			// The robot name prefix is per instance (ROBOT_NAME_PREFIX, e.g. "bot_").
			base := name
			if _, after, ok := strings.Cut(name, "$"); ok {
				base = after
			}
			if !strings.HasSuffix(w.harbor.robotUser, base) {
				return fmt.Errorf("ACCEPTANCE_HARBOR_ROBOT_NAME is %q, the scenario expects %q", w.harbor.robotUser, name)
			}
			return nil
		}
		w.fake.mu.Lock()
		w.fake.users[name] = hUser{password: "robot-secret"}
		w.fake.mu.Unlock()
		w.harbor.robotUser, w.harbor.robotPass = name, "robot-secret"
		return nil
	})
	sc.Step(`^Harbor lists (\d+) other projects and (\d+) other registry endpoints before them$`, func(np, nr int) error {
		if w.fake == nil {
			return errFakeOnly
		}
		h := w.fake
		h.mu.Lock()
		defer h.mu.Unlock()
		var projects []*hProject
		for i := 0; i < np; i++ {
			projects = append(projects, &hProject{ProjectID: 1000 + i, Name: fmt.Sprintf("team-%03d", i), Metadata: map[string]string{"public": "false"}})
		}
		var regs []*hRegistry
		for i := 0; i < nr; i++ {
			regs = append(regs, &hRegistry{ID: 1000 + i, Name: fmt.Sprintf("other-%03d", i), Type: "docker-registry",
				URL: fmt.Sprintf("https://other-%03d.example.com", i), Status: "healthy"})
		}
		h.projects = append(projects, h.projects...)
		h.registries = append(regs, h.registries...)
		return nil
	})
	sc.Step(`^the project "([^"]*)" is deleted in Harbor$`, func(name string) error { return w.harbor.deleteProject(name) })
	unreachable := func() error {
		if w.fake == nil {
			return errFakeOnly
		}
		w.fake.mu.Lock()
		w.fake.down = true
		w.fake.mu.Unlock()
		return nil
	}
	sc.Step(`^Harbor (?:becomes|is) unreachable$`, unreachable)
	sc.Step(`^Harbor becomes reachable again$`, func() error {
		if w.fake == nil {
			return errFakeOnly
		}
		w.fake.mu.Lock()
		w.fake.down = false
		w.fake.mu.Unlock()
		return nil
	})
	sc.Step(`^the robot lists the project "([^"]*)" with a registry_id greater than 0$`, func(name string) error {
		items, err := w.harbor.list("/api/v2.0/projects", w.harbor.robotUser, w.harbor.robotPass)
		if err != nil {
			return err
		}
		for _, p := range items {
			if p["name"] == name {
				if id, _ := p["registry_id"].(float64); id > 0 {
					return nil
				}
				return fmt.Errorf("project %s has registry_id %v", name, p["registry_id"])
			}
		}
		return fmt.Errorf("the robot does not see the project %s", name)
	})
	sc.Step(`^the robot lists a registry endpoint with the URL "([^"]*)"$`, func(u string) error {
		items, err := w.harbor.list("/api/v2.0/registries", w.harbor.robotUser, w.harbor.robotPass)
		if err != nil {
			return err
		}
		for _, r := range items {
			if r["url"] == u {
				return nil
			}
		}
		return fmt.Errorf("the robot sees no registry endpoint with the URL %s", u)
	})
	sc.Step(`^a Harbor without a quay.io proxy cache project$`, func() error {
		regs, err := w.harbor.list("/api/v2.0/registries", w.harbor.adminUser, w.harbor.adminPass)
		if err != nil {
			return err
		}
		for _, r := range regs {
			if hostOf(fmt.Sprint(r["url"])) == "quay.io" {
				return fmt.Errorf("Harbor already has the quay.io endpoint %v", r["name"])
			}
		}
		return nil
	})
	project := func(name string) (map[string]any, error) {
		p, err := w.harbor.findByName("projects", name)
		if err != nil {
			return nil, err
		}
		if p == nil {
			return nil, fmt.Errorf("Harbor has no project %s", name)
		}
		return p, nil
	}
	registryEndpoint := func(name string) (map[string]any, error) {
		r, err := w.harbor.findByName("registries", name)
		if err != nil {
			return nil, err
		}
		if r == nil {
			return nil, fmt.Errorf("Harbor has no registry endpoint %s", name)
		}
		return r, nil
	}
	sc.Step(`^within (\d+) seconds Harbor has a project "([^"]*)" with a registry_id greater than 0 and metadata.public "([^"]*)"$`,
		func(sec int, name, public string) error {
			return within(time.Duration(sec)*time.Second, func() error {
				p, err := project(name)
				if err != nil {
					return err
				}
				if id, _ := p["registry_id"].(float64); id <= 0 {
					return fmt.Errorf("project %s has registry_id %v", name, p["registry_id"])
				}
				md, _ := p["metadata"].(map[string]any)
				if fmt.Sprint(md["public"]) != public {
					return fmt.Errorf("project %s has metadata.public %v, want %s", name, md["public"], public)
				}
				return nil
			})
		})
	sc.Step(`^the Harbor project "([^"]*)" has metadata.max_upstream_conn "([^"]*)"$`, func(name, want string) error {
		p, err := project(name)
		if err != nil {
			return err
		}
		md, _ := p["metadata"].(map[string]any)
		if got := fmt.Sprint(md["max_upstream_conn"]); got != want {
			return fmt.Errorf("project %s has metadata.max_upstream_conn %s, want %s", name, got, want)
		}
		return nil
	})
	endpointIs := func(name, typ, u string) error {
		r, err := registryEndpoint(name)
		if err != nil {
			return err
		}
		if r["type"] != typ || (u != "" && r["url"] != u) {
			return fmt.Errorf("registry endpoint %s is type %v URL %v, want %s %s", name, r["type"], r["url"], typ, u)
		}
		return nil
	}
	sc.Step(`^Harbor has a registry endpoint "([^"]*)" of type "([^"]*)" with the URL "([^"]*)"$`, endpointIs)
	sc.Step(`^within (\d+) seconds Harbor has a registry endpoint "([^"]*)" of type "([^"]*)"$`, func(sec int, name, typ string) error {
		return within(time.Duration(sec)*time.Second, func() error { return endpointIs(name, typ, "") })
	})
	exactly := func(kind string) func(int, string) error {
		return func(n int, name string) error {
			got, err := w.harbor.countByName(kind, name)
			if err != nil {
				return err
			}
			if got != n {
				return fmt.Errorf("Harbor has %d %s named %s, want %d", got, kind, name, n)
			}
			return nil
		}
	}
	sc.Step(`^Harbor has exactly (\d+) projects? named "([^"]*)"$`, exactly("projects"))
	sc.Step(`^Harbor has exactly (\d+) registry endpoints? named "([^"]*)"$`, exactly("registries"))
	sc.Step(`^Harbor has a registry endpoint "([^"]*)" of type "([^"]*)" for "([^"]*)" and no project$`, func(name, typ, u string) error {
		return w.harbor.createRegistry(name, typ, u)
	})
	sc.Step(`^within (\d+) seconds Harbor has a project "([^"]*)" on the registry endpoint "([^"]*)"$`, func(sec int, name, endpoint string) error {
		return within(time.Duration(sec)*time.Second, func() error {
			p, err := project(name)
			if err != nil {
				return err
			}
			r, err := registryEndpoint(endpoint)
			if err != nil {
				return err
			}
			if fmt.Sprint(p["registry_id"]) != fmt.Sprint(r["id"]) {
				return fmt.Errorf("project %s has registry_id %v, endpoint %s has id %v", name, p["registry_id"], endpoint, r["id"])
			}
			return nil
		})
	})
	sc.Step(`^Harbor received no create requests$`, func() error {
		if w.fake == nil {
			return errFakeOnly
		}
		if c := w.fake.createRequests(); len(c) > 0 {
			return fmt.Errorf("Harbor received:\n  %s", strings.Join(c, "\n  "))
		}
		return nil
	})
	sc.Step(`^Harbor received no create requests for "([^"]*)", "([^"]*)" or "([^"]*)"$`, func(h1, h2, h3 string) error {
		hosts := []string{h1, h2, h3}
		if w.fake == nil {
			return errFakeOnly
		}
		creates := w.fake.createRequests()
		if len(creates) == 0 {
			return fmt.Errorf("Harbor received no create requests at all; the scenario's allowed host should have been created")
		}
		for _, c := range creates {
			for _, h := range hosts {
				if strings.Contains(c, h) {
					return fmt.Errorf("Harbor received a create request for %s: %s", h, c)
				}
			}
		}
		return nil
	})
	sc.Step(`^the Harbor project "([^"]*)" has proxy_cache_filter_pattern "([^"]*)"$`, func(name, pattern string) error {
		if w.fake == nil {
			return errFakeOnly
		}
		p := w.fake.project(name)
		if p == nil {
			return fmt.Errorf("no project %s", name)
		}
		w.fake.mu.Lock()
		p.Metadata["proxy_cache_filter_pattern"] = pattern
		w.fake.mu.Unlock()
		return nil
	})
	repositories := func(project string) ([]string, error) {
		items, err := w.harbor.list("/api/v2.0/projects/"+url.PathEscape(project)+"/repositories", w.harbor.adminUser, w.harbor.adminPass)
		if err != nil {
			return nil, err
		}
		var names []string
		for _, it := range items {
			names = append(names, fmt.Sprint(it["name"]))
		}
		sort.Strings(names)
		return names, nil
	}
	sc.Step(`^within (\d+) seconds the Harbor project "([^"]*)" lists the repositories:$`, func(sec int, project string, doc *godog.DocString) error {
		want := docLines(doc, true)
		sort.Strings(want)
		return within(time.Duration(sec)*time.Second, func() error {
			got, err := repositories(project)
			if err != nil {
				return err
			}
			return equalLines(got, want)
		})
	})
	sc.Step(`^after (\d+) seconds the Harbor project "([^"]*)" lists no repositories$`, func(sec int, project string) error {
		time.Sleep(time.Duration(sec) * time.Second)
		got, err := repositories(project)
		if err != nil {
			return err
		}
		if len(got) > 0 {
			return fmt.Errorf("project %s has repositories %v", project, got)
		}
		return nil
	})
	// A real Harbor stores an index only after every platform manifest it lists
	// is cached, re-checking every 20s (harbor src/controller/proxy/manifestcache.go).
	sc.Step(`^within (\d+) seconds the repository "([^"]*)" of the Harbor project "([^"]*)" has an artifact tagged "([^"]*)"$`, func(sec int, repo, project, tag string) error {
		path := fmt.Sprintf("/api/v2.0/projects/%s/repositories/%s/artifacts?with_tag=true",
			url.PathEscape(project), url.PathEscape(url.PathEscape(repo)))
		return within(time.Duration(sec)*time.Second, func() error {
			items, err := w.harbor.list(path, w.harbor.adminUser, w.harbor.adminPass)
			if err != nil {
				return err
			}
			for _, a := range items {
				tags, _ := a["tags"].([]any)
				for _, t := range tags {
					if m, _ := t.(map[string]any); m["name"] == tag {
						return nil
					}
				}
			}
			return fmt.Errorf("%s/%s has %d artifacts, none tagged %s", project, repo, len(items), tag)
		})
	})

	seed := func(reg *recordingRegistry, t *godog.Table) error {
		for i, row := range t.Rows {
			if i == 0 {
				continue
			}
			var platforms int
			fmt.Sscan(row.Cells[2].Value, &platforms)
			if err := reg.seed(row.Cells[0].Value, row.Cells[1].Value, platforms); err != nil {
				return err
			}
		}
		return nil
	}
	sc.Step(`^Harbor can serve these images:$`, func(t *godog.Table) error {
		if w.fake == nil {
			return nil // a real Harbor proxy cache fetches them from the upstream
		}
		return seed(w.fake.reg, t)
	})
	sc.Step(`^the static mirror "mirror.example.com" can serve these images:$`, func(t *godog.Table) error { return seed(w.mirror, t) })
	sc.Step(`^the static mirror answers the next (\d+) requests? with 429 and "Retry-After: ([^"]*)"$`, func(n int, retryAfter string) error {
		w.mirror.throttle(n, retryAfter)
		return nil
	})
	sc.Step(`^the static mirror accepts only the user "([^"]*)" with the password "([^"]*)"$`, func(user, password string) error {
		w.mirror.requireLogin(user, password)
		return nil
	})
	sc.Step(`^Harbor's registry answers every request after (\d+) ms$`, func(ms int) error {
		if w.fake == nil {
			return errFakeOnly
		}
		w.fake.reg.setDelay(time.Duration(ms) * time.Millisecond)
		return nil
	})
	awaitGETs := func(sec int, which string, answered bool, paths func(*recordingRegistry) ([]string, error)) error {
		reg, err := w.registryNamed(which)
		if err != nil {
			return err
		}
		want, err := paths(reg)
		if err != nil {
			return err
		}
		return within(time.Duration(sec)*time.Second, func() error {
			if missing := reg.missingGETs(want, answered); len(missing) > 0 {
				return fmt.Errorf("%s did not receive GET %s; it received:\n%s", which, strings.Join(missing, ", "), reg.describe())
			}
			return nil
		})
	}
	imagePaths := func(ref, kind string, digests func(seededImage) []string) func(*recordingRegistry) ([]string, error) {
		return func(reg *recordingRegistry) ([]string, error) {
			img, err := reg.seededImage(ref)
			if err != nil {
				return nil, err
			}
			repo, _, _ := strings.Cut(ref, ":")
			var paths []string
			for _, d := range digests(img) {
				paths = append(paths, fmt.Sprintf("/v2/%s/%s/%s", repo, kind, d))
			}
			return paths, nil
		}
	}
	sc.Step(`^within (\d+) seconds `+registryName+` received GET requests for:$`, func(sec int, which string, doc *godog.DocString) error {
		return awaitGETs(sec, which, true, func(*recordingRegistry) ([]string, error) { return docLines(doc, true), nil })
	})
	sc.Step(`^within (\d+) seconds `+registryName+` received GET requests, answered or not, for:$`, func(sec int, which string, doc *godog.DocString) error {
		return awaitGETs(sec, which, false, func(*recordingRegistry) ([]string, error) { return docLines(doc, true), nil })
	})
	sc.Step(`^within (\d+) seconds `+registryName+` received a GET for every platform manifest of "([^"]*)"$`, func(sec int, which, ref string) error {
		return awaitGETs(sec, which, true, func(reg *recordingRegistry) ([]string, error) {
			paths, err := imagePaths(ref, "manifests", func(i seededImage) []string { return i.platformManifests })(reg)
			if err == nil && len(paths) == 0 {
				err = fmt.Errorf("%s is not a multi-platform image", ref)
			}
			return paths, err
		})
	})
	sc.Step(`^after (\d+) seconds `+registryName+` received a GET for exactly (\d+) platform manifests? of "([^"]*)"$`, func(sec int, which string, n int, ref string) error {
		reg, err := w.registryNamed(which)
		if err != nil {
			return err
		}
		time.Sleep(time.Duration(sec) * time.Second)
		paths, err := imagePaths(ref, "manifests", func(i seededImage) []string { return i.platformManifests })(reg)
		if err != nil {
			return err
		}
		if got := len(paths) - len(reg.missingGETs(paths, true)); got != n {
			return fmt.Errorf("%d platform manifests requested, want %d:\n%s", got, n, reg.describe())
		}
		return nil
	})
	sc.Step(`^within (\d+) seconds `+registryName+` received GET requests for the blobs of "([^"]*)"$`, func(sec int, which, ref string) error {
		return awaitGETs(sec, which, true, imagePaths(ref, "blobs", func(i seededImage) []string { return i.blobs }))
	})
	sc.Step(`^every manifest request to Harbor's registry was authorized with a token issued to "([^"]*)"$`, func(user string) error {
		if w.fake == nil {
			return errFakeOnly
		}
		n := 0
		for _, q := range w.fake.reg.snapshot() {
			if !strings.Contains(q.Path, "/manifests/") {
				continue
			}
			n++
			if got := w.fake.tokenUser(q.Authorization); got != user {
				return fmt.Errorf("%s %s was authorized as %q, want %q", q.Method, q.Path, got, user)
			}
		}
		if n == 0 {
			return fmt.Errorf("Harbor's registry received no manifest requests")
		}
		return nil
	})
	sc.Step(`^Harbor's registry received no blob requests$`, func() error {
		if w.fake == nil {
			return errFakeOnly
		}
		for _, q := range w.fake.reg.snapshot() {
			if strings.Contains(q.Path, "/blobs/") {
				return fmt.Errorf("Harbor's registry received %s %s", q.Method, q.Path)
			}
		}
		return nil
	})
	sc.Step(`^no request to the static mirror carried an Authorization header$`, func() error {
		reqs := w.mirror.snapshot()
		if len(reqs) == 0 {
			return fmt.Errorf("the static mirror received no requests")
		}
		for _, q := range reqs {
			if q.Authorization != "" {
				return fmt.Errorf("%s %s carried Authorization %q", q.Method, q.Path, q.Authorization)
			}
		}
		return nil
	})
	sc.Step(`^after (\d+) seconds `+registryName+` received exactly (\d+) GET requests? for "([^"]*)"$`, func(sec int, which string, n int, path string) error {
		reg, err := w.registryNamed(which)
		if err != nil {
			return err
		}
		time.Sleep(time.Duration(sec) * time.Second)
		c := 0
		for _, q := range reg.snapshot() {
			if q.Method == http.MethodGet && q.Path == path {
				c++
			}
		}
		if c != n {
			return fmt.Errorf("%d GET %s, want %d:\n%s", c, path, n, reg.describe())
		}
		return nil
	})
	sc.Step(`^at most (\d+) requests to Harbor's registry ran at the same time$`, func(n int) error {
		if w.fake == nil {
			return errFakeOnly
		}
		if got := w.fake.reg.peakInflight(); got > n {
			return fmt.Errorf("%d requests ran at the same time, want at most %d", got, n)
		}
		return nil
	})
	sc.Step(`^the pull returned within (\d+) ms$`, func(ms int) error {
		if w.pull == nil {
			return fmt.Errorf("no chart was pulled")
		}
		if w.pull.duration > time.Duration(ms)*time.Millisecond {
			return fmt.Errorf("the pull took %s, want at most %d ms", w.pull.duration, ms)
		}
		return nil
	})

	registerOwnChartSteps(sc, w)
}

type envVar struct {
	Name      string  `json:"name"`
	Value     *string `json:"value"`
	ValueFrom *struct {
		SecretKeyRef *struct {
			Name string `json:"name"`
			Key  string `json:"key"`
		} `json:"secretKeyRef"`
	} `json:"valueFrom"`
}

type renderedDeployment struct {
	Kind string `json:"kind"`
	Spec struct {
		Replicas *int `json:"replicas"`
		Strategy struct {
			Type string `json:"type"`
		} `json:"strategy"`
		Template struct {
			Spec struct {
				Containers []struct {
					Env []envVar `json:"env"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

// deployment returns the Deployment of the rendered proxy chart.
func (w *world) deployment() (*renderedDeployment, error) {
	if w.ownChart == nil {
		return nil, fmt.Errorf("the proxy's chart was not rendered")
	}
	if w.ownChart.err != nil {
		return nil, fmt.Errorf("rendering the proxy's chart failed: %w", w.ownChart.err)
	}
	for _, doc := range strings.Split(w.ownChart.output, "\n---") {
		var obj renderedDeployment
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil || obj.Kind != "Deployment" {
			continue
		}
		return &obj, nil
	}
	return nil, fmt.Errorf("the rendered chart has no Deployment")
}

// deploymentEnv returns the env of the first container of the rendered Deployment.
func (w *world) deploymentEnv() ([]envVar, error) {
	d, err := w.deployment()
	if err != nil {
		return nil, err
	}
	if len(d.Spec.Template.Spec.Containers) == 0 {
		return nil, fmt.Errorf("the Deployment has no containers")
	}
	return d.Spec.Template.Spec.Containers[0].Env, nil
}

func registerOwnChartSteps(sc *godog.ScenarioContext, w *world) {
	sc.Step(`^I render the proxy's own Helm chart with these values:$`, func(doc *godog.DocString) error {
		w.ownChart = renderChartValues(filepath.Join(suite.repoRoot, "chart"), doc.Content)
		return nil
	})
	find := func(name string) (envVar, error) {
		env, err := w.deploymentEnv()
		if err != nil {
			return envVar{}, err
		}
		for _, e := range env {
			if e.Name == name {
				return e, nil
			}
		}
		b, _ := json.Marshal(env)
		return envVar{}, fmt.Errorf("the Deployment env has no %s: %s", name, b)
	}
	sc.Step(`^the Deployment has (\d+) replicas? and the "([^"]*)" strategy$`, func(n int, strategy string) error {
		d, err := w.deployment()
		if err != nil {
			return err
		}
		if d.Spec.Replicas == nil || *d.Spec.Replicas != n || d.Spec.Strategy.Type != strategy {
			return fmt.Errorf("the Deployment has replicas %v and strategy %q, want %d and %q", d.Spec.Replicas, d.Spec.Strategy.Type, n, strategy)
		}
		return nil
	})
	sc.Step(`^the Deployment env contains "([^"]*)" with the value "([^"]*)"$`, func(name, value string) error {
		e, err := find(name)
		if err != nil {
			return err
		}
		if e.Value == nil || *e.Value != value {
			return fmt.Errorf("%s has value %v, want %q", name, e.Value, value)
		}
		return nil
	})
	sc.Step(`^the Deployment env contains "([^"]*)" from the secret "([^"]*)" key "([^"]*)" and no literal value$`, func(name, secret, key string) error {
		e, err := find(name)
		if err != nil {
			return err
		}
		if e.Value != nil {
			return fmt.Errorf("%s has the literal value %q", name, *e.Value)
		}
		if e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil || e.ValueFrom.SecretKeyRef.Name != secret || e.ValueFrom.SecretKeyRef.Key != key {
			return fmt.Errorf("%s is not from secret %s key %s", name, secret, key)
		}
		return nil
	})
	literalEnv := func() (map[string]string, error) {
		env, err := w.deploymentEnv()
		if err != nil {
			return nil, err
		}
		out := map[string]string{}
		for _, e := range env {
			if e.Value != nil {
				out[e.Name] = *e.Value
			}
		}
		return out, nil
	}
	sc.Step(`^I start the proxy with the literal environment of the rendered Deployment$`, func() error {
		env, err := literalEnv()
		if err != nil {
			return err
		}
		return w.startProxy(env)
	})
	sc.Step(`^I start the proxy with the literal environment of the rendered Deployment and the robot's credentials$`, func() error {
		env, err := literalEnv()
		if err != nil {
			return err
		}
		env["HARBOR_USERNAME"], env["HARBOR_PASSWORD"] = w.harbor.robotUser, w.harbor.robotPass
		return w.startProxy(env)
	})
}

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSetsFlag(t *testing.T) {
	var s setsFlag
	for _, v := range []string{"popular,graduated", "popular", " cncf "} {
		if err := s.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	if want := (setsFlag{setPopular, setGraduated, setCNCF}); !reflect.DeepEqual(s, want) {
		t.Errorf("sets %v, want %v", s, want)
	}
	if err := s.Set("sandbox"); err == nil {
		t.Error("unknown set accepted")
	}
}

// The recorded page is the start of kind=0&sort=stars; the second page is
// empty so the run stops short of the requested top.
func TestDiscoverPopular(t *testing.T) {
	ahPageDelay = 0
	page := fixture(t, "ah-search-stars.json")
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		w.Header().Set("Pagination-Total-Count", "18961")
		if r.URL.Query().Get("offset") == "0" {
			w.Write(page)
			return
		}
		fmt.Fprint(w, `{"packages":[]}`)
	}))
	defer srv.Close()

	d, err := discoverPopular(srv.Client(), srv.URL, false, 2)
	if err != nil {
		t.Fatal(err)
	}
	if names := pkgNames(d.Packages); !reflect.DeepEqual(names, []string{"kube-prometheus-stack", "cert-manager"}) || d.Warning != "" || d.Set != setPopular {
		t.Errorf("top 2: %v warning %q set %q", names, d.Warning, d.Set)
	}
	if q := queries[0]; !strings.Contains(q, "kind=0&sort=stars") || !strings.Contains(q, "limit=60") {
		t.Errorf("query %q, want kind=0&sort=stars with limit=60", q)
	}

	queries = nil
	d, err = discoverPopular(srv.Client(), srv.URL, false, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Packages) != 3 || !strings.Contains(d.Warning, "wanted 5") || len(queries) != 2 {
		t.Errorf("top 5: %d packages, warning %q, %d queries; want 3, a warning, 2 queries", len(d.Packages), d.Warning, len(queries))
	}
}

func pkgNames(pkgs []Package) []string {
	var out []string
	for _, p := range pkgs {
		out = append(out, p.Name)
	}
	return out
}

// Recorded landscape and Artifact Hub repository entries: Prometheus, cert-manager
// and Istio map by organization (none of their chart repositories is on the
// project's own domain or GitHub owner), TUF publishes no Helm chart, and the
// sandbox project is not graduated.
func TestMatchProjects_RecordedData(t *testing.T) {
	projects, err := parseGraduated(fixture(t, "landscape-projects.json"))
	if err != nil {
		t.Fatal(err)
	}
	var repos []ahRepo
	if err := json.Unmarshal(fixture(t, "ah-repositories.json"), &repos); err != nil {
		t.Fatal(err)
	}
	// Same organization as Prometheus, but no verified publisher; and an
	// unverified re-listing of the Prometheus repository over http.
	repos = append(repos,
		ahRepo{Name: "unverified", URL: "https://example.com/charts", OrganizationName: "prometheus"},
		ahRepo{Name: "relisted", URL: "http://prometheus-community.github.io/helm-charts/", OrganizationName: "prometheus"},
	)
	matched, unmatched := matchProjects(projects, repos)
	got := map[string]string{}
	for _, pm := range matched {
		var rs []string
		for _, r := range pm.Repositories {
			rs = append(rs, r.Name+":"+r.Rule)
		}
		got[pm.Project] = strings.Join(rs, ",")
		if pm.Project == "Prometheus" && (len(pm.Unverified) != 1 || pm.Unverified[0].Name != "unverified") {
			t.Errorf("Prometheus unverified %v, want the unverified repository", pm.Unverified)
		}
	}
	want := map[string]string{
		"Prometheus":   "prometheus-community:organization",
		"cert-manager": "cert-manager:organization",
		"Istio":        "istio-official:organization",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("matched %v, want %v", got, want)
	}
	if !reflect.DeepEqual(unmatched, []string{"The Update Framework (TUF)"}) {
		t.Errorf("unmatched %v", unmatched)
	}
}

func TestMatchRule(t *testing.T) {
	p := landscapeProject{Name: "KEDA", HomepageURL: "https://keda.sh/"}
	p.Repositories = append(p.Repositories, struct {
		URL string `json:"url"`
	}{"https://github.com/kedacore/keda"})
	for _, tc := range []struct {
		repo ahRepo
		want string
	}{
		{ahRepo{URL: "https://kedacore.github.io/charts"}, "github-pages"},
		{ahRepo{URL: "https://example.com/c", OrganizationName: "KedaCore"}, "organization"},
		// Matching by URL too, it needs no verified publisher.
		{ahRepo{URL: "https://charts.keda.sh/x", OrganizationName: "KedaCore"}, "homepage-domain"},
		{ahRepo{URL: "https://charts.keda.sh"}, "homepage-domain"},
		{ahRepo{URL: "oci://ghcr.io/kedacore/charts/keda"}, "oci-owner"},
		{ahRepo{URL: "https://notkeda.sh/charts"}, ""},
		{ahRepo{URL: "https://other.github.io/keda"}, ""},
		{ahRepo{URL: "oci://example.azurecr.io/kedacore/keda"}, ""},
	} {
		if got := matchRule(p, tc.repo); got != tc.want {
			t.Errorf("matchRule(%+v) = %q, want %q", tc.repo, got, tc.want)
		}
	}
	helm := landscapeProject{Name: "Helm", HomepageURL: "https://helm.sh"}
	helm.Repositories = append(helm.Repositories, struct {
		URL string `json:"url"`
	}{"https://github.com/helm/helm"})
	if got := matchRule(helm, ahRepo{URL: "https://helm.runix.net/", OrganizationName: "helm", VerifiedPublisher: true}); got != "" {
		t.Errorf("repository of the helm hosting organization matched %q", got)
	}
	// A homepage on a shared host says nothing about chart repositories there.
	tuf := landscapeProject{HomepageURL: "https://theupdateframework.github.io/"}
	if got := matchRule(tuf, ahRepo{URL: "https://someone.github.io/charts"}); got != "" {
		t.Errorf("github.io homepage matched %q", got)
	}
}

func TestDiscoverGraduated(t *testing.T) {
	ahPageDelay = 0
	landscape := fixture(t, "landscape-projects.json")
	repos := fixture(t, "ah-repositories.json")
	var drift atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/landscape.json":
			w.Write(landscape)
		case "/api/v1/repositories/search":
			w.Header().Set("Pagination-Total-Count", "5")
			w.Write(repos)
		case "/api/v1/packages/search":
			repo := r.URL.Query().Get("repo")
			n := map[string]int{"prometheus-community": 2, "cert-manager": 1}[repo]
			var pkgs []Package
			for i := range n {
				p := Package{PackageID: fmt.Sprintf("%s-%d", repo, i), Name: fmt.Sprintf("c%d", i), Version: "1.0.0"}
				p.Repository.URL = "https://" + repo + ".example.com"
				pkgs = append(pkgs, p)
			}
			w.Header().Set("Pagination-Total-Count", fmt.Sprint(n+int(drift.Load())))
			_ = json.NewEncoder(w).Encode(map[string]any{"packages": pkgs})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d, err := discoverGraduated(srv.Client(), srv.URL, srv.URL+"/landscape.json", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Packages) != 3 || d.Total != 3 || d.Set != setGraduated {
		t.Errorf("%d packages (total %d, set %q), want 3", len(d.Packages), d.Total, d.Set)
	}
	if !reflect.DeepEqual(d.Unmatched, []string{"The Update Framework (TUF)"}) || !reflect.DeepEqual(d.NoPackages, []string{"Istio"}) {
		t.Errorf("unmatched %v, no packages %v", d.Unmatched, d.NoPackages)
	}
	if d.Warning != "" {
		t.Errorf("warning %q without drift", d.Warning)
	}

	// Pagination that returns fewer packages than reported must not be
	// cached as complete.
	drift.Store(1)
	d, err = discoverGraduated(srv.Client(), srv.URL, srv.URL+"/landscape.json", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Warning, "prometheus-community") {
		t.Errorf("warning %q, want the drifted repository named", d.Warning)
	}
}

func TestAhGet_WaitsOut429(t *testing.T) {
	rateLimitBackoff = 0
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	body, _, err := ahGet(srv.Client(), srv.URL)
	if err != nil || string(body) != "ok" || n.Load() != 3 {
		t.Errorf("body %q err %v after %d requests; want ok after 3", body, err, n.Load())
	}
}

func TestMergeSets(t *testing.T) {
	a := &Discovery{Set: setPopular, Packages: []Package{{PackageID: "1"}, {PackageID: "2"}}}
	b := &Discovery{Set: setGraduated, Packages: []Package{{PackageID: "2"}, {PackageID: "3"}}}
	pkgs, sets := mergeSets([]*Discovery{a, b})
	if len(pkgs) != 3 || !reflect.DeepEqual(sets["2"], []string{setPopular, setGraduated}) || !reflect.DeepEqual(sets["3"], []string{setGraduated}) {
		t.Errorf("%d packages, sets %v", len(pkgs), sets)
	}
}

func TestSameURL_KeepsPathCase(t *testing.T) {
	if sameURL("HTTPS://Charts.Example.com/Foo/") != sameURL("http://charts.example.com/Foo") {
		t.Error("scheme, host case and trailing slash must fold")
	}
	if sameURL("https://charts.example.com/Foo") == sameURL("https://charts.example.com/foo") {
		t.Error("paths differing in case are distinct repositories")
	}
}

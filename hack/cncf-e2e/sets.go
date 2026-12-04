package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	setCNCF      = "cncf"
	setPopular   = "popular"
	setGraduated = "graduated"
)

var allSets = []string{setCNCF, setPopular, setGraduated}

// defaultLandscape is the landscape2 projects API of landscape.cncf.io, built
// from github.com/cncf/landscape landscape.yml; `maturity` holds the TOC level.
const defaultLandscape = "https://landscape.cncf.io/api/projects/all.json"

// setsFlag collects -set values, repeatable and comma separated.
type setsFlag []string

func (s *setsFlag) String() string { return strings.Join(*s, ",") }

func (s *setsFlag) Set(v string) error {
	for _, name := range strings.Split(v, ",") {
		name = strings.TrimSpace(name)
		if !slices.Contains(allSets, name) {
			return fmt.Errorf("unknown set %q, want one of %s", name, strings.Join(allSets, ", "))
		}
		if !slices.Contains(*s, name) {
			*s = append(*s, name)
		}
	}
	return nil
}

func discoveryPath(out, cncfFile, set string) string {
	if set == setCNCF {
		return cncfFile
	}
	return filepath.Join(out, "discovery-"+set+".json")
}

// loadCached returns the cached discovery when it was made with query
// against source.
func loadCached(path, source, query string) (*Discovery, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var d Discovery
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if d.Query != query || d.Source != source {
		log.Printf("%s holds query %q from %q, want %q from %q; querying again", path, d.Query, d.Source, query, source)
		return nil, nil
	}
	return &d, nil
}

// saveDiscovery keeps a complete discovery only; an incomplete package list
// must not outlive this run.
func saveDiscovery(path string, d *Discovery) error {
	if d.Warning != "" {
		return nil
	}
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// loadOrRun returns the discovery cached at path for source and query, or
// runs it; source is the Artifact Hub base URL.
func loadOrRun(path string, refresh bool, source, query string, run func() (*Discovery, error)) (*Discovery, bool, error) {
	if !refresh {
		d, err := loadCached(path, source, query)
		if err != nil || d != nil {
			return d, d != nil, err
		}
	}
	d, err := run()
	if err != nil {
		return nil, false, err
	}
	d.Source = source
	return d, false, saveDiscovery(path, d)
}

// popularQuery is the Artifact Hub search ordered by stars, the order the UI
// calls "Stars"; there is no download count in the API.
func popularQuery(deprecated bool, top int) string {
	return fmt.Sprintf("%s (first %d)", popularSearch(deprecated), top)
}

func popularSearch(deprecated bool) string {
	if deprecated {
		return "kind=0&sort=stars&deprecated=true"
	}
	return "kind=0&sort=stars"
}

func discoverPopular(c *http.Client, base string, deprecated bool, top int) (*Discovery, error) {
	q := popularSearch(deprecated)
	d := &Discovery{Set: setPopular, FetchedAt: time.Now().UTC(), Query: popularQuery(deprecated, top)}
	pkgs, total, err := searchAll(c, base, q, top)
	if err != nil {
		return nil, err
	}
	d.Packages, d.Total = pkgs, min(total, top)
	if len(pkgs) < d.Total {
		d.Warning = fmt.Sprintf("wanted %d packages, pagination returned %d distinct", d.Total, len(pkgs))
	}
	return d, nil
}

// searchAll pages through a package search until it has max distinct
// packages (max <= 0: all of them).
func searchAll(c *http.Client, base, q string, max int) ([]Package, int, error) {
	seen := map[string]bool{}
	var out []Package
	total := 0
	for offset := 0; ; offset += pageSize {
		u := fmt.Sprintf("%s/api/v1/packages/search?%s&limit=%d&offset=%d", base, q, pageSize, offset)
		page, t, err := searchPage(c, u)
		if err != nil {
			return nil, 0, err
		}
		total = t
		for _, p := range page {
			if !seen[p.PackageID] && (max <= 0 || len(out) < max) {
				seen[p.PackageID] = true
				out = append(out, p)
			}
		}
		if len(page) == 0 || offset+pageSize >= total || (max > 0 && len(out) >= max) {
			return out, total, nil
		}
		time.Sleep(ahPageDelay)
	}
}

// ahPageDelay spaces Artifact Hub requests; its CDN answers 429 to bursts.
// A variable so tests do not wait.
var ahPageDelay = 700 * time.Millisecond

// ahGet fetches an Artifact Hub API URL, waiting out 429 answers.
func ahGet(c *http.Client, u string) ([]byte, http.Header, error) {
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("User-Agent", userAgent)
		resp, err := c.Do(req)
		if err != nil {
			return nil, nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests && attempt < 8 {
			wait := time.Duration(attempt) * rateLimitBackoff
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
				wait = time.Duration(s) * time.Second
			}
			log.Printf("%s: HTTP 429, waiting %s", u, wait)
			time.Sleep(wait)
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", u, err)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, nil, fmt.Errorf("%s: HTTP %d: %s", u, resp.StatusCode, oneLine(printable(body), 300))
		}
		return body, resp.Header, nil
	}
}

// rateLimitBackoff is a variable so tests do not wait.
var rateLimitBackoff = 10 * time.Second

// landscapeProject is the subset of a landscape2 project entry the mapping needs.
type landscapeProject struct {
	Name         string `json:"name"`
	Maturity     string `json:"maturity"`
	HomepageURL  string `json:"homepage_url"`
	Repositories []struct {
		URL string `json:"url"`
	} `json:"repositories"`
}

// ahRepo is an Artifact Hub repository as listed by /api/v1/repositories/search.
type ahRepo struct {
	Name              string `json:"name"`
	URL               string `json:"url"`
	OrganizationName  string `json:"organization_name"`
	Disabled          bool   `json:"disabled"`
	VerifiedPublisher bool   `json:"verified_publisher"`
	Official          bool   `json:"official"`
}

// ProjectMatch records which Artifact Hub repositories a graduated project
// was mapped to and by which rule.
type ProjectMatch struct {
	Project      string      `json:"project"`
	Repositories []RepoMatch `json:"repositories,omitempty"`
	// Unverified are repositories only the organization rule matched and whose
	// publisher Artifact Hub has not verified; they are not checked. The
	// Artifact Hub "helm" organization holds ~120 such third-party
	// repositories moved over from Helm Hub. Official chart repositories such
	// as Falco's or KEDA's are unverified too, so the URL rules do not need it.
	Unverified []RepoMatch `json:"unverified,omitempty"`
}

type RepoMatch struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Rule     string `json:"rule"`
	Packages int    `json:"packages"`
}

func graduatedQuery(landscape string, deprecated bool) string {
	q := "maturity=graduated from " + landscape + "; Artifact Hub kind=0 repositories (organization rule: verified or official only, not the helm org), packages by repo"
	if deprecated {
		q += " (deprecated included)"
	}
	return q
}

func parseGraduated(raw []byte) ([]landscapeProject, error) {
	var all []landscapeProject
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, fmt.Errorf("landscape: %w", err)
	}
	var out []landscapeProject
	for _, p := range all {
		if p.Maturity == "graduated" {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

func listHelmRepos(c *http.Client, base string) ([]ahRepo, error) {
	var out []ahRepo
	for offset := 0; ; offset += pageSize {
		u := fmt.Sprintf("%s/api/v1/repositories/search?kind=0&limit=%d&offset=%d", base, pageSize, offset)
		body, h, err := ahGet(c, u)
		if err != nil {
			return nil, err
		}
		total, err := strconv.Atoi(h.Get("Pagination-Total-Count"))
		if err != nil {
			return nil, fmt.Errorf("%s: Pagination-Total-Count: %w", u, err)
		}
		var page []ahRepo
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("%s: %w", u, err)
		}
		out = append(out, page...)
		if len(page) == 0 || offset+pageSize >= total {
			return out, nil
		}
		time.Sleep(ahPageDelay)
	}
}

// genericDomains host many unrelated projects, so a homepage there says
// nothing about who owns a chart repository on the same domain.
var genericDomains = map[string]bool{"github.com": true, "github.io": true, "gitlab.com": true, "googleapis.com": true, "cncf.io": true, "linuxfoundation.org": true}

// matchRule names the rule that attributes an Artifact Hub repository to a
// project, or returns "" when none does:
//   - github-pages: the repository is served from <owner>.github.io
//   - homepage-domain: the repository host is in the project's homepage domain
//   - oci-owner: an OCI repository on ghcr.io, Docker Hub or quay.io whose
//     namespace is a GitHub owner
//   - organization: the Artifact Hub organization equals a GitHub owner
func matchRule(p landscapeProject, r ahRepo) string {
	ru, err := url.Parse(strings.ToLower(strings.TrimSpace(r.URL)))
	if err != nil || ru.Host == "" {
		return ""
	}
	owners := githubOwners(p)
	for _, o := range owners {
		if ru.Host == o+".github.io" {
			return "github-pages"
		}
	}
	if d := baseDomain(p.HomepageURL); d != "" && !genericDomains[d] && (ru.Host == d || strings.HasSuffix(ru.Host, "."+d)) {
		return "homepage-domain"
	}
	if ru.Scheme == "oci" && ociNamespaceHosts[ru.Host] {
		first, _, _ := strings.Cut(strings.TrimPrefix(ru.Path, "/"), "/")
		if slices.Contains(owners, first) {
			return "oci-owner"
		}
	}
	// Last: only this rule needs a verified publisher, so a repository that
	// also matches by URL must not end up unverified.
	for _, o := range owners {
		if r.OrganizationName != "" && !hostingOrgs[r.OrganizationName] && normName(r.OrganizationName) == normName(o) {
			return "organization"
		}
	}
	return ""
}

// hostingOrgs are Artifact Hub organizations that hold third-party
// repositories: "helm" took over the repositories listed on Helm Hub.
var hostingOrgs = map[string]bool{"helm": true}

// ociNamespaceHosts are registries whose first path segment is an account
// name; on any other registry it can be anything, such as "helm".
var ociNamespaceHosts = map[string]bool{"ghcr.io": true, "docker.io": true, "registry-1.docker.io": true, "quay.io": true}

func trusted(r ahRepo) bool { return r.VerifiedPublisher || r.Official }

// sameURL folds the scheme, the case of the host and a trailing slash, which
// repositories that re-list another one's charts vary. The path keeps its
// case: it is case-sensitive, and folding it could drop a distinct repository.
func sameURL(u string) string {
	u = strings.TrimSuffix(strings.TrimSpace(u), "/")
	if _, rest, ok := strings.Cut(u, "://"); ok {
		u = rest
	}
	host, path, _ := strings.Cut(u, "/")
	if path == "" {
		return strings.ToLower(host)
	}
	return strings.ToLower(host) + "/" + path
}

func githubOwners(p landscapeProject) []string {
	var out []string
	for _, r := range p.Repositories {
		u, err := url.Parse(strings.ToLower(r.URL))
		if err != nil || u.Host != "github.com" {
			continue
		}
		owner, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
		if owner != "" && !slices.Contains(out, owner) {
			out = append(out, owner)
		}
	}
	return out
}

func normName(s string) string {
	return strings.NewReplacer("-", "", "_", "", ".", "", " ", "").Replace(strings.ToLower(s))
}

// baseDomain is the last two labels of the homepage host, enough for the
// landscape's homepages; none of the graduated ones sits under a two-label
// public suffix such as co.uk.
func baseDomain(homepage string) string {
	u, err := url.Parse(strings.ToLower(strings.TrimSpace(homepage)))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	labels := strings.Split(u.Hostname(), ".")
	if len(labels) < 2 {
		return ""
	}
	return strings.Join(labels[len(labels)-2:], ".")
}

// matchProjects maps every project to the repositories a rule attributes to
// it. A repository matching several projects stays with each of them; of
// repositories listing the same URL, the verified or official one is kept.
func matchProjects(projects []landscapeProject, repos []ahRepo) (matched []ProjectMatch, unmatched []string) {
	repos = slices.Clone(repos)
	sort.SliceStable(repos, func(i, j int) bool { return trusted(repos[i]) && !trusted(repos[j]) })
	for _, p := range projects {
		pm := ProjectMatch{Project: p.Name}
		urls := map[string]bool{}
		for _, r := range repos {
			if r.Disabled {
				continue
			}
			rule := matchRule(p, r)
			switch {
			case rule == "" || urls[sameURL(r.URL)]:
			case rule == "organization" && !trusted(r):
				pm.Unverified = append(pm.Unverified, RepoMatch{Name: r.Name, URL: r.URL, Rule: rule})
			default:
				urls[sameURL(r.URL)] = true
				pm.Repositories = append(pm.Repositories, RepoMatch{Name: r.Name, URL: r.URL, Rule: rule})
			}
		}
		sort.Slice(pm.Unverified, func(i, j int) bool { return pm.Unverified[i].Name < pm.Unverified[j].Name })
		if len(pm.Repositories) == 0 {
			unmatched = append(unmatched, p.Name)
			if len(pm.Unverified) == 0 {
				continue
			}
		}
		sort.Slice(pm.Repositories, func(i, j int) bool { return pm.Repositories[i].Name < pm.Repositories[j].Name })
		matched = append(matched, pm)
	}
	return matched, unmatched
}

func discoverGraduated(c *http.Client, base, landscape string, deprecated bool) (*Discovery, error) {
	d := &Discovery{Set: setGraduated, FetchedAt: time.Now().UTC(), Query: graduatedQuery(landscape, deprecated)}
	raw, _, err := ahGet(c, landscape)
	if err != nil {
		return nil, err
	}
	projects, err := parseGraduated(raw)
	if err != nil {
		return nil, err
	}
	repos, err := listHelmRepos(c, base)
	if err != nil {
		return nil, err
	}
	log.Printf("%d graduated projects, %d Artifact Hub Helm repositories", len(projects), len(repos))
	d.Projects, d.Unmatched = matchProjects(projects, repos)

	q := "kind=0"
	if deprecated {
		q += "&deprecated=true"
	}
	byRepo := map[string]int{}
	seen := map[string]bool{}
	for i := range d.Projects {
		for j := range d.Projects[i].Repositories {
			rm := &d.Projects[i].Repositories[j]
			n, done := byRepo[rm.Name]
			if !done {
				pkgs, total, err := searchAll(c, base, q+"&repo="+url.QueryEscape(rm.Name), 0)
				if err != nil {
					return nil, err
				}
				// Packages added or removed while paging shift the offsets;
				// a warning keeps the incomplete list out of the cache.
				if len(pkgs) < total {
					w := fmt.Sprintf("repository %s: artifact hub reported %d packages, pagination returned %d distinct", rm.Name, total, len(pkgs))
					log.Printf("warning: %s", w)
					d.Warning = strings.TrimPrefix(d.Warning+"; "+w, "; ")
				}
				n = len(pkgs)
				byRepo[rm.Name] = n
				for _, p := range pkgs {
					if !seen[p.PackageID] {
						seen[p.PackageID] = true
						d.Packages = append(d.Packages, p)
					}
				}
				time.Sleep(ahPageDelay)
			}
			rm.Packages = n
		}
	}
	for _, pm := range d.Projects {
		if len(pm.Repositories) == 0 {
			continue
		}
		n := 0
		for _, rm := range pm.Repositories {
			n += rm.Packages
		}
		if n == 0 {
			d.NoPackages = append(d.NoPackages, pm.Project)
		}
	}
	d.Total = len(d.Packages)
	return d, nil
}

// mergeSets dedupes packages across sets by Artifact Hub package ID and
// records which sets listed each one.
func mergeSets(discs []*Discovery) ([]Package, map[string][]string) {
	var out []Package
	sets := map[string][]string{}
	for _, d := range discs {
		for _, p := range d.Packages {
			if _, ok := sets[p.PackageID]; !ok {
				out = append(out, p)
			}
			if !slices.Contains(sets[p.PackageID], d.Set) {
				sets[p.PackageID] = append(sets[p.PackageID], d.Set)
			}
		}
	}
	return out, sets
}

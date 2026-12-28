package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"
)

const pageSize = 60

// Package is the subset of an Artifact Hub search result the checks need.
type Package struct {
	PackageID  string `json:"package_id"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	Deprecated bool   `json:"deprecated"`
	// Sets lists the input sets that selected the package; filled after discovery.
	Sets       []string `json:"-"`
	Repository struct {
		Name             string `json:"name"`
		URL              string `json:"url"`
		OrganizationName string `json:"organization_name"`
	} `json:"repository"`
}

// Discovery is cached to disk so reruns do not query Artifact Hub again.
type Discovery struct {
	Set       string    `json:"set,omitempty"`
	FetchedAt time.Time `json:"fetched_at"`
	Query     string    `json:"query"`
	// Source is the Artifact Hub base URL the discovery was made against.
	Source   string    `json:"source,omitempty"`
	Total    int       `json:"total"`
	Packages []Package `json:"packages"`
	Warning  string    `json:"warning,omitempty"`
	// Projects, Unmatched and NoPackages describe the graduated set's mapping
	// from CNCF landscape projects to Artifact Hub repositories.
	Projects   []ProjectMatch `json:"projects,omitempty"`
	Unmatched  []string       `json:"unmatched,omitempty"`
	NoPackages []string       `json:"no_packages,omitempty"`
}

func loadOrDiscover(path string, refresh bool, c *http.Client, base string, deprecated bool) (*Discovery, bool, error) {
	d, cached, err := loadOrRun(path, refresh, base, discoveryQuery(deprecated), func() (*Discovery, error) { return discover(c, base, deprecated) })
	if d != nil {
		d.Set = setCNCF
	}
	return d, cached, err
}

// discoveryQuery is the search the Artifact Hub UI runs for ?kind=0&cncf=true.
// Like the UI, it leaves out deprecated packages unless asked.
func discoveryQuery(deprecated bool) string {
	if deprecated {
		return "kind=0&cncf=true&deprecated=true"
	}
	return "kind=0&cncf=true"
}

// discoveryAttempts and discoveryRetryDelay bound how often a discovery whose
// page count drifted from Pagination-Total-Count is repeated; packages added or
// removed while paging shift the offsets. Variables so tests do not wait.
var (
	discoveryAttempts   = 3
	discoveryRetryDelay = 5 * time.Second
)

// discover pages through the search and repeats it while the result disagrees
// with the reported total. A persisting difference is kept as a warning rather
// than failing the run.
func discover(c *http.Client, base string, deprecated bool) (*Discovery, error) {
	var d *Discovery
	for attempt := 1; ; attempt++ {
		var err error
		if d, err = discoverOnce(c, base, deprecated); err != nil {
			return nil, err
		}
		if len(d.Packages) == d.Total {
			return d, nil
		}
		d.Warning = fmt.Sprintf("artifact hub reported %d packages, pagination returned %d distinct (after %d attempts)", d.Total, len(d.Packages), attempt)
		if attempt >= discoveryAttempts {
			log.Printf("warning: %s", d.Warning)
			return d, nil
		}
		time.Sleep(discoveryRetryDelay)
	}
}

func discoverOnce(c *http.Client, base string, deprecated bool) (*Discovery, error) {
	q := discoveryQuery(deprecated)
	pkgs, total, err := searchAll(c, base, q, 0)
	if err != nil {
		return nil, err
	}
	return &Discovery{Set: setCNCF, FetchedAt: time.Now().UTC(), Query: q, Packages: pkgs, Total: total}, nil
}

func searchPage(c *http.Client, u string) ([]Package, int, error) {
	body, h, err := ahGet(c, u)
	if err != nil {
		return nil, 0, err
	}
	total, err := strconv.Atoi(h.Get("Pagination-Total-Count"))
	if err != nil {
		return nil, 0, fmt.Errorf("%s: Pagination-Total-Count: %w", u, err)
	}
	var page struct {
		Packages []Package `json:"packages"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, 0, fmt.Errorf("%s: %w", u, err)
	}
	return page.Packages, total, nil
}

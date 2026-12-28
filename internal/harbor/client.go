// Package harbor reads the proxy cache projects of a Harbor instance as an
// image mapping and, on request, creates missing ones.
package harbor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
)

// pageSize is the largest page Harbor's API accepts.
const pageSize = 100

// maxPages bounds a listing, so a misbehaving server cannot keep it running.
const maxPages = 1000

// Client talks to the Harbor v2.0 API.
type Client struct {
	base       *url.URL
	user, pass string
	http       *http.Client
}

// NewClient returns a client for the Harbor at rawURL, a http(s) URL without
// path. Its transport is a clone of http.DefaultTransport, so it honours
// HTTPS_PROXY and the process's trusted roots.
func NewClient(rawURL, user, pass string) (*Client, error) {
	u, err := ParseURL(rawURL)
	if err != nil {
		return nil, err
	}
	return &Client{
		base: u, user: user, pass: pass,
		http: &http.Client{Timeout: 30 * time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()},
	}, nil
}

// ParseURL checks HARBOR_URL: http or https, a host, and no path, query or
// credentials. Its host starts every target, so it must be a valid target.
func ParseURL(rawURL string) (*url.URL, error) {
	const want = "HARBOR_URL must be http(s)://host[:port] with a host name that has a dot or a port, localhost or an IPv4 address, and without credentials, path or query, such as https://harbor.example.com"
	u, err := url.Parse(rawURL)
	if err != nil {
		// url.Parse's error quotes the whole input, credentials included.
		return nil, errors.New(want + "; the value is not a URL")
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" || !images.ValidTarget(u.Host) {
		return nil, fmt.Errorf("%s, got %q", want, redacted(u))
	}
	u.Path = ""
	return u, nil
}

// redacted is u for an error message, with the password and the query,
// which can carry a token, masked.
func redacted(u *url.URL) string {
	c := *u
	if c.RawQuery != "" {
		c.RawQuery = "xxxxx"
	}
	c.Fragment, c.RawFragment = "", ""
	return c.Redacted()
}

// Host is the registry host of the Harbor instance, which every target starts
// with.
func (c *Client) Host() string { return c.base.Host }

func (c *Client) Insecure() bool { return c.base.Scheme == "http" }

func (c *Client) Credentials() (string, string) { return c.user, c.pass }

// StatusError is a Harbor answer with an unexpected status.
type StatusError struct {
	Method, Path string
	Status       int
	Body         string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("harbor %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) (int, error) {
	u := *c.base
	u.Path = "/api/v2.0" + path
	u.RawQuery = query.Encode()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return 0, err
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return resp.StatusCode, &StatusError{Method: method, Path: path, Status: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return resp.StatusCode, nil
	}
	return resp.StatusCode, json.NewDecoder(resp.Body).Decode(out)
}

// list reads every page of a list endpoint.
func list[T any](ctx context.Context, c *Client, path string, query url.Values) ([]T, error) {
	var all []T
	for page := 1; page <= maxPages; page++ {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("page", strconv.Itoa(page))
		q.Set("page_size", strconv.Itoa(pageSize))
		var items []T
		if _, err := c.do(ctx, http.MethodGet, path, q, nil, &items); err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) < pageSize {
			return all, nil
		}
	}
	return nil, fmt.Errorf("harbor %s: more than %d pages", path, maxPages)
}

type project struct {
	ID         int    `json:"project_id"`
	Name       string `json:"name"`
	RegistryID int    `json:"registry_id"`
}

type registry struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

// ProxyCaches maps the canonical upstream host of every proxy cache project
// to "<Harbor host>/<project>". With several projects for one upstream, the
// oldest (lowest id) wins, so the choice is stable.
func (c *Client) ProxyCaches(ctx context.Context) (map[string]string, error) {
	projects, err := list[project](ctx, c, "/projects", nil)
	if err != nil {
		return nil, err
	}
	regs, err := list[registry](ctx, c, "/registries", nil)
	if err != nil {
		return nil, err
	}
	hosts := map[int]string{}
	for _, r := range regs {
		if u, err := url.Parse(r.URL); err == nil && u.Host != "" {
			hosts[r.ID] = images.CanonicalHost(u.Host)
		}
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].ID < projects[j].ID })
	out := map[string]string{}
	for _, p := range projects {
		host, ok := hosts[p.RegistryID]
		if p.RegistryID <= 0 || !ok {
			continue
		}
		if _, taken := out[host]; !taken {
			out[host] = c.Host() + "/" + p.Name
		}
	}
	return out, nil
}

// Harbor's name rules: a project name matches projectName
// (src/pkg/project/manager.go), a registry endpoint name has at most 64 bytes
// (src/controller/registry). The longest prefix is "proxy-", the longer
// registry prefix "auto-" plus a slug must fit 64.
var projectName = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*$`)

const maxSlug = 64 - len("auto-")

// Slug turns a registry host into the part of the Harbor names derived from
// it: the host with . and : replaced by -. When that breaks a Harbor name
// rule, as an xn-- label, a doubled hyphen or a long host does, it is the
// host's letters and digits, shortened, and a hash of the host, so it stays
// distinct.
func Slug(host string) string {
	_, host = normalizeHost(host)
	s := strings.NewReplacer(".", "-", ":", "-").Replace(host)
	if len(s) <= maxSlug && projectName.MatchString("proxy-"+s) {
		return s
	}
	sum := sha256.Sum256([]byte(host))
	h := hex.EncodeToString(sum[:4])
	words := strings.FieldsFunc(host, func(r rune) bool { return !('a' <= r && r <= 'z' || '0' <= r && r <= '9') })
	base := strings.Join(words, "-")
	if n := maxSlug - len(h) - 1; len(base) > n {
		base = strings.TrimRight(base[:n], "-")
	}
	if base == "" {
		return h
	}
	return base + "-" + h
}

// endpoint returns the Harbor registry type and URL for an upstream host.
func endpoint(host string) (typ, rawURL string) {
	switch images.CanonicalHost(host) {
	case images.DockerHub:
		return "docker-hub", "https://hub.docker.com"
	case "ghcr.io":
		return "github-ghcr", "https://ghcr.io"
	}
	// gcr.io gets docker-registry too: Harbor's google-gcr endpoint reports
	// unhealthy without a service account key, and creating it fails.
	return "docker-registry", "https://" + host
}

// EnsureProxyCache returns the proxy cache project for host. When none
// exists, it creates the registry endpoint auto-<host> and the private proxy
// cache project proxy-<host> on it. Either one existing already (HTTP 409)
// is success only when it is the one this host needs: names are slugs, and
// a.b, a-b and a:b share one.
func (c *Client) EnsureProxyCache(ctx context.Context, host string) (string, error) {
	_, host = normalizeHost(host)
	existing, err := c.ProxyCaches(ctx)
	if err != nil {
		return "", err
	}
	if target, ok := existing[images.CanonicalHost(host)]; ok {
		return strings.TrimPrefix(target, c.Host()+"/"), nil
	}
	regName, projName := "auto-"+Slug(host), "proxy-"+Slug(host)
	typ, upstream := endpoint(host)
	status, err := c.do(ctx, http.MethodPost, "/registries", nil,
		map[string]any{"name": regName, "type": typ, "url": upstream, "insecure": false}, nil)
	if err != nil && status != http.StatusConflict {
		return "", err
	}
	regs, err := list[registry](ctx, c, "/registries", url.Values{"q": {"name=" + regName}})
	if err != nil {
		return "", err
	}
	var reg *registry
	for i := range regs {
		if regs[i].Name == regName {
			reg = &regs[i]
		}
	}
	if reg == nil {
		return "", errors.New("harbor: registry endpoint " + regName + " not found after creating it")
	}
	if u, err := url.Parse(reg.URL); err != nil || images.CanonicalHost(u.Host) != images.CanonicalHost(host) {
		return "", fmt.Errorf("harbor: registry endpoint %s exists for %s, not %s", regName, reg.URL, host)
	}
	status, err = c.do(ctx, http.MethodPost, "/projects", nil, map[string]any{
		"project_name": projName,
		"registry_id":  reg.ID,
		"metadata":     map[string]string{"public": "false", "max_upstream_conn": "-1"},
	}, nil)
	if err != nil && status != http.StatusConflict {
		return "", err
	}
	projects, err := list[project](ctx, c, "/projects", url.Values{"q": {"name=" + projName}})
	if err != nil {
		return "", err
	}
	for _, p := range projects {
		if p.Name == projName {
			if p.RegistryID != reg.ID {
				return "", fmt.Errorf("harbor: project %s exists on registry endpoint %d, not on %s", projName, p.RegistryID, regName)
			}
			return projName, nil
		}
	}
	return "", errors.New("harbor: project " + projName + " not found after creating it")
}

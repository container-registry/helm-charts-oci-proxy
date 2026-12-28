package harbor

import (
	dlist "container/list"
	"context"
	"fmt"
	"net"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"golang.org/x/net/publicsuffix"
)

const (
	// provisionTimeout bounds the API calls that create one proxy cache.
	provisionTimeout = 30 * time.Second
	// retryAfter spaces attempts for one host, so charts that keep naming a
	// host Harbor refuses do not turn into a request per chart.
	retryAfter = 5 * time.Minute
	// provisionWorkers and provisionQueue bound the work in flight; a host
	// that does not fit is tried again by a later chart.
	provisionWorkers = 2
	provisionQueue   = 64
	// maxTracked bounds the hosts whose last attempt is remembered; the
	// oldest is forgotten first.
	maxTracked = 1024
)

// Registries Harbor can only proxy with per-account credentials.
var (
	ecrHost = regexp.MustCompile(`^[^.]+\.dkr\.ecr\.[^.]+\.amazonaws\.com(\.cn)?$`)
	acrHost = regexp.MustCompile(`^[^.]+\.azurecr\.io$`)
)

// ParseHostPatterns parses AUTO_PROVISION_HOSTS: comma-separated host[:port]
// patterns in path.Match syntax, such as quay.io,*.gcr.io.
func ParseHostPatterns(s string) ([]string, error) {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if _, err := path.Match(p, ""); err != nil || strings.ContainsAny(p, "/ ") {
			return nil, fmt.Errorf("AUTO_PROVISION_HOSTS pattern %q is not a host pattern such as *.gcr.io", p)
		}
		name, full := normalizeHost(p)
		if net.ParseIP(name) != nil && strings.Contains(name, ":") {
			// Unescaped, the brackets of an IPv6 literal are a character class.
			full = strings.NewReplacer("[", `\[`, "]", `\]`).Replace(full)
		}
		out = append(out, full)
	}
	return out, nil
}

// normalizeHost lowercases host[:port] and drops the trailing dots of a fully
// qualified name, which resolves like the name without them. It returns the
// name without port and IPv6 brackets, and the normalized host[:port]. Other
// brackets are kept: in a pattern they are a path.Match character class.
func normalizeHost(host string) (name, full string) {
	h := strings.ToLower(host)
	name, port := h, ""
	if hn, p, err := net.SplitHostPort(h); err == nil {
		name, port = hn, p
	}
	if ip := strings.TrimSuffix(strings.TrimPrefix(name, "["), "]"); net.ParseIP(ip) != nil {
		name = ip
	}
	name = strings.TrimRight(name, ".")
	switch {
	case port != "":
		full = net.JoinHostPort(name, port)
	case strings.Contains(name, ":"):
		full = "[" + name + "]"
	default:
		full = name
	}
	return name, full
}

// ProvisionConfig limits which upstream hosts get a proxy cache.
type ProvisionConfig struct {
	// Allow are host patterns (ParseHostPatterns); a host must match one.
	Allow []string
	// AllowPrivate permits IP addresses, single-label hosts and names
	// outside an ICANN top-level domain, which are refused by default because
	// a chart could make Harbor connect to internal services.
	AllowPrivate bool
	// Targets are the hosts static mappings point at, such as the host of an
	// IMAGE_MIRRORS target. They and the Harbor host get no proxy cache.
	Targets []string
}

// refusal says why a host gets no proxy cache, or "".
func (c ProvisionConfig) refusal(host string) string {
	name, h := normalizeHost(host)
	ip := net.ParseIP(name) != nil
	// Harbor dials the IDNA ASCII form of a host, which can spell an address
	// or a private name the checks below would not recognize.
	if !ip && !images.ValidHost(name) {
		return "not an ASCII host name"
	}
	if !c.AllowPrivate {
		switch {
		case ip:
			return "an IP address; set ALLOW_PRIVATE_NETWORKS=true to permit it"
		case !strings.Contains(name, "."), name == "localhost", privateSuffix(name), !icannTLD(name):
			return "not a public host name; set ALLOW_PRIVATE_NETWORKS=true to permit it"
		}
	}
	allowed := false
	for _, p := range c.Allow {
		if ok, _ := path.Match(p, h); ok {
			allowed = true
			break
		}
	}
	switch {
	case !allowed:
		return "not matched by AUTO_PROVISION_HOSTS"
	case ecrHost.MatchString(name):
		return "Amazon ECR needs per-account credentials"
	case acrHost.MatchString(name):
		return "Azure Container Registry needs per-account credentials"
	}
	return ""
}

// privateSuffixes are domains that never resolve on the public internet but
// commonly do inside a cluster or a LAN. Harbor resolves the host, not this
// proxy, so a public name that resolves to a private address is left to the
// AUTO_PROVISION_HOSTS allowlist.
var privateSuffixes = []string{".localhost", ".local", ".internal", ".svc", ".lan", ".home.arpa", ".localdomain"}

func privateSuffix(name string) bool {
	for _, s := range privateSuffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// icannTLD reports whether the last label of name is an ICANN top-level
// domain. Others, such as the default of kubernetes.default or the 1 of
// 127.1, resolve only through a search list or as an IPv4 shorthand. The
// probe label keeps a wildcard rule such as *.ck from hiding the TLD, and
// keeps private-section suffixes such as github.io out of the answer.
func icannTLD(name string) bool {
	tld := name[strings.LastIndex(name, ".")+1:]
	_, icann := publicsuffix.PublicSuffix("x." + tld)
	return icann
}

// Provisioner creates a Harbor proxy cache for every allowed upstream host
// that has no mapping. It runs in the background and never delays a chart.
type Provisioner struct {
	c     *Client
	src   *Source
	cfg   ProvisionConfig
	log   Logger
	queue chan string
	// own maps the host names of Harbor and of static targets to the
	// reason they get no proxy cache.
	own map[string]string

	mu sync.Mutex
	// attempts holds the last attempt per host, oldest first in order, so
	// the oldest is forgotten in constant time.
	attempts map[string]*dlist.Element
	order    dlist.List
}

type attempt struct {
	host string
	at   time.Time
}

// NewProvisioner starts the workers, which stop with ctx. src, when set, is
// read again after a project was created.
func NewProvisioner(ctx context.Context, c *Client, src *Source, cfg ProvisionConfig, log Logger) *Provisioner {
	p := &Provisioner{c: c, src: src, cfg: cfg, log: log, queue: make(chan string, provisionQueue), attempts: map[string]*dlist.Element{},
		own: map[string]string{}}
	// Any port: another port of these hosts is still not an upstream.
	for _, t := range cfg.Targets {
		name, _ := normalizeHost(t)
		p.own[name] = "a mirror target; a proxy cache of it would route its images through a private project"
	}
	if c != nil {
		name, _ := normalizeHost(c.Host())
		p.own[name] = "the Harbor this proxy maps to; a proxy cache of it would route its images through a private project"
	}
	for range provisionWorkers {
		go p.work(ctx)
	}
	return p
}

// maxLoggedRefusals bounds the hosts one refusal log line names.
const maxLoggedRefusals = 10

// Provision queues the hosts of references that were unmapped because no
// mapping exists. It never blocks. Refused hosts are logged in one line per
// call and are not tracked, so they cannot push allowed hosts out.
func (p *Provisioner) Provision(unmapped []images.Unmapped) {
	// Until Harbor was read once, its proxy caches look unmapped and would
	// be created again under the auto names.
	if p.src != nil && !p.src.Ready() {
		return
	}
	seen := map[string]bool{}
	var refused []string
	for _, u := range unmapped {
		if u.Reason != images.ReasonNoMapping || u.Host == "" {
			continue
		}
		// QUAY.IO. resolves like quay.io and gets its names and URL.
		_, host := normalizeHost(u.Host)
		if seen[host] {
			continue
		}
		seen[host] = true
		if reason := p.refusal(host); reason != "" {
			refused = append(refused, host+": "+reason)
			continue
		}
		if !p.due(host) {
			continue
		}
		select {
		case p.queue <- host:
		default:
			p.forget(host)
		}
	}
	if len(refused) == 0 {
		return
	}
	more := ""
	if n := len(refused) - maxLoggedRefusals; n > 0 {
		refused, more = refused[:maxLoggedRefusals], fmt.Sprintf("; and %d more", n)
	}
	p.log.Printf("not creating a Harbor proxy cache for %s%s", strings.Join(refused, "; "), more)
}

func (p *Provisioner) refusal(host string) string {
	name, _ := normalizeHost(host)
	if r, ok := p.own[name]; ok {
		return r
	}
	return p.cfg.refusal(host)
}

// due records an attempt for host unless one was made within retryAfter.
func (p *Provisioner) due(host string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if e, ok := p.attempts[host]; ok {
		a := e.Value.(*attempt)
		if now.Sub(a.at) < retryAfter {
			return false
		}
		a.at = now
		p.order.MoveToBack(e)
		return true
	}
	if len(p.attempts) >= maxTracked {
		oldest := p.order.Front()
		delete(p.attempts, oldest.Value.(*attempt).host)
		p.order.Remove(oldest)
	}
	p.attempts[host] = p.order.PushBack(&attempt{host: host, at: now})
	return true
}

func (p *Provisioner) tracked() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.attempts)
}

func (p *Provisioner) forget(host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.attempts[host]; ok {
		delete(p.attempts, host)
		p.order.Remove(e)
	}
}

func (p *Provisioner) work(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case host := <-p.queue:
			cctx, cancel := context.WithTimeout(ctx, provisionTimeout)
			project, err := p.c.EnsureProxyCache(cctx, host)
			cancel()
			if err != nil {
				p.log.Printf("warning: creating the Harbor proxy cache proxy-%s for %s failed: %v", Slug(host), host, err)
				continue
			}
			p.log.Printf("Harbor proxy cache %s for %s is in place", project, host)
			if p.src != nil {
				p.src.Invalidate()
			}
		}
	}
}

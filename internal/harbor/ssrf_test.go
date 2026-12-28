package harbor

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
)

func unmappedHosts(hosts ...string) []images.Unmapped {
	var u []images.Unmapped
	for _, h := range hosts {
		u = append(u, images.Unmapped{From: h + "/x:1", Reason: images.ReasonNoMapping, Host: h})
	}
	return u
}

var privateHosts = []string{"169.254.169.254", "10.0.0.1:2375", "127.0.0.1", "[::1]:5000", "localhost:5000", "registry", "svc.cluster.localhost", "8.8.8.8",
	"127.1", "0x7f.1", "registry.default.svc", "registry.default.svc.cluster.local", "nas.local", "metadata.google.internal", "router.home.arpa", "box.lan:5000"}

// Hosts come from chart values anyone can publish; creating endpoints for
// them would let a chart make Harbor connect to internal addresses.
func TestProvisionerRefusesPrivateHosts(t *testing.T) {
	f, c := newFake(t)
	lg := &lineLog{}
	p := NewProvisioner(t.Context(), c, nil, ProvisionConfig{Allow: []string{"*"}}, lg)
	p.Provision(unmappedHosts(privateHosts...))
	time.Sleep(300 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.posts) != 0 {
		t.Errorf("created %v", f.posts)
	}
}

// a.b, a-b and a:b share the slug a-b. A 409 for a name that belongs to
// another upstream is not success.
func TestEnsureProxyCacheSlugCollision(t *testing.T) {
	f, c := newFake(t)
	if _, err := c.EnsureProxyCache(t.Context(), "a-b.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.EnsureProxyCache(t.Context(), "a.b.example.com"); err == nil {
		t.Errorf("a.b.example.com accepted the endpoint of a-b.example.com: %v", f.registries)
	}
	// A project of the same name on another endpoint is not success either.
	f.mu.Lock()
	f.registries = append(f.registries, map[string]any{"id": 99, "name": "auto-c-example-com", "url": "https://c.example.com"})
	f.projects = append(f.projects, map[string]any{"project_id": 98, "name": "proxy-c-example-com", "registry_id": 1})
	f.mu.Unlock()
	if _, err := c.EnsureProxyCache(t.Context(), "c.example.com"); err == nil {
		t.Error("project proxy-c-example-com on another endpoint accepted")
	}
}

func posts(f *fakeAPI) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.posts...)
}

func waitPosts(t *testing.T, f *fakeAPI, n int) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(posts(f)) < n && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	return posts(f)
}

func TestProvisionerAllowPrivate(t *testing.T) {
	f, c := newFake(t)
	p := NewProvisioner(t.Context(), c, nil, ProvisionConfig{Allow: []string{"*"}, AllowPrivate: true}, &lineLog{})
	p.Provision(unmappedHosts("10.0.0.1:5000"))
	if got := waitPosts(t, f, 2); len(got) != 2 {
		t.Errorf("posts %v", got)
	}
}

func TestProvisionerAllowlist(t *testing.T) {
	f, c := newFake(t)
	lg := &lineLog{}
	p := NewProvisioner(t.Context(), c, nil, ProvisionConfig{Allow: []string{"quay.io", "*.gcr.io"}}, lg)
	p.Provision(unmappedHosts("quay.io", "eu.gcr.io", "evil.example.com", "gcr.io"))
	got := waitPosts(t, f, 4)
	time.Sleep(100 * time.Millisecond)
	got = posts(f)
	all := strings.Join(got, "\n")
	if len(got) != 4 || !strings.Contains(all, "auto-quay-io") || !strings.Contains(all, "auto-eu-gcr-io") {
		t.Errorf("posts %v", got)
	}
	logs := lg.String()
	for _, h := range []string{"evil.example.com", "gcr.io: not matched"} {
		if !strings.Contains(logs, h) {
			t.Errorf("log does not name %s:\n%s", h, logs)
		}
	}
}

// Every distinct host of every chart used to get its own goroutine and stay
// in the attempts map forever.
func TestProvisionerIsBounded(t *testing.T) {
	_, c := newFake(t)
	p := NewProvisioner(t.Context(), c, nil, ProvisionConfig{Allow: []string{"*"}}, &lineLog{})
	before := runtime.NumGoroutine()
	var hosts []string
	for i := range 5000 {
		hosts = append(hosts, fmt.Sprintf("r%d.example.com", i))
	}
	p.Provision(unmappedHosts(hosts...))
	if g := runtime.NumGoroutine() - before; g > 50 {
		t.Errorf("%d goroutines started", g)
	}
}

// Provision forgets the hosts that did not fit the queue, so only due itself
// can fill the attempts map; past maxTracked it forgets the oldest host.
func TestProvisionerAttemptsAreBounded(t *testing.T) {
	p := NewProvisioner(t.Context(), nil, nil, ProvisionConfig{}, &lineLog{})
	for i := range maxTracked + 10 {
		if !p.due(fmt.Sprintf("r%d.example.com", i)) {
			t.Fatalf("host %d not due", i)
		}
	}
	if n := p.tracked(); n != maxTracked {
		t.Errorf("%d hosts tracked, want %d", n, maxTracked)
	}
	if p.due("r1030.example.com") {
		t.Error("a host attempted just now is due again")
	}
}

func TestParseHostPatterns(t *testing.T) {
	if got, err := ParseHostPatterns(" quay.io, *.GCR.io ,"); err != nil || strings.Join(got, ",") != "quay.io,*.gcr.io" {
		t.Errorf("%v %v", got, err)
	}
	for _, bad := range []string{"[", "quay.io/x", "a b"} {
		if _, err := ParseHostPatterns(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A character class at either end of a pattern is path.Match syntax, not the
// brackets of an IPv6 literal; those have to match literally.
func TestParseHostPatternsKeepsCharacterClasses(t *testing.T) {
	got, err := ParseHostPatterns("[a-z]*.gcr.io,registry[0-9],[fd00::1]:5000,[fd00::2]")
	if err != nil || strings.Join(got, ",") != `[a-z]*.gcr.io,registry[0-9],\[fd00::1\]:5000,\[fd00::2\]` {
		t.Fatalf("%v %v", got, err)
	}
	c := ProvisionConfig{Allow: got, AllowPrivate: true}
	for _, h := range []string{"eu.gcr.io", "registry7", "[fd00::1]:5000", "[fd00::2]"} {
		if r := c.refusal(h); r != "" {
			t.Errorf("%s refused: %s", h, r)
		}
	}
	if c.refusal("f:5000") == "" {
		t.Error("an IPv6 pattern matched as a character class")
	}
}

// A fully qualified name with its trailing dot resolves like the name without
// it, so it must be refused and allowed the same way.
func TestRefusalIgnoresTrailingDot(t *testing.T) {
	open := ProvisionConfig{Allow: []string{"*"}}
	for _, h := range []string{"localhost.", "LOCALHOST.:5000", "metadata.google.internal.", "foo.svc.", "127.0.0.1.", "127.1.",
		"registry.", "registry.default.svc.cluster.local.", "localhost.."} {
		if open.refusal(h) == "" {
			t.Errorf("%s not refused", h)
		}
	}
	listed := ProvisionConfig{Allow: []string{"quay.io", "*.gcr.io", "ghcr.io:443"}}
	for _, h := range []string{"quay.io.", "Quay.IO.", "eu.gcr.io.", "ghcr.io.:443"} {
		if r := listed.refusal(h); r != "" {
			t.Errorf("%s refused: %s", h, r)
		}
	}
	if r := (ProvisionConfig{Allow: []string{"*"}}).refusal("123456789012.dkr.ecr.us-east-1.amazonaws.com."); !strings.Contains(r, "ECR") {
		t.Errorf("ECR with a trailing dot: %q", r)
	}
	dotted, err := ParseHostPatterns("quay.io.,*.gcr.io.:5000")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"quay.io", "eu.gcr.io:5000"} {
		if r := (ProvisionConfig{Allow: dotted}).refusal(h); r != "" {
			t.Errorf("pattern with a trailing dot does not match %s: %s", h, r)
		}
	}
}

// Harbor's net/http dials the IDNA ASCII form of a host, so fullwidth digits,
// an ideographic full stop or fullwidth letters reach the address they spell.
// Two-label names such as kubernetes.default resolve through the pod's DNS
// search list.
func TestRefusalUnicodeAndClusterNames(t *testing.T) {
	open := ProvisionConfig{Allow: []string{"*"}}
	for _, h := range []string{"１０.０.０.１:2375", "127.0.0。1", "registry.default.ｓｖｃ", "ｑｕａｙ.io",
		"kubernetes.default", "harbor-core.harbor", "harbor-core.harbor:80", "kubernetes.default.svc.cluster", "my-svc.corp"} {
		if open.refusal(h) == "" {
			t.Errorf("%s not refused", h)
		}
	}
	private := ProvisionConfig{Allow: []string{"*"}, AllowPrivate: true}
	for _, h := range []string{"１０.０.０.１:2375", "127.0.0。1", "registry.default.ｓｖｃ"} {
		if private.refusal(h) == "" {
			t.Errorf("%s not refused with ALLOW_PRIVATE_NETWORKS=true", h)
		}
	}
	for _, h := range []string{"quay.io", "eu.gcr.io", "registry.k8s.io", "public.ecr.aws", "ghcr.io:443", "registry.example.com:5000", "cr.example.ck", "xn--bcher-kva.ch"} {
		if r := open.refusal(h); r != "" {
			t.Errorf("%s refused: %s", h, r)
		}
	}
}

// A refused host must not take a slot of the attempts table: with the table
// full every reference cost an eviction scan and pushed out allowed hosts,
// which were then retried early. Refusals are logged once per call.
func TestProvisionerRefusalsDoNotFillAttempts(t *testing.T) {
	f, c := newFake(t)
	lg := &lineLog{}
	p := NewProvisioner(t.Context(), c, nil, ProvisionConfig{Allow: []string{"quay.io"}}, lg)
	p.Provision(unmappedHosts("quay.io"))
	waitPosts(t, f, 2)
	var refused []string
	for i := range 2 * maxTracked {
		refused = append(refused, fmt.Sprintf("r%d.example.com", i), fmt.Sprintf("r%d.example.com", i))
	}
	p.Provision(unmappedHosts(refused...))
	if n := p.tracked(); n != 1 {
		t.Errorf("%d hosts tracked, want 1", n)
	}
	if n := len(strings.Split(lg.String(), "\n")); n > 2 {
		t.Errorf("%d log lines for one call:\n%.500s", n, lg.String())
	}
	if !strings.Contains(lg.String(), "r0.example.com") || !strings.Contains(lg.String(), "not matched by AUTO_PROVISION_HOSTS") {
		t.Errorf("refusal not logged:\n%.500s", lg.String())
	}
	p.Provision(unmappedHosts("quay.io"))
	time.Sleep(100 * time.Millisecond)
	if got := posts(f); len(got) != 2 {
		t.Errorf("quay.io retried within retryAfter: %v", got)
	}
}

func BenchmarkProvisionerDueFull(b *testing.B) {
	p := NewProvisioner(b.Context(), nil, nil, ProvisionConfig{}, &lineLog{})
	for i := range maxTracked {
		p.due(fmt.Sprintf("r%d.example.com", i))
	}
	b.ResetTimer()
	for i := range b.N {
		p.due(fmt.Sprintf("n%d.example.com", i))
	}
}

// A proxy cache of the Harbor itself, or of a static mirror target, would
// route every reference to it through a private project the cluster pulls
// anonymously.
func TestProvisionerRefusesHarborAndTargetHosts(t *testing.T) {
	f, c := newFake(t)
	lg := &lineLog{}
	p := NewProvisioner(t.Context(), c, nil, ProvisionConfig{Allow: []string{"*"}, AllowPrivate: true, Targets: []string{"Mirror.Example.com:5000"}}, lg)
	harborName, _, _ := strings.Cut(c.Host(), ":")
	p.Provision(unmappedHosts(c.Host(), harborName, "mirror.example.com", "MIRROR.example.com.:443"))
	time.Sleep(200 * time.Millisecond)
	if got := posts(f); len(got) != 0 {
		t.Errorf("created %v", got)
	}
	for _, want := range []string{c.Host() + ": the Harbor", "mirror.example.com: a mirror target"} {
		if !strings.Contains(lg.String(), want) {
			t.Errorf("log does not contain %q:\n%s", want, lg.String())
		}
	}
}

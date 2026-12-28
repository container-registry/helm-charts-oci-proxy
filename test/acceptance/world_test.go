//go:build acceptance

package acceptance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/helper"
	"github.com/cucumber/godog"
)

const (
	annRewritten = "io.container-registry.chartproxy.images.rewritten"
	annUnmapped  = "io.container-registry.chartproxy.images.unmapped"
)

// world is the state of one scenario. Every scenario gets its own proxy
// process, CONNECT proxy, fake Harbor and static mirror.
type world struct {
	dir  string
	tags map[string]bool

	connect   *connectProxy
	harbor    *harborAPI
	fake      *fakeHarbor   // nil against a real Harbor (@harbor)
	shared    *sharedHarbor // nil against the fake Harbor
	harborSrv *httptest.Server
	mirror    *recordingRegistry
	mirrorSrv *httptest.Server

	proxy *proxyProc
	logs  []string
	seq   int

	pull          *pulledChart
	pulls         map[string]*pulledChart
	render        *rendered
	ownChart      *rendered
	manifest      *servedManifest
	firstManifest map[string]*servedManifest
	layer         []byte
	digests       map[string]string
	noted         map[string]int64
	upstreamCache map[string][]byte
}

func (w *world) network() bool { return w.tags["@network"] || w.tags["@harbor"] }

func initScenario(sc *godog.ScenarioContext) {
	w := &world{}
	sc.Before(func(ctx context.Context, s *godog.Scenario) (context.Context, error) {
		return ctx, w.setUp(s)
	})
	sc.After(func(ctx context.Context, s *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			fmt.Printf("\n--- proxy log of %q ---\n%s--- end of proxy log ---\n", s.Name, w.proxyLog())
		}
		return ctx, w.tearDown()
	})
	registerProxySteps(sc, w)
	registerChartSteps(sc, w)
	registerHarborSteps(sc, w)
}

func (w *world) setUp(s *godog.Scenario) error {
	w.tags = map[string]bool{}
	for _, t := range s.Tags {
		w.tags[t.Name] = true
	}
	w.pulls = map[string]*pulledChart{}
	w.firstManifest = map[string]*servedManifest{}
	w.digests = map[string]string{}
	w.noted = map[string]int64{}
	w.upstreamCache = map[string][]byte{}
	var err error
	if w.dir, err = os.MkdirTemp(suite.dir, "scenario-"); err != nil {
		return err
	}
	if w.connect, err = newConnectProxy(); err != nil {
		return err
	}
	w.connect.passthrough = w.network()
	w.connect.route(hostCharts, suite.charts.srv)
	if !w.tags["@network"] {
		w.connect.route(hostJetstack, suite.charts.srv)
	}
	w.mirror = newRecordingRegistry()
	w.mirrorSrv = startTLSServer(w.mirror)
	w.connect.route(hostMirror, w.mirrorSrv)
	if w.tags["@harbor"] {
		if w.harbor, err = realHarborFromEnv(w.upstreamClient()); err != nil {
			return err
		}
		if w.shared, err = newSharedHarbor(w.harbor.base); err != nil {
			return err
		}
		w.harborSrv = startTLSServer(w.shared)
		w.connect.route(w.harbor.host(), w.harborSrv)
		existing, err := w.harbor.names()
		if err != nil {
			return err
		}
		w.shared.setExisting(existing)
		return nil
	}
	w.fake = newFakeHarbor()
	w.harborSrv = startTLSServer(w.fake)
	w.connect.route(hostHarbor, w.harborSrv)
	w.harbor = &harborAPI{base: "https://" + hostHarbor, adminUser: "admin", adminPass: "Harbor12345", client: w.upstreamClient()}
	return nil
}

// tearDown fails the scenario when a real Harbor cannot be cleaned up, as
// the next run would take what is left for somebody else's.
func (w *world) tearDown() error {
	w.stopProxy()
	var cleanErr error
	if w.shared != nil {
		if err := w.harbor.cleanUp(w.shared.createdNames()); err != nil {
			cleanErr = fmt.Errorf("cleaning up Harbor: %w", err)
		}
	}
	if w.harborSrv != nil {
		w.harborSrv.Close()
	}
	if w.fake != nil {
		w.fake.reg.close()
	}
	if w.mirrorSrv != nil {
		w.mirrorSrv.Close()
		w.mirror.close()
	}
	if w.connect != nil {
		w.connect.close()
	}
	if os.Getenv("ACCEPTANCE_KEEP") == "" && w.dir != "" {
		os.RemoveAll(w.dir)
	}
	return cleanErr
}

// expand replaces the placeholders a scenario cannot know in advance.
func (w *world) expand(s string) string {
	if w.harbor != nil {
		s = strings.ReplaceAll(s, "<harbor host>", w.harbor.host())
		s = strings.ReplaceAll(s, "<robot-secret>", w.harbor.robotPass)
	}
	return s
}

// servedManifest is a manifest GET against the proxy, as curl in chapter 4 does it.
type servedManifest struct {
	chartRef, version string
	status            int
	digest            string
	raw               []byte
	Layers            []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
	} `json:"layers"`
	Annotations map[string]string `json:"annotations"`
}

const chartLayerMediaType = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"

func (w *world) fetchManifest(chartRef, version, query string) (*servedManifest, error) {
	if err := w.proxyReady(); err != nil {
		return nil, err
	}
	u := fmt.Sprintf("http://%s/v2/%s/manifests/%s", w.proxy.addr, chartRef, helper.VersionToTag(version))
	if query != "" {
		u += "?" + query
	}
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json")
	resp, err := (&http.Client{Timeout: 90 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	m := &servedManifest{chartRef: chartRef, version: version, status: resp.StatusCode, digest: resp.Header.Get("Docker-Content-Digest")}
	if m.raw, err = io.ReadAll(resp.Body); err != nil {
		return nil, err
	}
	w.manifest = m
	if m.status != http.StatusOK {
		return m, nil
	}
	if err := json.Unmarshal(m.raw, m); err != nil {
		return nil, fmt.Errorf("manifest of %s %s: %w", chartRef, version, err)
	}
	if _, seen := w.firstManifest[chartRef]; !seen {
		w.firstManifest[chartRef] = m
	}
	return m, nil
}

func (w *world) okManifest() (*servedManifest, error) {
	m := w.manifest
	if m == nil {
		return nil, fmt.Errorf("no manifest was fetched")
	}
	if m.status != http.StatusOK {
		return nil, fmt.Errorf("the proxy answered %d for %s %s: %s", m.status, m.chartRef, m.version, m.raw)
	}
	return m, nil
}

func (m *servedManifest) chartLayer() (string, error) {
	for _, l := range m.Layers {
		if l.MediaType == chartLayerMediaType {
			return l.Digest, nil
		}
	}
	return "", fmt.Errorf("manifest has no %s layer", chartLayerMediaType)
}

func (w *world) downloadBlob(chartRef, digest string) ([]byte, error) {
	if err := w.proxyReady(); err != nil {
		return nil, err
	}
	b, err := httpGet(&http.Client{Timeout: 90 * time.Second}, fmt.Sprintf("http://%s/v2/%s/blobs/%s", w.proxy.addr, chartRef, digest))
	if err != nil {
		return nil, err
	}
	return b, nil
}

func sha256Digest(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

type imageEntry struct {
	From       string   `json:"from"`
	To         string   `json:"to,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	TagAssumed bool     `json:"tagAssumed,omitempty"`
	Paths      []string `json:"paths,omitempty"`
}

// matches reports whether got is the entry e describes. Paths are compared
// only where a scenario states them.
func (e imageEntry) matches(got imageEntry) bool {
	return e.From == got.From && e.To == got.To && e.Reason == got.Reason && e.TagAssumed == got.TagAssumed &&
		(e.Paths == nil || slices.Equal(e.Paths, got.Paths))
}

func annotationKey(kind string) string {
	if kind == "rewritten" {
		return annRewritten
	}
	return annUnmapped
}

func (w *world) entries(kind string) ([]imageEntry, error) {
	m, err := w.okManifest()
	if err != nil {
		return nil, err
	}
	key := annotationKey(kind)
	v, ok := m.Annotations[key]
	if !ok {
		return nil, fmt.Errorf("the manifest has no annotation %s; annotations: %s", key, annotationNames(m.Annotations))
	}
	// Decision 5 of the design: rewritten is [{from, to}], unmapped is [{from, reason}].
	dec := json.NewDecoder(strings.NewReader(v))
	dec.DisallowUnknownFields()
	var out []imageEntry
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("annotation %s is not a JSON list of entries: %v: %s", key, err, v)
	}
	for _, e := range out {
		if e.From == "" || (kind == "rewritten") != (e.To != "") || (kind == "unmapped") != (e.Reason != "") {
			return nil, fmt.Errorf("annotation %s has a malformed entry %+v: %s", key, e, v)
		}
	}
	return out, nil
}

func annotationNames(a map[string]string) string {
	return strings.Join(slices.Sorted(maps.Keys(a)), ", ")
}

// within retries check until it succeeds or the timeout passes.
func within(timeout time.Duration, check func() error) error {
	deadline := time.Now().Add(timeout)
	for {
		err := check()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

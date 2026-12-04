//go:build acceptance

package acceptance

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/cli"
	"helm.sh/helm/v3/pkg/registry"
	"helm.sh/helm/v3/pkg/strvals"
	"sigs.k8s.io/yaml"
)

// pulledChart is the result of helm pull --untar through the proxy.
type pulledChart struct {
	chartRef, version string
	archive           []byte
	dir               string // the untarred chart directory
	digest            string // manifest digest, as helm pull prints it
	duration          time.Duration
}

func (w *world) helmSettings() (*cli.EnvSettings, *registry.Client, error) {
	s := cli.New()
	s.RepositoryCache = filepath.Join(w.dir, "helm", "cache")
	s.RepositoryConfig = filepath.Join(w.dir, "helm", "repositories.yaml")
	s.RegistryConfig = filepath.Join(w.dir, "helm", "registry.json")
	rc, err := registry.NewClient(
		registry.ClientOptPlainHTTP(),
		registry.ClientOptCredentialsFile(s.RegistryConfig),
		registry.ClientOptWriter(io.Discard),
	)
	return s, rc, err
}

// helmPull runs helm pull oci://<proxy>/<chartRef> --version <version>
// --plain-http --untar with Helm as a library.
func (w *world) helmPull(chartRef, version string) (*pulledChart, error) {
	if err := w.proxyReady(); err != nil {
		return nil, err
	}
	w.seq++
	dest := filepath.Join(w.dir, fmt.Sprintf("pull-%d", w.seq))
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, err
	}
	settings, rc, err := w.helmSettings()
	if err != nil {
		return nil, err
	}
	p := action.NewPullWithOpts(action.WithConfig(&action.Configuration{RegistryClient: rc, Log: func(string, ...any) {}}))
	p.Settings = settings
	p.Version = version
	p.DestDir = dest
	p.PlainHTTP = true
	start := time.Now()
	if _, err := p.Run("oci://" + w.proxy.addr + "/" + chartRef); err != nil {
		return nil, fmt.Errorf("helm pull %s --version %s: %w", chartRef, version, err)
	}
	pc := &pulledChart{chartRef: chartRef, version: version, duration: time.Since(start)}
	archives, _ := filepath.Glob(filepath.Join(dest, "*.tgz"))
	if len(archives) != 1 {
		return nil, fmt.Errorf("helm pull wrote %d archives to %s", len(archives), dest)
	}
	if pc.archive, err = os.ReadFile(archives[0]); err != nil {
		return nil, err
	}
	// helm pull --untar deletes the archive, so the test untars it itself.
	if err := chartutil.ExpandFile(filepath.Join(dest, "untar"), archives[0]); err != nil {
		return nil, err
	}
	dirs, _ := filepath.Glob(filepath.Join(dest, "untar", "*", "Chart.yaml"))
	if len(dirs) != 1 {
		return nil, fmt.Errorf("helm pull --untar wrote %d charts", len(dirs))
	}
	pc.dir = filepath.Dir(dirs[0])

	m, err := w.fetchManifest(chartRef, version, "")
	if err != nil {
		return nil, err
	}
	pc.digest = m.digest
	return pc, nil
}

type rendered struct {
	output string // manifests and hooks, as helm template prints them
	notes  string
	err    error
}

// renderChart is helm template (and helm install --dry-run=client) as a library.
func renderChart(path string, sets []string) *rendered {
	ch, err := loader.Load(path)
	if err != nil {
		return &rendered{err: err}
	}
	vals := map[string]any{}
	for _, s := range sets {
		if err := strvals.ParseInto(s, vals); err != nil {
			return &rendered{err: err}
		}
	}
	return install(ch, vals)
}

func renderChartValues(path, valuesYAML string) *rendered {
	ch, err := loader.Load(path)
	if err != nil {
		return &rendered{err: err}
	}
	vals := map[string]any{}
	if err := yaml.Unmarshal([]byte(valuesYAML), &vals); err != nil {
		return &rendered{err: err}
	}
	return install(ch, vals)
}

func install(c *chart.Chart, vals map[string]any) *rendered {
	inst := action.NewInstall(&action.Configuration{Log: func(string, ...any) {}})
	inst.DryRun = true
	inst.ClientOnly = true
	inst.Replace = true
	inst.ReleaseName = "rel"
	inst.Namespace = "default"
	// Outside the helm CLI the library falls back to Kubernetes v1.20, which
	// charts such as cert-manager (kubeVersion >= 1.22) refuse.
	kv, err := chartutil.ParseKubeVersion("v1.35.0")
	if err != nil {
		return &rendered{err: err}
	}
	inst.KubeVersion = kv
	rel, err := inst.Run(c, vals)
	if err != nil {
		return &rendered{err: err}
	}
	var b strings.Builder
	b.WriteString(rel.Manifest)
	for _, h := range rel.Hooks {
		fmt.Fprintf(&b, "\n---\n# Source: %s\n%s\n", h.Path, h.Manifest)
	}
	return &rendered{output: b.String(), notes: rel.Info.Notes}
}

// imageLine is what the guide greps for: grep -E 'image: |solver-image'.
var imageLine = regexp.MustCompile(`image: |solver-image`)

func (r *rendered) imageLines() []string {
	var out []string
	for _, l := range strings.Split(r.output, "\n") {
		if imageLine.MatchString(l) {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

// imageValue accepts every solver-image form imageLine keeps: =, : or a
// space before the value.
var imageValue = regexp.MustCompile(`(?:image: |solver-image[=:\s]\s*)"?([^"\s]+)"?`)

func (r *rendered) images() []string {
	var out []string
	for _, l := range r.imageLines() {
		if m := imageValue.FindStringSubmatch(l); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

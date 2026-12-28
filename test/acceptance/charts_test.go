//go:build acceptance

package acceptance

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/repo"
	"sigs.k8s.io/yaml"
)

// fixtureChart is one chart version served by the hermetic chart repositories.
type fixtureChart struct {
	host, repo string   // the index is at https://<host>/<repo>/index.yaml
	dir        string   // testdata/charts/<dir>
	create     string   // generated with chartutil.Create (helm create) instead of dir
	file       string   // archive path relative to the repo; default <name>-<version>.tgz
	nested     []string // fixture dirs embedded as charts/<name>-<version>.tgz archives
	ociOnly    []string // extra index versions listed only as oci:// URLs
}

var fixtureCharts = []fixtureChart{
	{host: hostJetstack, dir: "cert-manager", file: "charts/cert-manager-v1.17.1.tgz"},
	{host: hostCharts, repo: "bitnami", dir: "valkey", ociOnly: []string{"2.3.0"}},
	{host: hostCharts, repo: "demo", create: "demo"},
	{host: hostCharts, repo: "fixtures", dir: "edge"},
	{host: hostCharts, repo: "fixtures", dir: "umbrella", nested: []string{"nested"}},
	{host: hostCharts, repo: "fixtures", dir: "broken"},
	{host: hostCharts, repo: "fixtures", dir: "cloud"},
	{host: hostCharts, repo: "fixtures", dir: "multi"},
	{host: hostCharts, repo: "fixtures", dir: "dupes"},
	{host: hostCharts, repo: "fixtures", dir: "annotated"},
	{host: hostCharts, repo: "fixtures", dir: "private"},
	{host: hostCharts, repo: "fixtures", dir: "own"},
	{host: hostCharts, repo: "fixtures", dir: "names"},
	{host: hostCharts, repo: "fixtures", dir: "registry-keys"},
	{host: hostCharts, repo: "fixtures", dir: "image-maps"},
	{host: hostCharts, repo: "fixtures", dir: "parent-registry"},
	{host: hostCharts, repo: "fixtures", dir: "assumed-tag"},
	{host: hostCharts, repo: "fixtures", dir: "disabled"},
}

// fixedModTime keeps the packaged archives, and so their digests, stable.
var fixedModTime = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

type chartRepos struct {
	srv   *httptest.Server
	files map[string][]byte // "<host><path>" -> body
}

func newChartRepos(workDir string) (*chartRepos, error) {
	c := &chartRepos{files: map[string][]byte{}}
	indexes := map[string]*repo.IndexFile{}
	for _, f := range fixtureCharts {
		src := filepath.Join("testdata", "charts", f.dir)
		if f.create != "" {
			if err := os.MkdirAll(workDir, 0o755); err != nil {
				return nil, err
			}
			p, err := chartutil.Create(f.create, workDir)
			if err != nil {
				return nil, err
			}
			src = p
		}
		md, err := chartutil.LoadChartfile(filepath.Join(src, "Chart.yaml"))
		if err != nil {
			return nil, err
		}
		nested := map[string][]byte{}
		for _, n := range f.nested {
			ndir := filepath.Join("testdata", "charts", n)
			nmd, err := chartutil.LoadChartfile(filepath.Join(ndir, "Chart.yaml"))
			if err != nil {
				return nil, err
			}
			b, err := packChart(ndir, nmd.Name, nil)
			if err != nil {
				return nil, err
			}
			nested[fmt.Sprintf("charts/%s-%s.tgz", nmd.Name, nmd.Version)] = b
		}
		archive, err := packChart(src, md.Name, nested)
		if err != nil {
			return nil, fmt.Errorf("package %s: %w", src, err)
		}
		file := f.file
		if file == "" {
			file = fmt.Sprintf("%s-%s.tgz", md.Name, md.Version)
		}
		base := path.Join(f.host, f.repo)
		c.files[path.Join(base, file)] = archive
		idx := indexes[base]
		if idx == nil {
			idx = repo.NewIndexFile()
			indexes[base] = idx
		}
		sum := sha256.Sum256(archive)
		if err := idx.MustAdd(md, file, "", "sha256:"+hex.EncodeToString(sum[:])); err != nil {
			return nil, err
		}
		for _, v := range f.ociOnly {
			m := *md
			m.Version = v
			idx.Entries[md.Name] = append(idx.Entries[md.Name], &repo.ChartVersion{
				Metadata: &m,
				URLs:     []string{fmt.Sprintf("oci://registry-1.docker.io/bitnamicharts/%s:%s", md.Name, v)},
				Created:  fixedModTime,
			})
		}
	}
	for base, idx := range indexes {
		idx.SortEntries()
		b, err := yaml.Marshal(idx)
		if err != nil {
			return nil, err
		}
		c.files[path.Join(base, "index.yaml")] = b
	}
	c.srv = startTLSServer(http.HandlerFunc(c.serve))
	return c, nil
}

func (c *chartRepos) close() {
	if c != nil && c.srv != nil {
		c.srv.Close()
	}
}

func (c *chartRepos) serve(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	body, ok := c.files[host+r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, ".tgz") {
		w.Header().Set("Content-Type", "application/gzip")
	} else {
		w.Header().Set("Content-Type", "text/yaml")
	}
	w.Write(body)
}

// packChart writes a chart archive the way helm package lays it out: every
// entry below <name>/, Chart.yaml first, then the remaining files sorted.
func packChart(dir, name string, nested map[string][]byte) ([]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		files[filepath.ToSlash(rel)] = b
		return err
	})
	if err != nil {
		return nil, err
	}
	for k, v := range nested {
		files[k] = v
	}
	names := make([]string, 0, len(files))
	for k := range files {
		if k != "Chart.yaml" {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	names = append([]string{"Chart.yaml"}, names...)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, n := range names {
		b := files[n]
		hdr := &tar.Header{Name: name + "/" + n, Mode: 0o644, Size: int64(len(b)), ModTime: fixedModTime, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(b); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// upstreamArchive downloads a chart version the way the proxy does, from the
// index of its repository, so it works for hermetic and @network scenarios.
func (w *world) upstreamArchive(chartRef, version string) ([]byte, error) {
	key := chartRef + "@" + version
	if b, ok := w.upstreamCache[key]; ok {
		return b, nil
	}
	i := strings.LastIndex(chartRef, "/")
	repoPath, name := chartRef[:i], chartRef[i+1:]
	client := w.upstreamClient()
	indexURL := "https://" + repoPath + "/index.yaml"
	raw, err := httpGet(client, indexURL)
	if err != nil {
		return nil, err
	}
	idx := repo.NewIndexFile()
	if err := yaml.Unmarshal(raw, idx); err != nil {
		return nil, fmt.Errorf("parse %s: %w", indexURL, err)
	}
	cv, err := idx.Get(name, version)
	if err != nil {
		return nil, fmt.Errorf("%s %s in %s: %w", name, version, indexURL, err)
	}
	u, err := repo.ResolveReferenceURL("https://"+repoPath, cv.URLs[0])
	if err != nil {
		return nil, err
	}
	b, err := httpGet(client, u)
	if err != nil {
		return nil, err
	}
	w.upstreamCache[key] = b
	return b, nil
}

func httpGet(c *http.Client, u string) ([]byte, error) {
	resp, err := c.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s: %s", u, resp.Status, bytes.TrimSpace(b))
	}
	return b, nil
}

// archiveFile returns one file of a chart archive by its path below the
// chart directory, e.g. "values.yaml" or "charts/nested-0.1.0.tgz".
func archiveFile(archive []byte, rel string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("%s not in archive", rel)
		}
		if err != nil {
			return nil, err
		}
		if _, after, ok := strings.Cut(hdr.Name, "/"); ok && after == rel {
			return io.ReadAll(tr)
		}
	}
}

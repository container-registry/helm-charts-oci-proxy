package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
	"time"
)

func TestCheck_RecordsDuration(t *testing.T) {
	p := Package{Name: "demo", Version: "1.0.0"}
	p.Repository.URL = "oci://example.com/charts"
	r := (&checker{}).check(job{pkg: p, version: p.Version})
	if r.Class != classNA || r.Seconds <= 0 {
		t.Errorf("class %s, seconds %v; want %s and a positive duration", r.Class, r.Seconds, classNA)
	}
}

// A retry inside the proxy's error-cache TTL reads back the cached failure,
// so a transient upstream error would end as proxy-bug.
func TestDefaultRetryDelay_OutlastsProxyErrorCache(t *testing.T) {
	const proxyDefaultErrorTTL = 30 * time.Second // cmd/serve.go INDEX_ERROR_CACHE_TTL
	if defaultRetryDelay <= proxyDefaultErrorTTL {
		t.Errorf("defaultRetryDelay %s, want more than %s", defaultRetryDelay, proxyDefaultErrorTTL)
	}
}

// A text body whose 2048-byte limit falls inside a multi-byte rune is still text.
func TestPrintable_TruncatesAtRuneBoundary(t *testing.T) {
	body := []byte(strings.Repeat("a", 2047) + strings.Repeat("ä", 10))
	got := printable(body)
	if strings.HasPrefix(got, "<") || len(got) != 2047 {
		t.Errorf("printable returned %d bytes starting %q, want the 2047-byte text prefix", len(got), got[:min(len(got), 20)])
	}
}

// A -target without the docker: prefix was ignored without a word.
func TestValidTarget(t *testing.T) {
	for target, ok := range map[string]bool{"": true, "docker:chartproxy": true, "chartproxy": false, "docker:": false, "1234": false} {
		if err := validTarget(target); (err == nil) != ok {
			t.Errorf("validTarget(%q) = %v, want ok=%v", target, err, ok)
		}
	}
}

// helm rejects an OCI reference with uppercase letters; Artifact Hub lists
// https://SonarSource.github.io/helm-chart-sonarqube.
func TestRepoPath_LowercasesHost(t *testing.T) {
	if got := repoPath("https://SonarSource.github.io/helm-chart-sonarqube/"); got != "sonarsource.github.io/helm-chart-sonarqube" {
		t.Errorf("repoPath = %q", got)
	}
}

func tgz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A chart with rewritten images may differ from the upstream only in
// Chart.yaml, values.yaml and Images.lock files.
func TestSameUnrewrittenFiles(t *testing.T) {
	up := tgz(t, map[string]string{"c/Chart.yaml": "a", "c/values.yaml": "image: quay.io/x:1", "c/templates/d.yaml": "t", "c/charts/s/values.yaml": "v", "c/Images.lock": "l", "c/charts/s/Images.lock": "l"})
	ok := tgz(t, map[string]string{"c/Chart.yaml": "b", "c/values.yaml": "image: h.example.com/q/x:1", "c/templates/d.yaml": "t", "c/charts/s/values.yaml": "w", "c/Images.lock": "m", "c/charts/s/Images.lock": "m"})
	if err := sameUnrewrittenFiles(up, ok); err != nil {
		t.Errorf("rewritten values and Chart.yaml: %v", err)
	}
	bad := tgz(t, map[string]string{"c/Chart.yaml": "a", "c/values.yaml": "image: quay.io/x:1", "c/templates/d.yaml": "T", "c/extra": "x"})
	err := sameUnrewrittenFiles(up, bad)
	if err == nil {
		t.Fatal("a changed template, a missing and an added file passed")
	}
	for _, want := range []string{"changed c/templates/d.yaml", "missing c/charts/s/values.yaml", "added c/extra"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

// Only a chart directory's own Chart.yaml, values.yaml and Images.lock are rewritten;
// one under templates/ or files/ must stay as published.
func TestSameUnrewrittenFiles_OnlyChartDirFiles(t *testing.T) {
	up := tgz(t, map[string]string{"c/templates/values.yaml": "a", "c/files/Chart.yaml": "a", "c/files/Images.lock": "a", "c/charts/values.yaml": "a", "c/charts/s/charts/t/values.yaml": "a"})
	got := tgz(t, map[string]string{"c/templates/values.yaml": "b", "c/files/Chart.yaml": "b", "c/files/Images.lock": "b", "c/charts/values.yaml": "b", "c/charts/s/charts/t/values.yaml": "b"})
	err := sameUnrewrittenFiles(up, got)
	if err == nil {
		t.Fatal("changed files outside chart directories passed")
	}
	for _, want := range []string{"changed c/templates/values.yaml", "changed c/files/Chart.yaml", "changed c/files/Images.lock", "changed c/charts/values.yaml"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "c/charts/s/charts/t/values.yaml") {
		t.Errorf("a nested subchart's values.yaml is rewritable: %v", err)
	}
}

func tgzEntries(t *testing.T, hdrs ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, h := range hdrs {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A symlink or directory that changes, appears or disappears is a
// difference, also under a rewritable name.
func TestSameUnrewrittenFiles_NonRegularEntries(t *testing.T) {
	up := tgzEntries(t,
		&tar.Header{Name: "c/link", Typeflag: tar.TypeSymlink, Linkname: "a"},
		&tar.Header{Name: "c/values.yaml", Typeflag: tar.TypeSymlink, Linkname: "x"},
		&tar.Header{Name: "c/gone/", Typeflag: tar.TypeDir, Mode: 0o755})
	got := tgzEntries(t,
		&tar.Header{Name: "c/link", Typeflag: tar.TypeSymlink, Linkname: "b"},
		&tar.Header{Name: "c/values.yaml", Typeflag: tar.TypeSymlink, Linkname: "y"})
	err := sameUnrewrittenFiles(up, got)
	if err == nil {
		t.Fatal("changed symlinks and a missing directory passed")
	}
	for _, want := range []string{"changed c/link", "changed c/values.yaml", "missing c/gone"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

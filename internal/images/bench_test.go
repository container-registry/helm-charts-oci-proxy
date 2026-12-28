package images

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"testing"

	"go.yaml.in/yaml/v3"
)

// kpsValues is the values.yaml of kube-prometheus-stack 94.2.2, the largest
// values file among the charts of the bulk check.
func kpsValues(tb testing.TB) []byte {
	tb.Helper()
	f, err := os.Open("testdata/kube-prometheus-stack-94.2.2-values.yaml.gz")
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		tb.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

// largeValues repeats kube-prometheus-stack's values under distinct keys up
// to about the 5 MiB Helm allows for one file.
func largeValues(tb testing.TB) []byte {
	kps := kpsValues(tb)
	var b bytes.Buffer
	for i := 0; b.Len()+len(kps) < 5<<20; i++ {
		fmt.Fprintf(&b, "copy%d:\n", i)
		for _, line := range bytes.SplitAfter(kps, []byte("\n")) {
			if len(line) > 0 {
				b.WriteString("  ")
				b.Write(line)
			}
		}
	}
	return b.Bytes()
}

var benchMapping = NewMapping(map[string]string{"quay.io": "h.example.com/q", "docker.io": "h.example.com/d", "registry.k8s.io": "h.example.com/k"})

func BenchmarkRewriteValuesKubePrometheusStack(b *testing.B) {
	src := kpsValues(b)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	for b.Loop() {
		if _, _, _, err := RewriteValues(b.Context(), src, ".", Options{Mapping: benchMapping}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRewriteValues5MiB(b *testing.B) {
	src := largeValues(b)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	for b.Loop() {
		if _, _, _, err := RewriteValues(b.Context(), src, ".", Options{Mapping: benchMapping}); err != nil {
			b.Fatal(err)
		}
	}
}

// The work budget leaves real charts far below it, and still admits a file
// of the largest size Helm accepts.
func TestWorkBudgetFitsRealValues(t *testing.T) {
	for name, src := range map[string][]byte{"kube-prometheus-stack": kpsValues(t), "5 MiB": largeValues(t)} {
		var doc yaml.Node
		if err := yaml.Unmarshal(src, &doc); err != nil {
			t.Fatal(err)
		}
		s := newScanner(t.Context(), src, ".", Options{Mapping: benchMapping})
		s.rootRegistryKeys(&doc)
		s.walk(&doc, "", nil)
		s.finish()
		if s.err != nil {
			t.Fatalf("%s: %v", name, s.err)
		}
		t.Logf("%s: %d bytes, %d work steps (%.2f%% of the budget), %d findings", name, len(src), s.work, 100*float64(s.work)/workBudget, len(s.findings))
		if name == "kube-prometheus-stack" && s.work*100 > workBudget {
			t.Errorf("uses %d steps, more than 1%% of the budget", s.work)
		}
	}
}

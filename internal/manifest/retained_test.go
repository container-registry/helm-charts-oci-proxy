package manifest

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/opencontainers/go-digest"
)

// A held record keeps what a blob GET needs to rebuild the rewritten layer.
// For a large values.yaml with one rewritten registry that is the splice, not
// the file.
func TestImages_RecordKeepsSplicesNotFiles(t *testing.T) {
	values := strings.Repeat("# padding padding padding padding padding padding padding padding\n", 40000) +
		"image: quay.io/org/x:1\n" + strings.Repeat("# tail\n", 20000)
	tgz := tarballOf(t, [][2]string{
		{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
		{"demo/values.yaml", values},
	})
	f, _, _ := newImageFixture(t, tgz)
	_, body := f.manifest(t, "")
	d := manifestOf(t, body).Layers[0].Digest
	b, ok := f.m.findBlob(f.repo, d)
	if !ok {
		t.Fatal("layer not held")
	}
	if got := retained(b.replace); got > 4<<10 {
		t.Errorf("record retains %d bytes for a %d byte values.yaml", got, len(values))
	}
	layer := readLayer(t, f, d)
	if digest.FromBytes(layer) != d {
		t.Fatal("replayed layer does not match its digest")
	}
	_, files := archiveEntries(t, layer)
	if want := strings.Replace(values, "quay.io/org/x", "harbor.example.com/quay-proxy/org/x", 1); files["demo/values.yaml"] != want {
		t.Error("replayed values.yaml differs from the rewrite")
	}
}

func retained(m map[int][]images.Splice) int {
	n := 0
	for _, sp := range m {
		for _, s := range sp {
			n += len(s.Repl) + 24
		}
	}
	return n
}

func TestSpliceReaderMatchesApply(t *testing.T) {
	src := []byte("0123456789abcdef")
	for _, sp := range [][]images.Splice{
		{{Off: 0, Len: 2, Repl: "XY"}},
		{{Off: 0, Len: 0, Repl: "pre/"}, {Off: 4, Len: 3, Repl: ""}, {Off: 7, Len: 1, Repl: "long replacement"}},
		{{Off: 16, Len: 0, Repl: "end"}},
		{{Off: 10, Len: 6, Repl: "Z"}},
	} {
		for _, r := range []io.Reader{bytes.NewReader(src), iotest.OneByteReader(bytes.NewReader(src))} {
			got, err := io.ReadAll(&spliceReader{r: r, sp: sp})
			if want := images.Apply(src, sp); err != nil || string(got) != string(want) {
				t.Errorf("%+v: got %q, %v; want %q", sp, got, err, want)
			}
		}
	}
	if _, err := io.ReadAll(&spliceReader{r: bytes.NewReader(src[:5]), sp: []images.Splice{{Off: 4, Len: 3}}}); err == nil {
		t.Error("an entry shorter than its splices read without error")
	}
}

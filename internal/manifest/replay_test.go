package manifest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/opencontainers/go-digest"
)

type replayEntry struct {
	name string
	data string
	flag byte
	// size is the header's Size of a header-only entry, which carries no data.
	size int64
}

// flushingWriter ends a deflate block at each of the uncompressed offsets in
// at, as upstream compressors do at arbitrary points.
type flushingWriter struct {
	gz  *gzip.Writer
	at  []int64
	off int64
}

func (f *flushingWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		chunk := p
		if len(f.at) > 0 && f.at[0]-f.off < int64(len(p)) {
			chunk = p[:max(f.at[0]-f.off, 0)]
		}
		w, err := f.gz.Write(chunk)
		n += w
		f.off += int64(w)
		if err != nil {
			return n, err
		}
		p = p[len(chunk):]
		if len(f.at) > 0 && f.off >= f.at[0] {
			f.at = f.at[1:]
			if err := f.gz.Flush(); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

func replayArchive(t *testing.T, level int, entries []replayEntry, flushAt ...int64) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, level)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(&flushingWriter{gz: gz, at: flushAt})
	for _, e := range entries {
		hd := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.flag, Size: int64(len(e.data))}
		if e.flag == 0 {
			hd.Typeflag = tar.TypeReg
		} else {
			hd.Size, hd.Linkname = e.size, "target"
		}
		if err := tw.WriteHeader(hd); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// padding returns n bytes of YAML comments that compress poorly, so the
// upstream's deflate blocks end inside the entry.
func padding(r *rand.Rand, n int) string {
	var b strings.Builder
	for b.Len() < n {
		b.WriteString("# ")
		for range 70 {
			b.WriteByte(byte('a' + r.IntN(26)))
		}
		b.WriteString("\n")
	}
	return b.String()[:n-n%73] + strings.Repeat("\n", n%73)
}

func randomReplayChart(r *rand.Rand) (entries []replayEntry, implicit bool) {
	sizes := []int{0, 100, 40 << 10, 64<<10 - 300, 72 << 10, 100 << 10}
	values := []string{
		"",
		"image: quay.io/org/top:1\n",
		"image: gcr.io/unmapped/x:1\n",
		"{repository: nginx, registry: !!str\n/foo}\n#c",
		"image:\n  registry: quay.io\n  repository: org/a\n",
	}
	implicit = r.IntN(2) == 0
	top := padding(r, sizes[r.IntN(len(sizes))]) + values[r.IntN(len(values))]
	if r.IntN(2) == 0 {
		top = values[r.IntN(len(values))] + padding(r, sizes[r.IntN(len(sizes))])
	}
	entries = []replayEntry{
		{name: "demo/Chart.yaml", data: "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
		{name: "demo/values.yaml", data: top},
		{name: "demo/templates/cm.yaml", data: padding(r, sizes[r.IntN(len(sizes))])},
		{name: "demo/charts/sub/Chart.yaml", data: "apiVersion: v2\nname: sub\nversion: 0.1.0\n"},
		{name: "demo/charts/sub/values.yaml", data: values[r.IntN(len(values))] + padding(r, sizes[r.IntN(len(sizes))])},
	}
	for _, name := range []string{"demo/Images.lock", "demo/charts/sub/Images.lock"} {
		if r.IntN(2) == 0 {
			lock := padding(r, sizes[r.IntN(len(sizes))]) + lockOf([]string{"quay.io/org/a:1", "gcr.io/x/y:1"}[r.IntN(2)])
			entries = append(entries, replayEntry{name: name, data: lock})
		}
	}
	if r.IntN(2) == 0 {
		entries = append(entries, replayEntry{name: "demo/charts/link/values.yaml", flag: tar.TypeSymlink, size: int64(r.IntN(100))})
	}
	if r.IntN(2) == 0 {
		entries = append(entries, replayEntry{name: "demo/charts/link/Chart.yaml", flag: tar.TypeLink, size: int64(r.IntN(100))})
	}
	r.Shuffle(len(entries)-1, func(i, j int) { entries[i+1], entries[j+1] = entries[j+1], entries[i+1] })
	return entries, implicit
}

func prepareAndReplay(t *testing.T, tgz []byte, opt images.Options) (prepared, replayed []byte, replace map[int][]images.Splice, perr, rerr error) {
	t.Helper()
	pr := rewriteStream(context.Background(), io.NopCloser(bytes.NewReader(tgz)), rewritePlan{images: &opt}, &mockLogger{})
	prepared, perr = io.ReadAll(pr)
	_ = pr.Close()
	if perr != nil {
		return nil, nil, nil, perr, nil
	}
	if pr.err != nil {
		return nil, nil, nil, pr.err, nil
	}
	rr := replayStream(io.NopCloser(bytes.NewReader(tgz)), pr.res.replace)
	replayed, rerr = io.ReadAll(rr)
	_ = rr.Close()
	return prepared, replayed, pr.res.replace, nil, rerr
}

// A blob GET replays the splices a preparation stored and must produce the
// bytes the manifest's digest was taken of, whatever the archive holds.
func TestReplayReproducesPreparation(t *testing.T) {
	levels := []int{gzip.DefaultCompression, gzip.BestSpeed, gzip.BestCompression, gzip.NoCompression, gzip.HuffmanOnly}
	mapping := images.NewMapping(map[string]string{"quay.io": "harbor.example.com/quay-proxy", "docker.io": "harbor.example.com/hub"})
	iterations := 100
	if testing.Short() {
		iterations = 40
	}
	compared := 0
	for seed := range iterations {
		r := rand.New(rand.NewPCG(uint64(seed), 1))
		entries, implicit := randomReplayChart(r)
		var flushAt []int64
		for off := int64(r.IntN(70 << 10)); off < 600<<10; off += int64(1 + r.IntN(70<<10)) {
			flushAt = append(flushAt, off)
		}
		if r.IntN(2) == 0 {
			flushAt = []int64{65535}
		}
		tgz := replayArchive(t, levels[r.IntN(len(levels))], entries, flushAt...)
		prepared, replayed, replace, perr, rerr := prepareAndReplay(t, tgz, images.Options{Mapping: mapping, Implicit: implicit})
		if perr != nil {
			continue
		}
		compared++
		if rerr != nil || !bytes.Equal(prepared, replayed) {
			t.Fatalf("seed %d: replay differs from preparation (err %v, %d vs %d bytes, splices %v)", seed, rerr, len(replayed), len(prepared), describeSplices(replace))
		}
	}
	if compared < iterations/2 {
		t.Fatalf("only %d of %d charts prepared", compared, iterations)
	}
}

func describeSplices(m map[int][]images.Splice) string {
	var b strings.Builder
	for i, sp := range m {
		for _, s := range sp {
			fmt.Fprintf(&b, "[%d: off %d len %d +%d]", i, s.Off, s.Len, len(s.Repl))
		}
	}
	return b.String()
}

// The cases the review reproduced, kept explicit so they never depend on the
// random generator.
func TestReplayReproducesPreparation_Cases(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 7))
	mapping := images.NewMapping(map[string]string{"quay.io": "harbor.example.com/quay-proxy", "docker.io": "harbor.example.com/hub"})
	for name, tc := range map[string]struct {
		entries  []replayEntry
		implicit bool
	}{
		"unspliced values larger than 64 KiB": {entries: []replayEntry{
			{name: "demo/Chart.yaml", data: "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
			{name: "demo/values.yaml", data: padding(r, 72<<10)},
			{name: "demo/charts/sub/Chart.yaml", data: "apiVersion: v2\nname: sub\nversion: 0.1.0\n"},
			{name: "demo/charts/sub/values.yaml", data: "image: quay.io/org/sub:1\n"},
		}},
		"zero-length splice at the end of an entry": {implicit: true, entries: []replayEntry{
			{name: "demo/Chart.yaml", data: "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
			{name: "demo/values.yaml", data: "{repository: nginx, registry: !!str\n/foo}\n#c"},
		}},
		"Images.lock of the chart and a subchart": {entries: []replayEntry{
			{name: "demo/Chart.yaml", data: "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
			{name: "demo/Images.lock", data: padding(r, 72<<10) + lockOf("quay.io/org/top:1")},
			{name: "demo/charts/sub/Images.lock", data: lockOf("docker.io/org/sub:1") + padding(r, 72<<10)},
		}},
		"header-only entries named like chart files": {entries: []replayEntry{
			{name: "demo/Chart.yaml", data: "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
			{name: "demo/values.yaml", data: "image: quay.io/org/top:1\n"},
			{name: "demo/charts/link/values.yaml", flag: tar.TypeSymlink, size: 12},
			{name: "demo/charts/link/Chart.yaml", flag: tar.TypeLink, size: 40},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, level := range []int{gzip.DefaultCompression, gzip.BestSpeed, gzip.NoCompression} {
				tgz := replayArchive(t, level, tc.entries, 1000, 65535, 70000)
				prepared, replayed, replace, perr, rerr := prepareAndReplay(t, tgz, images.Options{Mapping: mapping, Implicit: tc.implicit})
				if perr != nil {
					t.Fatalf("level %d: preparation failed: %v", level, perr)
				}
				if rerr != nil || !bytes.Equal(prepared, replayed) {
					t.Fatalf("level %d: replay differs from preparation (err %v, %d vs %d bytes, splices %v)", level, rerr, len(replayed), len(prepared), describeSplices(replace))
				}
			}
		})
	}
}

// compress/flate shifts its window one call early when a Write ends at window
// offset 65535, which loses the history a match at offset 65274 refers to. A
// preparation that writes an entry whole and a replay that copies it as the
// upstream's decompressor returns it then compress differently, whenever the
// upstream's deflate block ends there.
func TestReplayReproducesPreparation_WriteBoundary(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 3))
	letters := make([]byte, 72<<10)
	for i := range letters {
		letters[i] = byte('a' + r.IntN(26))
	}
	// The values data starts at tar offset 1536, after Chart.yaml's header and
	// data block and its own header.
	const dataStart = 1536
	for at := 65268; at <= 65280; at++ {
		values := append([]byte("# "), letters...)
		values = append(values, '\n')
		copy(values[at-dataStart:at-dataStart+200], values[32510-dataStart:32510-dataStart+200])
		tgz := replayArchive(t, gzip.DefaultCompression, []replayEntry{
			{name: "demo/Chart.yaml", data: "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
			{name: "demo/values.yaml", data: string(values)},
			{name: "demo/charts/sub/Chart.yaml", data: "apiVersion: v2\nname: sub\nversion: 0.1.0\n"},
			{name: "demo/charts/sub/values.yaml", data: "image: quay.io/org/sub:1\n"},
		}, 65535)
		mapping := images.NewMapping(map[string]string{"quay.io": "harbor.example.com/quay-proxy"})
		prepared, replayed, replace, perr, rerr := prepareAndReplay(t, tgz, images.Options{Mapping: mapping})
		if perr != nil {
			t.Fatalf("match at %d: preparation failed: %v", at, perr)
		}
		if len(replace) == 0 {
			t.Fatalf("match at %d: nothing was rewritten", at)
		}
		if rerr != nil || !bytes.Equal(prepared, replayed) {
			t.Errorf("match at %d: replay differs from preparation (err %v, %s vs %s)", at, rerr, digest.FromBytes(replayed), digest.FromBytes(prepared))
		}
	}
}

package images

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// within fails the test when f takes longer than d. The inputs below take
// seconds to minutes with quadratic work and milliseconds without.
func within(t *testing.T, d time.Duration, f func()) {
	t.Helper()
	d *= raceSlowdown
	start := time.Now()
	f()
	if took := time.Since(start); took > d {
		t.Errorf("took %v, want under %v", took, d)
	}
}

// Locating a value decoded its line from the first column, so many values on
// one line took time quadratic in the line length.
func TestOneLineImagesAnnotationIsLinear(t *testing.T) {
	var b strings.Builder
	b.WriteString("name: a\nversion: 0.1.0\nannotations:\n  images: '[")
	for i := range 20000 {
		fmt.Fprintf(&b, "{name: n%d, image: ghcr.io/x/y%d:1}, ", i, i)
	}
	b.WriteString("]'\n")
	src := []byte(b.String())
	within(t, 5*time.Second, func() {
		splices, _, _ := RewriteChartYAML(t.Context(), src, "a", Options{Mapping: testMapping})
		if len(splices) != 20000 {
			t.Errorf("%d splices", len(splices))
		}
	})
}

func TestOneLineValuesIsLinear(t *testing.T) {
	var b strings.Builder
	b.WriteString("image: {")
	for i := range 20000 {
		fmt.Fprintf(&b, "c%d: ghcr.io/x/y%d:1, ", i, i)
	}
	b.WriteString("}\n")
	src := []byte(b.String())
	within(t, 5*time.Second, func() {
		splices, _, _, err := RewriteValues(t.Context(), src, ".", Options{Mapping: testMapping})
		if err != nil || len(splices) != 20000 {
			t.Errorf("%d splices, err %v", len(splices), err)
		}
	})
}

// The registry maps were deduplicated by a linear search each.
func TestManyRegistryMapsAreLinear(t *testing.T) {
	var b strings.Builder
	for i := range 100000 {
		fmt.Fprintf(&b, "x%d:\n  hub: h\n", i)
	}
	src := []byte(b.String())
	within(t, 5*time.Second, func() {
		_, _, layout, err := RewriteValues(t.Context(), src, ".", Options{Mapping: testMapping})
		if err != nil || len(layout.Registries) != 100000 {
			t.Errorf("%d registries, err %v", len(layout.Registries), err)
		}
	})
}

func TestImagesAnnotationStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var b strings.Builder
	b.WriteString("name: a\nannotations:\n  images: |\n")
	for i := range 5000 {
		fmt.Fprintf(&b, "    - image: ghcr.io/x/y%d:1\n", i)
	}
	if splices, _, _ := RewriteChartYAML(ctx, []byte(b.String()), "a", Options{Mapping: testMapping}); len(splices) != 0 {
		t.Fatalf("%d splices after the context ended", len(splices))
	}
}

// column agrees with decoding the line from its start.
func TestSourceColumnMatchesDecoding(t *testing.T) {
	line := strings.Repeat("aé€😀", 300) + "\n" + strings.Repeat("x", 700)
	s := newSource([]byte(line))
	for i := range s.lineStarts {
		for col := range 1300 {
			want, wantOK := s.lineStarts[i], true
			for c := 0; c < col; c++ {
				if want >= len(s.b) {
					want, wantOK = 0, false
					break
				}
				_, size := utf8.DecodeRune(s.b[want:])
				want += size
			}
			if got, ok := s.column(i, col); got != want || ok != wantOK {
				t.Fatalf("line %d column %d: %d %v, want %d %v", i, col, got, ok, want, wantOK)
			}
		}
	}
}

// One conflicting reader of a scalar many maps share drops them all; the
// work counted is linear in the number of maps.
func TestSharedScalarConflictIsLinear(t *testing.T) {
	const n = 20000
	var b strings.Builder
	b.WriteString("a: {registry: &r docker.io, repository: &n nginx}\n")
	for i := range n {
		fmt.Fprintf(&b, "m%d: {registry: *r, repository: *n, tag: \"%d\"}\n", i, i)
	}
	b.WriteString("last: {registry: quay.io, repository: *n}\n")
	src := []byte(b.String())
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		t.Fatal(err)
	}
	s := newScanner(t.Context(), src, ".", Options{Mapping: testMapping})
	s.walk(&doc, "", nil)
	walked := s.work
	s.finish()
	if s.err != nil || len(s.edits) != 0 {
		t.Fatalf("%d edits, err %v", len(s.edits), s.err)
	}
	if finish := s.work - walked; finish > 10*n {
		t.Errorf("finish took %d work steps for %d maps", finish, n)
	}
	rep := Resolve(s.findings, func(string) string { return "" })
	if len(rep.Rewritten) != 0 || len(rep.Unmapped) != n+2 {
		t.Errorf("%d rewritten, %d unmapped", len(rep.Rewritten), len(rep.Unmapped))
	}
}

package manifest

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
)

// manyAnnotatedSubcharts is a chart with n subcharts that each have an images
// annotation, and a parent with m image maps under key paths starting with
// first.
func manyAnnotatedSubcharts(n, m int, first string) rewriteResult {
	r := rewriteResult{layouts: map[string]*chartLayout{"c": {}}, appVersions: map[string]string{}}
	for i := range n {
		dir := fmt.Sprintf("c/charts/s%d", i)
		r.layouts[dir] = &chartLayout{}
		r.annotations = append(r.annotations, annotationCheck{dir: dir, before: "x", after: "x"})
	}
	for i := range m {
		r.values = append(r.values, images.Finding{Dir: "c", Base: fmt.Sprintf("ghcr.io/x/y%d", i), Paths: []string{fmt.Sprintf("%s.i%d", first, i)}})
	}
	r.findings = r.values
	return r
}

// checkAnnotations searched every values finding of the archive for every
// annotation, and charged only the findings that matched.
func TestCheckAnnotations_UnrelatedFindingsAreNotSearched(t *testing.T) {
	r := manyAnnotatedSubcharts(20000, 20000, "unrelated")
	start := time.Now()
	if err := r.checkAnnotations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second*raceSlowdown {
		t.Errorf("took %v", took)
	}
}

// Parent findings under global apply to every subchart; checking them for each
// is charged to the work budget.
func TestCheckAnnotations_GlobalFindingsAreBudgeted(t *testing.T) {
	r := manyAnnotatedSubcharts(20000, 20000, "global")
	start := time.Now()
	err := r.checkAnnotations(t.Context())
	if err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("want a budget error, got %v", err)
	}
	if took := time.Since(start); took > 5*time.Second*raceSlowdown {
		t.Errorf("took %v", took)
	}
}

func TestCheckAnnotations_StopsWithContext(t *testing.T) {
	r := manyAnnotatedSubcharts(2000, 2000, "global")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.checkAnnotations(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

// aliasedAnnotation is a chart whose subchart of a subchart has an images
// annotation, with n aliases of the given length at both levels.
func aliasedAnnotation(n, length int) rewriteResult {
	var al []string
	for i := range n {
		al = append(al, fmt.Sprintf("%0*d", length, i))
	}
	const leaf = "c/charts/a/charts/a"
	return rewriteResult{
		layouts: map[string]*chartLayout{
			"c":          {name: "a", aliases: map[string][]string{"a": al}},
			"c/charts/a": {name: "a", aliases: map[string][]string{"a": al}},
			leaf:         {name: "a"},
		},
		annotations: []annotationCheck{{dir: leaf, before: "x", after: "x"}},
	}
}

// The key prefixes of an annotated subchart are held at once, so a chart must
// not get to build them before their size is checked.
func TestCheckAnnotations_AliasPrefixesAreBudgeted(t *testing.T) {
	for name, r := range map[string]rewriteResult{
		"long aliases": aliasedAnnotation(500, 1000),
		// 32 * 8193 * 8193 overflows a 32-bit int.
		"many aliases": aliasedAnnotation(8192, 5),
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			err := r.checkAnnotations(t.Context())
			runtime.ReadMemStats(&after)
			if err == nil || !strings.Contains(err.Error(), "budget") {
				t.Errorf("want a budget error, got %v", err)
			}
			if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 32<<20 {
				t.Errorf("allocated %d MiB", alloc>>20)
			}
		})
	}
}

// 2048 findings searched for in 2 MiB of annotations are 2^32 bytes, which a
// 32-bit int counts as almost nothing.
func TestCheckAnnotations_SearchedBytesDoNotOverflow(t *testing.T) {
	text := strings.Repeat("x", 1<<20)
	r := rewriteResult{
		layouts:     map[string]*chartLayout{"c": {}},
		annotations: []annotationCheck{{dir: "c", before: text, after: text}},
	}
	for i := range 2048 {
		r.values = append(r.values, images.Finding{Dir: "c", Base: fmt.Sprintf("ghcr.io/x/y%d", i), Paths: []string{fmt.Sprintf("i%d", i)}})
	}
	if err := r.checkAnnotations(t.Context()); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("want a budget error, got %v", err)
	}
}

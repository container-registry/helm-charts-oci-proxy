package manifest

import (
	"context"
	"errors"
	"fmt"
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

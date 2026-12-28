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

// manyImpliedSubcharts is a chart with n subcharts that each have an image map
// with an implied docker.io, and a parent with n more under unrelated keys.
func manyImpliedSubcharts(n int) rewriteResult {
	r := rewriteResult{layouts: map[string]*chartLayout{"c": {}}}
	for i := range n {
		dir := fmt.Sprintf("c/charts/s%d", i)
		r.layouts[dir] = &chartLayout{name: fmt.Sprintf("s%d", i)}
		r.values = append(r.values,
			images.Finding{Dir: dir, Implied: true, Paths: []string{"image"}},
			images.Finding{Dir: "c", Implied: true, Paths: []string{fmt.Sprintf("unrelated%d.image", i)}})
	}
	return r
}

// composedRegistries looked through every subchart for every implied finding.
func TestComposedRegistries_LinearInSubcharts(t *testing.T) {
	r := manyImpliedSubcharts(20000)
	start := time.Now()
	keys, err := r.composedRegistries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Errorf("got %d keys, want none", len(keys))
	}
	if took := time.Since(start); took > 2*time.Second*raceSlowdown {
		t.Errorf("took %v", took)
	}
}

// aliasChain is a chain of depth subcharts whose parents each give the next
// one aliases more keys, with an implied finding in the deepest.
func aliasChain(depth, aliases int) rewriteResult {
	r := rewriteResult{layouts: map[string]*chartLayout{}}
	var al []string
	for i := range aliases {
		al = append(al, fmt.Sprintf("alias%d", i))
	}
	dir := "c"
	for range depth {
		r.layouts[dir] = &chartLayout{name: "a", aliases: map[string][]string{"a": al}}
		dir += "/charts/a"
	}
	r.layouts[dir] = &chartLayout{name: "a"}
	r.values = []images.Finding{{Dir: dir, Implied: true, Paths: []string{"image"}}}
	return r
}

// Aliases multiply the paths looked up at every level of a chain.
func TestComposedRegistries_AliasesAreBudgeted(t *testing.T) {
	r := aliasChain(40, 3)
	start := time.Now()
	_, err := r.composedRegistries(t.Context())
	if err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("want a budget error, got %v", err)
	}
	if took := time.Since(start); took > 2*time.Second*raceSlowdown {
		t.Errorf("took %v", took)
	}
}

func TestComposedRegistries_StopsWithContext(t *testing.T) {
	r := aliasChain(40, 3)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.composedRegistries(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

// Subcharts sharing a name each get every alias the parent gives that name;
// storing the keys per subchart would take the product of both counts.
func TestComposedRegistries_SharedAliasesStayLinear(t *testing.T) {
	const n = 5000
	var al []string
	for i := range n {
		al = append(al, fmt.Sprintf("alias%d", i))
	}
	r := rewriteResult{layouts: map[string]*chartLayout{"c": {aliases: map[string][]string{"a": al}}}}
	for i := range n {
		r.layouts[fmt.Sprintf("c/charts/s%d", i)] = &chartLayout{name: "a"}
	}
	r.layouts["c/charts/s7"].values.Registries = []string{"image"}
	r.values = []images.Finding{
		{Dir: "c", Implied: true, Paths: []string{"x.image"}},
		{Dir: "c", Implied: true, Paths: []string{"alias9.image"}},
	}
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	keys, err := r.composedRegistries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if want := images.ComposedKey("c", "alias9.image"); len(keys) != 1 || !keys[want] {
		t.Errorf("got %v, want only %s", keys, want)
	}
	if took > 2*time.Second*raceSlowdown {
		t.Errorf("took %v", took)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 64<<20 {
		t.Errorf("allocated %d MiB", alloc>>20)
	}
}

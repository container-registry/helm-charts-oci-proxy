package images

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// Each level merges the previous one twice; without memoization the work
// doubles per level (depth 22 took 2.2s for 615 bytes).
func TestMergeChainIsLinear(t *testing.T) {
	var b strings.Builder
	b.WriteString("a0: &a0 {image: ghcr.io/x/y:1}\n")
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&b, "a%d: &a%d {<<: [*a%d, *a%d]}\n", i, i, i-1, i-1)
	}
	// Without memoization the chain exceeds the work budget, so success is
	// the deterministic check; no wall-clock bound is needed.
	splices, _, _, err := RewriteValues(t.Context(), []byte(b.String()), ".", Options{Mapping: testMapping})
	if err != nil {
		t.Fatalf("depth 30 merge chain: %v", err)
	}
	if len(splices) != 1 {
		t.Fatalf("want the one image rewritten, got %d splices", len(splices))
	}
}

// Many mappings merging one wide mapping is quadratic work from linear input;
// past the budget the rewrite fails instead of holding a preparation slot.
func TestMergeWorkIsBudgeted(t *testing.T) {
	var b strings.Builder
	b.WriteString("base: &base\n")
	for i := range 3000 {
		fmt.Fprintf(&b, "  k%d: v\n", i)
	}
	for i := range 2000 {
		fmt.Fprintf(&b, "m%d: {<<: *base}\n", i)
	}
	_, _, _, err := RewriteValues(t.Context(), []byte(b.String()), ".", Options{Mapping: testMapping})
	if err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("want a budget error, got %v", err)
	}
}

func TestRewriteValuesStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var b strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&b, "m%d: {image: ghcr.io/x/y:1}\n", i)
	}
	if _, _, _, err := RewriteValues(ctx, []byte(b.String()), ".", Options{Mapping: testMapping}); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

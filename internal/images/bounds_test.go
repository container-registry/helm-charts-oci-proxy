package images

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// allocated returns the bytes f allocates.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// Every ancestor of an image caches its full key path, so deep nesting of
// long keys made memory grow with depth squared: 4000 levels of 100-byte keys
// took 818 MB.
func TestDeepKeyPathsAreBounded(t *testing.T) {
	for _, tc := range []struct{ depth, keyLen int }{{1500, 100}, {120, 1000}} {
		t.Run(fmt.Sprintf("%dx%d", tc.depth, tc.keyLen), func(t *testing.T) {
			key := strings.Repeat("k", tc.keyLen)
			var b strings.Builder
			for i := range tc.depth {
				fmt.Fprintf(&b, "%s%s%d:\n", strings.Repeat(" ", i), key, i)
			}
			fmt.Fprintf(&b, "%simage: ghcr.io/x/y:1\n", strings.Repeat(" ", tc.depth))
			src := []byte(b.String())
			var err error
			n := allocated(func() { _, _, _, err = RewriteValues(t.Context(), src, ".", Options{Mapping: testMapping}) })
			t.Logf("%d bytes of values, %d bytes allocated, err %v", len(src), n, err)
			if n > 64<<20 {
				t.Errorf("allocated %d MiB", n>>20)
			}
			if err == nil {
				t.Error("want an error")
			}
		})
	}
}

// A chain of anchors in sequence items, each a map holding an alias of the
// previous one, gives key paths as long as the chain without nesting in the
// text: a sequence item has no key path of its own, so the only path of each
// anchor runs through the next one.
func TestAliasChainKeyPathsAreBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString("list:\n- &a0 {image: ghcr.io/x/y:1}\n")
	const n = 1500
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "- &a%d {%s: *a%d}\n", i, strings.Repeat("k", 100), i-1)
	}
	fmt.Fprintf(&b, "top: *a%d\n", n)
	src := []byte(b.String())
	var err error
	m := allocated(func() { _, _, _, err = RewriteValues(t.Context(), src, ".", Options{Mapping: testMapping}) })
	t.Logf("%d bytes of values, %d bytes allocated, err %v", len(src), m, err)
	if m > 64<<20 {
		t.Errorf("allocated %d MiB", m>>20)
	}
	if err == nil {
		t.Error("want an error")
	}
}

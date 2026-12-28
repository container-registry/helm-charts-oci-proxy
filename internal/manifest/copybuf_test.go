package manifest

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"runtime"
	"testing"
)

// TestCopyArchive_AllocatesNoBufferPerEntry guards against io.Copy's 32 KiB
// buffer per archive entry: a chart has hundreds of entries and is copied on
// every preparation and blob GET.
func TestCopyArchive_AllocatesNoBufferPerEntry(t *testing.T) {
	files := make([][2]string, 0, 400)
	for i := range 400 {
		files = append(files, [2]string{fmt.Sprintf("demo/templates/f%d.yaml", i), "kind: ConfigMap\n"})
	}
	tgz := tarballOf(t, files)
	copyOnce := func() {
		if err := copyArchive(io.Discard, bytes.NewReader(tgz), func(int, *tar.Header, io.Reader) (io.Reader, int64, error) {
			return nil, 0, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	copyOnce()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	copyOnce()
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 4<<20 {
		t.Errorf("copying a 400-entry archive allocated %d KiB", got>>10)
	}
}

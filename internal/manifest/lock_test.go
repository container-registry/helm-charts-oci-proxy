package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"reflect"
	"strings"
	"testing"

	"github.com/container-registry/helm-charts-oci-proxy/internal/images"
	"github.com/opencontainers/go-digest"
	"helm.sh/helm/v3/pkg/chart/loader"
)

func lockOf(image string) string {
	return "apiVersion: v0\nkind: ImagesLock\nimages:\n  - name: a\n    image: " + image + "\n    digests:\n" +
		"      - digest: sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n        arch: linux/amd64\n"
}

func TestImages_LockFileIsRewritten(t *testing.T) {
	tgz := tarballOf(t, [][2]string{
		{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
		{"demo/Images.lock", lockOf("quay.io/org/top:1")},
		{"demo/values.yaml", "image: quay.io/org/top:1\n"},
		{"demo/files/Images.lock", lockOf("quay.io/org/top:1")},
		{"demo/charts/sub/Chart.yaml", "apiVersion: v2\nname: sub\nversion: 1.0.0\n"},
		{"demo/charts/sub/Images.lock", lockOf("quay.io/org/sub:2")},
	})
	f, src, _ := newImageFixture(t, tgz)
	src.set(map[string]string{"quay.io": "harbor.example.com/quay-proxy"})
	_, body := f.manifest(t, "")
	man := manifestOf(t, body)
	layer := readLayer(t, f, man.Layers[0].Digest)
	if digest.FromBytes(layer) != man.Layers[0].Digest {
		t.Error("the replayed layer differs from the prepared one")
	}
	names, files := archiveEntries(t, layer)
	upNames, _ := archiveEntries(t, tgz)
	if !reflect.DeepEqual(names, upNames) {
		t.Errorf("entries %q, want %q", names, upNames)
	}
	for name, want := range map[string]string{
		"demo/Images.lock":            lockOf("harbor.example.com/quay-proxy/org/top:1"),
		"demo/charts/sub/Images.lock": lockOf("harbor.example.com/quay-proxy/org/sub:2"),
		"demo/files/Images.lock":      lockOf("quay.io/org/top:1"),
	} {
		if files[name] != want {
			t.Errorf("%s:\n%s\nwant\n%s", name, files[name], want)
		}
	}
	var rewritten []images.Rewritten
	if err := json.Unmarshal([]byte(man.Annotations[AnnotationImagesRewritten]), &rewritten); err != nil {
		t.Fatal(err)
	}
	want := []images.Rewritten{
		{From: "quay.io/org/top:1", To: "harbor.example.com/quay-proxy/org/top:1", Paths: []string{"image"}},
		{From: "quay.io/org/sub:2", To: "harbor.example.com/quay-proxy/org/sub:2"},
	}
	if !reflect.DeepEqual(rewritten, want) {
		t.Errorf("rewritten %+v, want %+v", rewritten, want)
	}
}

// Helm does not read Images.lock, so nothing in it may cost the chart its
// rewritten values.
func TestImages_UnreadableLockFileIsServedAsPublished(t *testing.T) {
	image := "quay.io/org/a:1"
	entry := "  - {image: " + image + "}\n"
	head := "kind: ImagesLock\nimages:\n"
	for name, lock := range map[string]string{
		"not YAML":                             "kind: ImagesLock\nimages: [\n",
		"oversized":                            lockOf(image) + strings.Repeat("#", int(loader.MaxDecompressedFileSize)),
		"larger than the limit once rewritten": head + strings.Repeat("#", int(loader.MaxDecompressedFileSize)-len(head)-len(entry)-1) + "\n" + entry,
	} {
		t.Run(name, func(t *testing.T) { lockServedAsPublished(t, lock) })
	}
	t.Run("panic", func(t *testing.T) {
		old := rewriteLock
		t.Cleanup(func() { rewriteLock = old })
		rewriteLock = func(_ context.Context, _ []byte, _ string, _ images.Options) ([]images.Splice, []images.Finding, error) {
			panic("injected")
		}
		lockServedAsPublished(t, lockOf(image))
	})
	t.Run("error", func(t *testing.T) {
		old := rewriteLock
		t.Cleanup(func() { rewriteLock = old })
		rewriteLock = func(_ context.Context, _ []byte, _ string, _ images.Options) ([]images.Splice, []images.Finding, error) {
			return []images.Splice{{Off: 0, Len: 1, Repl: "x"}}, nil, errors.New("injected")
		}
		lockServedAsPublished(t, lockOf(image))
	})
	t.Run("broken by the rewrite", func(t *testing.T) {
		old := rewriteLock
		t.Cleanup(func() { rewriteLock = old })
		rewriteLock = func(_ context.Context, _ []byte, _ string, _ images.Options) ([]images.Splice, []images.Finding, error) {
			return []images.Splice{{Off: 0, Len: 0, Repl: "[\n"}}, nil, nil
		}
		lockServedAsPublished(t, lockOf(image))
	})
}

func lockServedAsPublished(t *testing.T, lock string) {
	t.Helper()
	plan := rewritePlan{images: &images.Options{Mapping: images.NewMapping(map[string]string{"quay.io": "harbor.example.com/quay-proxy"})}}
	tgz := tarballOf(t, [][2]string{
		{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\n"},
		{"demo/Images.lock", lock},
		{"demo/values.yaml", "image: quay.io/org/top:1\n"},
	})
	var out, logged bytes.Buffer
	res, err := rewriteChart(t.Context(), &out, bytes.NewReader(tgz), plan, log.New(&logged, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), "demo/Images.lock") {
		t.Errorf("the log does not name the file: %q", logged.String())
	}
	_, files := archiveEntries(t, out.Bytes())
	if files["demo/Images.lock"] != lock {
		t.Error("Images.lock changed")
	}
	if files["demo/values.yaml"] != "image: harbor.example.com/quay-proxy/org/top:1\n" {
		t.Errorf("values.yaml %q", files["demo/values.yaml"])
	}
	if rep := res.report(); len(rep.Rewritten) != 1 || len(rep.Unmapped) != 0 {
		t.Errorf("report %+v", rep)
	}
}

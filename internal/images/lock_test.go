package images

import (
	"context"
	"strings"
	"testing"
)

const lockFile = `apiVersion: v0
kind: ImagesLock
metadata:
  generatedAt: "2026-10-21T08:00:00.000000000Z"
  generatedBy: Distribution Tooling for Helm
chart:
  name: demo
  version: 1.0.0
  appVersion: 9.9.9
images:
  - name: app # the main image
    image: docker.io/bitnami/app:1.2.3
    chart: demo
    digests:
      - digest: sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855
        arch: linux/amd64
  - name: other
    image: "gcr.io/x/y:1"
    chart: demo
    digests: []
  - name: untagged
    image: quay.io/org/untagged
    chart: demo
    digests: []
`

func rewriteLock(t *testing.T, in string) (string, Report, error) {
	t.Helper()
	splices, findings, err := RewriteLock(t.Context(), []byte(in), "demo", Options{Mapping: testMapping, Implicit: true})
	return string(Apply([]byte(in), splices)), Resolve(findings, func(string) string { return "9.9.9" }), err
}

func TestRewriteLock(t *testing.T) {
	want := strings.NewReplacer(
		"docker.io/bitnami/app", "harbor.example.com/dockerhub-proxy/bitnami/app",
		"quay.io/org", "harbor.example.com/quay-proxy/org").Replace(lockFile)
	for name, conv := range map[string]func(string) string{
		"LF":   func(s string) string { return s },
		"CRLF": func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") },
		"BOM":  func(s string) string { return "\uFEFF" + s },
	} {
		got, rep, err := rewriteLock(t, conv(lockFile))
		if err != nil || got != conv(want) {
			t.Errorf("%s: %v\n%s", name, err, got)
		}
		if !equalRewritten(rep.Rewritten, []Rewritten{
			{From: "docker.io/bitnami/app:1.2.3", To: "harbor.example.com/dockerhub-proxy/bitnami/app:1.2.3"},
			// A lock names what was resolved; appVersion says nothing about it.
			{From: "quay.io/org/untagged", To: "harbor.example.com/quay-proxy/org/untagged"},
		}) {
			t.Errorf("%s: rewritten %+v", name, rep.Rewritten)
		}
		if len(rep.Unmapped) != 1 || rep.Unmapped[0].From != "gcr.io/x/y:1" || rep.Unmapped[0].Reason != ReasonNoMapping {
			t.Errorf("%s: unmapped %+v", name, rep.Unmapped)
		}
	}
}

// dt reads the file with a YAML parser that resolves merge keys.
func TestRewriteLock_MergedImage(t *testing.T) {
	in := "kind: ImagesLock\nbase: &b\n  image: quay.io/x/y:1\nimages:\n- <<: *b\n  name: a\n- <<: *b\n  name: b\n"
	got, rep, err := rewriteLock(t, in)
	if want := strings.Replace(in, "quay.io", "harbor.example.com/quay-proxy", 1); err != nil || got != want {
		t.Errorf("%v\n%s\nwant\n%s", err, got, want)
	}
	if len(rep.Rewritten) != 1 {
		t.Errorf("rewritten %+v", rep.Rewritten)
	}
}

func TestRewriteLock_LeavesOtherFilesAlone(t *testing.T) {
	for name, in := range map[string]string{
		"empty":             "",
		"another kind":      strings.Replace(lockFile, "ImagesLock", "ConfigMap", 1),
		"no kind":           strings.Replace(lockFile, "kind: ImagesLock\n", "", 1),
		"no images":         "kind: ImagesLock\n",
		"images not a list": "kind: ImagesLock\nimages: {image: quay.io/x/y}\n",
	} {
		if got, rep, err := rewriteLock(t, in); err != nil || got != in || len(rep.Rewritten)+len(rep.Unmapped) > 0 {
			t.Errorf("%s: %v, report %+v\n%s", name, err, rep, got)
		}
	}
}

func TestRewriteLock_Errors(t *testing.T) {
	if _, _, err := rewriteLock(t, "kind: ImagesLock\nimages: [\n"); err == nil {
		t.Error("a file that is not YAML gives no error")
	}
	big := "kind: ImagesLock\nimages:\n" + strings.Repeat("- {image: quay.io/x/y}\n", ctxCheckEvery+1)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := RewriteLock(ctx, []byte(big), "demo", Options{Mapping: testMapping}); err == nil {
		t.Error("a cancelled context gives no error")
	}
}

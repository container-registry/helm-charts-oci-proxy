package images

import (
	"encoding/json"
	"testing"
)

// metrics-server has no tag and renders "v" + appVersion, so the appVersion
// is only an assumption.
func TestResolveMarksTagFromAppVersion(t *testing.T) {
	out, rep := rewrite(t, "a:\n  repository: registry.k8s.io/metrics-server/metrics-server\n  tag: \"\"\nb:\n  repository: gcr.io/x/y\nc:\n  repository: quay.io/x/y\n  tag: \"9.9.9\"\n", false)
	if want := "a:\n  repository: harbor.example.com/k8s-proxy/metrics-server/metrics-server\n  tag: \"\"\nb:\n  repository: gcr.io/x/y\nc:\n  repository: harbor.example.com/quay-proxy/x/y\n  tag: \"9.9.9\"\n"; out != want {
		t.Errorf("values:\n%s", out)
	}
	if len(rep.Rewritten) != 2 || !rep.Rewritten[0].TagAssumed || rep.Rewritten[1].TagAssumed {
		t.Errorf("rewritten %+v, want only the first tag assumed", rep.Rewritten)
	}
	if len(rep.Unmapped) != 1 || !rep.Unmapped[0].TagAssumed {
		t.Errorf("unmapped %+v, want its tag assumed", rep.Unmapped)
	}
	rep.Rewritten[1].Paths = nil
	b, _ := json.Marshal(rep.Rewritten[1])
	if want := `{"from":"quay.io/x/y:9.9.9","to":"harbor.example.com/quay-proxy/x/y:9.9.9"}`; string(b) != want {
		t.Errorf("a stated tag is reported as %s, want %s", b, want)
	}
}

// One place that states the tag, such as the images annotation, makes it a
// fact for every place that leaves it out, in either order.
func TestResolveStatedTagWinsOverAssumed(t *testing.T) {
	const assumed, stated = "  repository: quay.io/x/y\n", "  repository: quay.io/x/y\n  tag: \"9.9.9\"\n"
	for _, in := range []string{"a:\n" + assumed + "b:\n" + stated, "a:\n" + stated + "b:\n" + assumed} {
		_, rep := rewrite(t, in, false)
		if len(rep.Rewritten) != 1 || rep.Rewritten[0].TagAssumed {
			t.Errorf("rewritten %+v, want one entry with a stated tag for\n%s", rep.Rewritten, in)
		}
	}
}

// Without an appVersion no tag is reported, so none is assumed.
func TestResolveWithoutAppVersionAssumesNothing(t *testing.T) {
	_, findings, _, err := RewriteValues(t.Context(), []byte("image: {repository: quay.io/x/y}\n"), "c", Options{Mapping: testMapping})
	if err != nil {
		t.Fatal(err)
	}
	rep := Resolve(findings, func(string) string { return "" })
	if len(rep.Rewritten) != 1 || rep.Rewritten[0].TagAssumed {
		t.Errorf("rewritten %+v", rep.Rewritten)
	}
}

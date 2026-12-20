package images

import (
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
)

// Helm parses values with sigs.k8s.io/yaml, which turns a number into a
// float64, and a template prints it with %v: tag 1.20 renders as 1.2. The
// reported and pre-warmed reference must be the one Helm renders with the
// usual tag | default .Chart.AppVersion.
func TestNumericTagIsReportedAsHelmRendersIt(t *testing.T) {
	for _, tag := range []string{"1.20", "1000000", "3", "1.0", "0x1F", "1e3", "123456789", "012", "-1", "2.5e-7", "v1.2", `"1.20"`, "'1.0'",
		"!!str 1.20", "!!str 012", "true", "yes", "!!str true", "false", "null", "0", "0.0", "-0", "0x0", "!!str 0", `"0"`} {
		t.Run(tag, func(t *testing.T) {
			values := "image:\n  repository: quay.io/a/b\n  tag: " + tag + "\n"
			_, rep := rewrite(t, values, false)
			if len(rep.Rewritten) != 1 {
				t.Fatalf("report %+v", rep)
			}
			if want := helmRender(t, values); rep.Rewritten[0].From != want {
				t.Errorf("reported %q, Helm renders %q", rep.Rewritten[0].From, want)
			}
		})
	}
}

func helmRender(t *testing.T, values string) string {
	t.Helper()
	vals, err := chartutil.ReadValues([]byte(values))
	if err != nil {
		t.Fatal(err)
	}
	c := &chart.Chart{
		Metadata:  &chart.Metadata{APIVersion: "v2", Name: "x", Version: "0.1.0", AppVersion: "9.9.9"},
		Templates: []*chart.File{{Name: "templates/t", Data: []byte("{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}")}},
	}
	rv, err := chartutil.ToRenderValues(c, vals, chartutil.ReleaseOptions{Name: "r"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := engine.Render(c, rv)
	if err != nil {
		t.Fatal(err)
	}
	return out["x/templates/t"]
}

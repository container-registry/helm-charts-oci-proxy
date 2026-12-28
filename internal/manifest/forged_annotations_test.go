package manifest

import (
	"testing"
)

// The proxy's own annotations report what it did to a chart's images. A chart
// that sets them in Chart.yaml must not be able to forge that report, with
// image rewriting off or when nothing was rewritten.
func TestChartCannotForgeProxyAnnotations(t *testing.T) {
	tgz := tarballOf(t, [][2]string{
		{"demo/Chart.yaml", "apiVersion: v2\nname: demo\nversion: 1.0.0\nannotations:\n" +
			"  io.container-registry.chartproxy.images.rewritten: '[{\"from\":\"forged\"}]'\n" +
			"  io.container-registry.chartproxy.images.unmapped: '[{\"from\":\"forged\"}]'\n" +
			"  io.container-registry.chartproxy.other: forged\n" +
			"  example.com/kept: kept\n"},
		{"demo/values.yaml", "image: gcr.io/org/x:1\n"},
	})
	for name, images := range map[string]bool{"images off": false, "images on, nothing rewritten": true} {
		t.Run(name, func(t *testing.T) {
			var f *streamFixture
			if images {
				f, _, _ = newImageFixture(t, tgz)
			} else {
				f = newStreamFixture(t)
				f.serve.Store(tgz)
			}
			_, body := f.manifest(t, "")
			ann := manifestOf(t, body).Annotations
			for _, k := range []string{AnnotationImagesRewritten, "io.container-registry.chartproxy.other"} {
				if v, ok := ann[k]; ok {
					t.Errorf("%s = %q, set by the chart", k, v)
				}
			}
			if images {
				if v := ann[AnnotationImagesUnmapped]; v == "" || v == `[{"from":"forged"}]` {
					t.Errorf("unmapped annotation = %q, want the proxy's report", v)
				}
			} else if v, ok := ann[AnnotationImagesUnmapped]; ok {
				t.Errorf("%s = %q, set by the chart", AnnotationImagesUnmapped, v)
			}
			if ann["example.com/kept"] != "kept" {
				t.Error("other chart annotations are no longer copied")
			}
		})
	}
}

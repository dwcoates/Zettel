package discover

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func TestAScanRecordsWhatItCost(t *testing.T) {
	// Arrange: projects, proj and the empty spool root are the directories; the
	// other config root has no projects, which is one more asked about.
	d, _, _, _ := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	watch(d)
	reg := prometheus.NewRegistry()
	reg.MustRegister(d.Collectors()...)

	// Act: a first pass, and one over the unchanged tree.
	d.Scan()
	d.Scan()

	// Assert.
	families, err := reg.Gather()
	must(t, err)
	got := map[string]float64{}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			key := family.GetName()
			for _, label := range metric.GetLabel() {
				key += "/" + label.GetValue()
			}
			got[key] = metric.GetCounter().GetValue() + float64(metric.GetHistogram().GetSampleCount())
		}
	}
	want := map[string]float64{
		"zettel_sidecar_scan_seconds":                   2,
		"zettel_sidecar_scan_directories_total/statted": 8,
		"zettel_sidecar_scan_directories_total/listed":  3,
	}
	for series, value := range want {
		if got[series] != value {
			t.Fatalf("%s = %v, want %v (all: %v)", series, got[series], value, got)
		}
	}
}

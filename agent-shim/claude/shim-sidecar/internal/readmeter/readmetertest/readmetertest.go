// Package readmetertest reads the process-wide byte counter (readmeter) for
// the suites of the packages that read transcripts and spools.
package readmetertest

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"zettel/shim-claude-sidecar/internal/readmeter"
)

// Counted runs read and answers the bytes it counted under one value of the
// counter's `file` label. The counter is the whole process's, so nothing else
// may read beside it.
func Counted(t testing.TB, file string, read func()) int {
	t.Helper()
	before := total(t, file)
	read()
	return int(total(t, file) - before)
}

func total(t testing.TB, file string) float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(readmeter.Collector())
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gathering the read counter: %v", err)
	}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			if metric.GetLabel()[0].GetValue() == file {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

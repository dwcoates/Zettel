// Package metricstest holds the store's one test helper for reading what a
// collector serves.
package metricstest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// Sample is one served series: a counter's or gauge's Value, or a histogram's
// Count and Sum.
type Sample struct {
	Value float64
	Count uint64
	Sum   float64
}

// Gather scrapes c once and answers every series it serves, keyed as an
// exposition spells it: name{label="value",other="value"}, labels sorted by
// name. A collector whose series contradict each other or its description fails
// the test.
func Gather(t testing.TB, c prometheus.Collector) map[string]Sample {
	t.Helper()
	registry := prometheus.NewPedanticRegistry()
	if err := registry.Register(c); err != nil {
		t.Fatalf("Register: %v", err)
		return nil
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
		return nil
	}
	served := map[string]Sample{}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			key := family.GetName()
			var labels []string
			for _, label := range metric.GetLabel() {
				labels = append(labels, fmt.Sprintf("%s=%q", label.GetName(), label.GetValue()))
			}
			if len(labels) > 0 {
				key += "{" + strings.Join(labels, ",") + "}"
			}
			served[key] = Sample{
				Value: metric.GetCounter().GetValue() + metric.GetGauge().GetValue(),
				Count: metric.GetHistogram().GetSampleCount(),
				Sum:   metric.GetHistogram().GetSampleSum(),
			}
		}
	}
	return served
}

// Recorded is Gather without the series that recorded nothing.
func Recorded(t testing.TB, c prometheus.Collector) map[string]Sample {
	t.Helper()
	recorded := Gather(t, c)
	for key, sample := range recorded {
		if sample == (Sample{}) {
			delete(recorded, key)
		}
	}
	return recorded
}

package metricstest

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// recorder captures a fatal report without failing the real test.
type recorder struct {
	testing.TB
	fatals []string
}

func (r *recorder) Helper()                        {}
func (r *recorder) Fatalf(format string, _ ...any) { r.fatals = append(r.fatals, format) }

// scripted is a collector that describes and serves what the case says.
type scripted struct {
	descs   []*prometheus.Desc
	metrics []prometheus.Metric
}

func (s scripted) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range s.descs {
		ch <- d
	}
}

func (s scripted) Collect(ch chan<- prometheus.Metric) {
	for _, m := range s.metrics {
		ch <- m
	}
}

func TestGatherKeysEverySeriesAsAnExpositionDoes(t *testing.T) {
	counter := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "rows"}, []string{"z", "a"})
	counter.WithLabelValues("last", "first").Add(3)
	histogram := prometheus.NewHistogram(prometheus.HistogramOpts{Name: "seconds"})
	histogram.Observe(0.25)
	histogram.Observe(0.5)
	gauge := prometheus.NewGauge(prometheus.GaugeOpts{Name: "pages"})
	gauge.Set(7)
	tests := []struct {
		name      string
		collector prometheus.Collector
		want      map[string]Sample
	}{
		{name: "a counter, its labels sorted", collector: counter, want: map[string]Sample{`rows{a="first",z="last"}`: {Value: 3}}},
		{name: "a histogram's count and sum", collector: histogram, want: map[string]Sample{"seconds": {Count: 2, Sum: 0.75}}},
		{name: "a gauge without labels", collector: gauge, want: map[string]Sample{"pages": {Value: 7}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Gather(t, tt.collector)

			// Assert
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Gather = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGatherFailsTheTestOnABrokenCollector(t *testing.T) {
	desc := prometheus.NewDesc("pages", "help", nil, nil)
	tests := []struct {
		name      string
		collector prometheus.Collector
		want      string
	}{
		{name: "one that cannot register", collector: scripted{descs: []*prometheus.Desc{prometheus.NewInvalidDesc(errors.New("bad"))}}, want: "Register"},
		{name: "one that cannot be gathered", collector: scripted{descs: []*prometheus.Desc{desc}, metrics: []prometheus.Metric{prometheus.NewInvalidMetric(desc, errors.New("bad"))}}, want: "Gather"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			rec := &recorder{TB: t}

			// Act
			Gather(rec, tt.collector)

			// Assert
			if len(rec.fatals) != 1 || !strings.HasPrefix(rec.fatals[0], tt.want) {
				t.Fatalf("fatal reports = %v, want one from %s", rec.fatals, tt.want)
			}
		})
	}
}

func TestRecordedLeavesOutTheSeriesThatRecordedNothing(t *testing.T) {
	// Arrange
	rows := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "rows"}, []string{"outcome"})
	rows.WithLabelValues("written").Inc()
	rows.WithLabelValues("skipped")

	// Act
	got := Recorded(t, rows)

	// Assert
	if want := map[string]Sample{`rows{outcome="written"}`: {Value: 1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Recorded = %v, want %v", got, want)
	}
}

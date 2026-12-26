package discover

import "github.com/prometheus/client_golang/prometheus"

// The values of zettel_sidecar_scan_directories_total's `op` label.
const (
	directoryStatted = "statted"
	directoryListed  = "listed"
)

// scanMetrics is what a full scan costs, for the sidecar's metrics surface.
type scanMetrics struct {
	seconds     prometheus.Histogram
	directories *prometheus.CounterVec
}

func newScanMetrics() scanMetrics {
	return scanMetrics{
		seconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "zettel_sidecar_scan_seconds",
			Help: "Wall time of one full discovery scan of the vendor's transcripts and task spools.",
			// From an unchanged tree's few milliseconds to the 5.5s a scan took
			// on a loaded host before listings were kept (2026-12-24).
			Buckets: []float64{.0025, .005, .01, .02, .04, .08, .15, .3, .6, 1.2, 2.5, 5, 10},
		}),
		directories: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "zettel_sidecar_scan_directories_total",
			Help: "Directories full discovery scans asked about, by op: statted, or listed because their stamp had moved.",
		}, []string{"op"}),
	}
}

// Collectors is every series discovery records.
func (d *Discoverer) Collectors() []prometheus.Collector {
	return []prometheus.Collector{d.metrics.seconds, d.metrics.directories}
}

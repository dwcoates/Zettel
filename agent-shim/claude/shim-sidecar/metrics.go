package main

import (
	"fmt"

	"zettel/logging/logsite"
	"zettel/logging/metrics"
	"zettel/shim-claude-sidecar/internal/discover"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/readmeter"

	"github.com/prometheus/client_golang/prometheus"
)

// openMetricsSurface opens and advertises the sidecar's ALWAYS-ON metrics
// surface under root (docs/PLAN-runtime-metrics.md), every decision recorded
// as metrics (metrics.OpenService). A configured surface that cannot open is
// a boot error.
func openMetricsSurface(root string, logf *logging.Bound) (*metrics.Server, error) {
	return metrics.OpenService(metrics.ProgramSidecar, root, metricsRecord(logf), readmeter.Collector())
}

// registerDiscoveryMetrics serves what discovery records about its scans on an
// open surface. The off surface (nil) serves nothing.
func registerDiscoveryMetrics(surface *metrics.Server, disc *discover.Discoverer, logf *logging.Bound) error {
	if surface == nil {
		return nil
	}
	for _, collector := range disc.Collectors() {
		if err := surface.Registry().Register(collector); err != nil {
			logf.With(logging.Context{Operation: "metrics", Level: "error"}).Log("could not register discovery's scan metrics: {cause}", logging.Values{"cause": err.Error()})
			return fmt.Errorf("register discovery's scan metrics: %w", err)
		}
	}
	return nil
}

// closeMetricsSurface stops an open surface, recording a failure to stop.
func closeMetricsSurface(surface *metrics.Server, logf *logging.Bound) {
	metrics.CloseService(surface, metricsRecord(logf))
}

// registerWatchMetrics serves how many paths the kernel watches for the loop
// (watches.go) on an open surface. Each is one descriptor on macOS, on a host
// that has run out of them. The off surface (nil) serves nothing.
func registerWatchMetrics(surface *metrics.Server, paths *pathWatches, logf *logging.Bound) error {
	if surface == nil {
		return nil
	}
	const name = "zettel_sidecar_watched_paths"
	held := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: name,
		Help: "Files and directories the kernel reports changes of to the sidecar.",
	}, func() float64 { return float64(paths.held.Load()) })
	if err := surface.Registry().Register(held); err != nil {
		logf.With(logging.Context{Operation: "metrics", Level: "error"}).Log("could not register {metric}: {cause}", logging.Values{"metric": name, "cause": err.Error()})
		return fmt.Errorf("register %s: %w", name, err)
	}
	return nil
}

// metricsRecord is the sidecar's canonical logger as the metrics surface
// records through it; a debug record is verbose.
func metricsRecord(logf *logging.Bound) metrics.Record {
	return func(level string, message logsite.Message, values map[string]any) {
		bound := logf.With(logging.Context{Operation: "metrics", Level: level})
		if level == "debug" {
			bound.LogVerboseMessage(message, logging.Values(values))
			return
		}
		bound.LogMessage(message, logging.Values(values))
	}
}

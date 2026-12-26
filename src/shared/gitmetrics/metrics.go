// Package gitmetrics holds the series every git process a program of the
// daemon's starts lands in. It is its own package so each program that builds a
// git client (gitclient.New) serves it on its own registry.
package gitmetrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"zettel/daemon/internal/gitclient"
)

// ProcessName is the histogram every git process lands in, labeled by
// `operation` (the fixed name of the git method that asked for it) and
// `outcome` (gitclient.ProcessOutcome).
const ProcessName = "zettel_git_process_seconds"

// processBuckets span one git process from a read of a ref to a fetch or a
// checkout on a loaded host.
var processBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

// Processes is that histogram, and a gitclient.Meter. A record is
// client_golang's own atomic adds, so counting a process takes no lock any
// other caller holds.
type Processes struct {
	*prometheus.HistogramVec
}

// New builds the histogram, not registered yet.
func New() Processes {
	return Processes{prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    ProcessName,
		Help:    "How long each git process ran, from its start to its end, by the operation that asked for it and how it ended; one that never started counts at 0.",
		Buckets: processBuckets,
	}, []string{"operation", "outcome"})}
}

// ObserveGitProcess implements gitclient.Meter.
func (p Processes) ObserveGitProcess(operation string, outcome gitclient.ProcessOutcome, ran time.Duration) {
	p.WithLabelValues(operation, string(outcome)).Observe(ran.Seconds())
}

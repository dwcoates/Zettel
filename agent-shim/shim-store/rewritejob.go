package main

import (
	"context"
	"os"
	"time"

	"zettel/logging/metrics"
	"zettel/shim-store/internal/db"
	"zettel/shim-store/internal/logging"

	"github.com/prometheus/client_golang/prometheus"
)

// rewritejob.go: the database's rewrite job as the process runs it, and its
// metrics.

// The series of the rewrites. A rewrite runs once in a while and never while
// the file it replaced is kept, so each is a histogram over few values, served
// from the store's start.
const (
	rewriteSecondsName = "zettel_store_rewrite_seconds"
	rewriteHeldName    = "zettel_store_rewrite_held_seconds"
	rewriteSavedName   = "zettel_store_rewrite_saved_bytes_total"
)

// rewriteMetrics are what the rewrites cost and what they saved.
type rewriteMetrics struct {
	seconds *prometheus.HistogramVec
	held    *prometheus.HistogramVec
	saved   prometheus.Counter
}

func newRewriteMetrics() *rewriteMetrics {
	m := &rewriteMetrics{
		seconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: rewriteSecondsName,
			Help:    "How long each rewrite of the database file took, by how it ended.",
			Buckets: []float64{1, 5, 15, 30, 60, 120, 300, 600, 1200, 2400, 4800}}, []string{"outcome"}),
		held: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: rewriteHeldName,
			Help:    "The longest each rewrite held something: the writer in one part, writes in a swap, reads in a swap.",
			Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2, 4, 8}}, []string{"held"}),
		saved: prometheus.NewCounter(prometheus.CounterOpts{Name: rewriteSavedName,
			Help: "How many bytes smaller the rewritten database files are than the ones they replaced."}),
	}
	for _, outcome := range []db.RewriteOutcome{db.RewriteReplaced, db.RewriteNotWorth, db.RewriteStopped, db.RewriteFailed} {
		m.seconds.WithLabelValues(string(outcome))
	}
	for _, held := range []string{"part", "writes", "reads"} {
		m.held.WithLabelValues(held)
	}
	return m
}

func (m *rewriteMetrics) all() []prometheus.Collector {
	return []prometheus.Collector{m.seconds, m.held, m.saved}
}

// Describe implements prometheus.Collector.
func (m *rewriteMetrics) Describe(ch chan<- *prometheus.Desc) {
	for _, c := range m.all() {
		c.Describe(ch)
	}
}

// Collect implements prometheus.Collector.
func (m *rewriteMetrics) Collect(ch chan<- prometheus.Metric) {
	for _, c := range m.all() {
		c.Collect(ch)
	}
}

// observe counts one rewrite. A swap that was never tried held nothing, and only
// a file that was replaced saved anything.
func (m *rewriteMetrics) observe(report db.RewriteReport) {
	m.seconds.WithLabelValues(string(report.Outcome)).Observe(report.Duration.Seconds())
	for _, hold := range []struct {
		name string
		time time.Duration
	}{{"part", report.PartHeld}, {"writes", report.WritesHeld}, {"reads", report.ReadsHeld}} {
		if hold.time > 0 {
			m.held.WithLabelValues(hold.name).Observe(hold.time.Seconds())
		}
	}
	if report.Outcome == db.RewriteReplaced {
		m.saved.Add(float64(report.OldBytes - report.NewBytes))
	}
}

// registerRewriteMetrics serves the rewrites' series on an open surface.
func registerRewriteMetrics(surface *metrics.Server, log *logging.Logger) (*rewriteMetrics, error) {
	m := newRewriteMetrics()
	return m, registerMetric(surface, "the rewrites' series", m, log)
}

// rewriter is the database as the rewrite job uses it.
type rewriter interface {
	RunRewrites(ctx context.Context, policy db.RewritePolicy) error
}

// startRewrites runs the rewrite job until stop. Its error, which says that the
// store can no longer serve its database, arrives on failed, and stop answers it
// when nobody has read it there: a job may fail while the store is already
// stopping for another reason.
func startRewrites(database rewriter, observed func(db.RewriteReport)) (failed <-chan error, stop func() error) {
	ctx, cancel := context.WithCancel(context.Background())
	ended, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		if err := database.RunRewrites(ctx, db.RewritePolicy{Observed: observed}); err != nil {
			ended <- err
		}
	}()
	return ended, func() error {
		cancel()
		<-done
		select {
		case err := <-ended:
			return err
		default:
			return nil
		}
	}
}

// awaitEnd waits for what ends the store: a signal, the end of one of its
// servers (served), or a database it can no longer serve (unusable).
func awaitEnd(sigc <-chan os.Signal, serving, rewrites <-chan error, log *logging.Logger) (served, unusable error) {
	select {
	case sig := <-sigc:
		log.Log(logging.Fields{Operation: "store.shutdown"}, "received signal={signal}", logging.Values{"signal": sig.String()})
	case served = <-serving:
		log.Log(logging.Fields{Operation: "store.shutdown", Level: "error"}, "one of the store's servers stopped; stopping the other: {cause}", logging.Values{"cause": served.Error()})
	case unusable = <-rewrites:
		log.Log(logging.Fields{Operation: "store.shutdown", Level: "error"}, "the store can no longer serve its database, so it ends and its next start opens the file that is there: {cause}", logging.Values{"cause": unusable.Error()})
	}
	return served, unusable
}

package runtimemetrics

import (
	"maps"
	"sync/atomic"
	"time"

	"zettel/daemon/internal/wsm"

	"github.com/prometheus/client_golang/prometheus"
)

// The state database's series: what each of its operations costs
// (wsm.OperationMeter). `operation` is the operation's log name
// (`daemon.wsm.workspace`), so a series and its records are read together, and
// `kind` is `read` or `write`.
const (
	// StateOperationsName counts the runs of each operation.
	StateOperationsName = "zettel_state_operations_total"
	// StateOperationHeldName adds up how long each operation held its
	// connection.
	StateOperationHeldName = "zettel_state_operation_held_seconds_total"
	// StateOperationWaitedName adds up how long each operation waited for a
	// connection, the waits its callers gave up on included.
	StateOperationWaitedName = "zettel_state_operation_waited_seconds_total"
	// StateHoldName is every hold of a connection, by kind.
	StateHoldName = "zettel_state_hold_seconds"
	// StateWaitName is every wait for a connection, by kind.
	StateWaitName = "zettel_state_wait_seconds"
)

// stateBuckets resolve 1ms to 2s. The edge at 0.05 is the goal no hold passes
// (wsm's connHoldBudget).
var stateBuckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2}

// stateOperation names one operation's series.
type stateOperation struct {
	op   string
	kind wsm.OperationKind
}

// stateTally is one operation's running totals.
type stateTally struct {
	runs        atomic.Uint64
	heldNanos   atomic.Int64
	waitedNanos atomic.Int64
}

// stateOperations holds the state database's series, and serves the ones
// labeled by operation.
//
// RECORDING TAKES NO LOCK AND ALLOCATES NOTHING. The tallies are found in a map
// nothing writes once it is published: the first run of an operation publishes
// a copy that holds it, and every later run is a lookup and atomic adds. The
// operations are the names wsm's sources spell, so the map stops growing.
type stateOperations struct {
	tallies            atomic.Pointer[map[stateOperation]*stateTally]
	runs, held, waited *prometheus.Desc

	holds, waits *prometheus.HistogramVec
	holdsByKind  closedVocab[wsm.OperationKind, prometheus.Observer]
	waitsByKind  closedVocab[wsm.OperationKind, prometheus.Observer]
}

func newStateOperations() *stateOperations {
	labels := []string{"operation", "kind"}
	histogram := func(name, help string) *prometheus.HistogramVec {
		return prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: name, Help: help, Buckets: stateBuckets}, []string{"kind"})
	}
	o := &stateOperations{
		runs:   prometheus.NewDesc(StateOperationsName, "Runs of each state database operation, by operation and kind (read, write).", labels, nil),
		held:   prometheus.NewDesc(StateOperationHeldName, "Seconds each state database operation held its connection, by operation and kind.", labels, nil),
		waited: prometheus.NewDesc(StateOperationWaitedName, "Seconds each state database operation waited for a connection, abandoned waits included, by operation and kind.", labels, nil),
		holds:  histogram(StateHoldName, "How long a state database operation held its connection, by kind."),
		waits:  histogram(StateWaitName, "How long a state database operation waited for a connection, abandoned waits included, by kind."),
	}
	o.tallies.Store(&map[stateOperation]*stateTally{})
	o.holdsByKind = newClosedVocab(StateHoldName, wsm.OperationKinds, func(k wsm.OperationKind) prometheus.Observer {
		return o.holds.WithLabelValues(string(k))
	})
	o.waitsByKind = newClosedVocab(StateWaitName, wsm.OperationKinds, func(k wsm.OperationKind) prometheus.Observer {
		return o.waits.WithLabelValues(string(k))
	})
	return o
}

// tally answers KEY's totals, publishing them on its first use.
func (o *stateOperations) tally(key stateOperation) *stateTally {
	for {
		published := o.tallies.Load()
		if t, ok := (*published)[key]; ok {
			return t
		}
		grown := maps.Clone(*published)
		t := &stateTally{}
		grown[key] = t
		if o.tallies.CompareAndSwap(published, &grown) {
			return t
		}
	}
}

// Describe implements prometheus.Collector.
func (o *stateOperations) Describe(ch chan<- *prometheus.Desc) {
	ch <- o.runs
	ch <- o.held
	ch <- o.waited
}

// Collect implements prometheus.Collector.
func (o *stateOperations) Collect(ch chan<- prometheus.Metric) {
	for key, t := range *o.tallies.Load() {
		counter := func(desc *prometheus.Desc, value float64) {
			ch <- prometheus.MustNewConstMetric(desc, prometheus.CounterValue, value, key.op, string(key.kind))
		}
		counter(o.runs, float64(t.runs.Load()))
		counter(o.held, time.Duration(t.heldNanos.Load()).Seconds())
		counter(o.waited, time.Duration(t.waitedNanos.Load()).Seconds())
	}
}

// ObserveStateWait implements wsm.OperationMeter. The off surface records
// nothing.
func (s *Surface) ObserveStateWait(op string, kind wsm.OperationKind, waited time.Duration) {
	if s == nil {
		return
	}
	s.state.waitsByKind.of(kind).Observe(waited.Seconds())
	s.state.tally(stateOperation{op: op, kind: kind}).waitedNanos.Add(int64(waited))
}

// ObserveStateHold implements wsm.OperationMeter. The off surface records
// nothing.
func (s *Surface) ObserveStateHold(op string, kind wsm.OperationKind, held time.Duration) {
	if s == nil {
		return
	}
	s.state.holdsByKind.of(kind).Observe(held.Seconds())
	t := s.state.tally(stateOperation{op: op, kind: kind})
	t.runs.Add(1)
	t.heldNanos.Add(int64(held))
}

package runtimemetrics

import (
	"time"

	"zettel/daemon/internal/classifier"

	"github.com/prometheus/client_golang/prometheus"
)

// ClassifierVerdictName times each answer of the routing classifier's vendor
// process, by which process was asked and whether it gave a verdict. Its count
// under each process is how often a prompt found one ready.
const ClassifierVerdictName = "zettel_classifier_verdict_seconds"

// verdictBuckets spans a process already started (0.75s by hand, 2026-12-23),
// one started for the prompt (1.1 to 3.9s over the 25 verdicts in the logs that
// day) and the classifier's 15s timeout.
var verdictBuckets = []float64{0.25, 0.5, 0.75, 1, 1.25, 1.5, 2, 2.5, 3, 4, 6, 10, 15}

// verdictAnswer is one value of the histogram's two labels.
type verdictAnswer struct {
	process classifier.Process
	failed  bool
}

func (a verdictAnswer) outcome() string {
	if a.failed {
		return "failed"
	}
	return "verdict"
}

// verdictTelemetry holds the classifier's histogram, its children resolved
// once (closedVocab).
type verdictTelemetry struct {
	took     *prometheus.HistogramVec
	byAnswer closedVocab[verdictAnswer, prometheus.Observer]
}

func newVerdictTelemetry() verdictTelemetry {
	took := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: ClassifierVerdictName, Help: "How long the routing classifier's vendor process took to answer, by which process was asked and how it ended.",
		Buckets: verdictBuckets,
	}, []string{"process", "outcome"})
	var answers []verdictAnswer
	for _, p := range classifier.Processes {
		answers = append(answers, verdictAnswer{process: p}, verdictAnswer{process: p, failed: true})
	}
	return verdictTelemetry{took: took, byAnswer: newClosedVocab(ClassifierVerdictName, answers, func(a verdictAnswer) prometheus.Observer {
		return took.WithLabelValues(a.process.String(), a.outcome())
	})}
}

// ObserveVerdict implements promptqueue.VerdictTelemetry. The off surface
// records nothing. A judgement that asked no process has nothing to time, so
// one is a broken invariant of the caller and panics.
func (s *Surface) ObserveVerdict(process classifier.Process, failed bool, took time.Duration) {
	if s == nil {
		return
	}
	s.verdicts.byAnswer.of(verdictAnswer{process: process, failed: failed}).Observe(took.Seconds())
}

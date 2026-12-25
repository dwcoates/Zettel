package runtimemetrics

import (
	"time"

	"zettel/daemon/internal/promptstage"

	"github.com/prometheus/client_golang/prometheus"
)

// PromptStageName is the histogram of a submitted prompt's stages in the
// daemon, by promptstage.Stage.
const PromptStageName = "zettel_prompt_stage_seconds"

// promptStageBuckets are fine from 1 to 50 ms, where the goals for a stage lie
// (5 to 50 ms), and coarse past it, for the classifier (1 to 4 s) and a session
// coming up, whose retried starts can take minutes.
var promptStageBuckets = []float64{
	0.0005, 0.001, 0.002, 0.005, 0.01, 0.015, 0.02, 0.03, 0.05, 0.075, 0.1, 0.2, 0.5, 1, 2, 5, 10, 30,
	60, 120, 300, 600,
}

// promptStages holds the stage histogram. Every stage's child is resolved once
// here, so recording one on the submit path is one histogram update: no lock,
// no I/O.
type promptStages struct {
	seconds *prometheus.HistogramVec
	byStage closedVocab[promptstage.Stage, prometheus.Observer]
}

func newPromptStages() promptStages {
	seconds := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: PromptStageName, Help: "Time each stage of a submitted prompt took in the daemon, by stage.",
		Buckets: promptStageBuckets,
	}, []string{"stage"})
	byStage := newClosedVocab(PromptStageName, promptstage.All, func(stage promptstage.Stage) prometheus.Observer {
		return seconds.WithLabelValues(string(stage))
	})
	return promptStages{seconds: seconds, byStage: byStage}
}

// ObservePromptStage implements promptstage.Recorder. The off surface records
// nothing; a stage promptstage.All does not hold panics (closedVocab).
func (s *Surface) ObservePromptStage(stage promptstage.Stage, took time.Duration) {
	if s == nil {
		return
	}
	s.promptStages.byStage.of(stage).Observe(took.Seconds())
}

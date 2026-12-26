package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/shim-store/internal/db"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// gatherRewrites scrapes the rewrites' series, each named with its one label.
func gatherRewrites(t *testing.T, m *rewriteMetrics) map[string]*dto.Metric {
	t.Helper()
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(m)
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	got := map[string]*dto.Metric{}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			name := family.GetName()
			for _, label := range metric.GetLabel() {
				name += " " + label.GetValue()
			}
			got[name] = metric
		}
	}
	return got
}

func TestTheRewritesAreMeasured(t *testing.T) {
	const minute, ms = time.Minute, time.Millisecond
	replaced := db.RewriteReport{Outcome: db.RewriteReplaced, Duration: 4 * minute, OldBytes: 900, NewBytes: 400, PartHeld: 6 * ms, WritesHeld: 128 * ms, ReadsHeld: 47 * ms}
	for _, tt := range []struct {
		name   string
		report db.RewriteReport
		counts map[string]uint64
		saved  float64
	}{
		{"a file replaced", replaced, map[string]uint64{"seconds replaced": 1, "held_seconds part": 1, "held_seconds writes": 1, "held_seconds reads": 1}, 500},
		{"one not worth it", db.RewriteReport{Outcome: db.RewriteNotWorth, Duration: minute, OldBytes: 900, NewBytes: 800, PartHeld: ms}, map[string]uint64{"seconds not_worth": 1, "held_seconds part": 1}, 0},
		{"one that failed at the swap", db.RewriteReport{Outcome: db.RewriteFailed, Duration: minute, OldBytes: 900, NewBytes: 400, PartHeld: ms, WritesHeld: ms, ReadsHeld: ms}, map[string]uint64{"seconds failed": 1, "held_seconds part": 1, "held_seconds writes": 1, "held_seconds reads": 1}, 0},
		{"one stopped before any part", db.RewriteReport{Outcome: db.RewriteStopped, Duration: ms}, map[string]uint64{"seconds stopped": 1}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			m := newRewriteMetrics()

			// Act
			m.observe(tt.report)

			// Assert: every series is served, and only these counted.
			got := gatherRewrites(t, m)
			for _, series := range []string{"seconds replaced", "seconds not_worth", "seconds stopped", "seconds failed", "held_seconds part", "held_seconds writes", "held_seconds reads"} {
				metric, served := got["zettel_store_rewrite_"+series]
				if !served {
					t.Errorf("%s is not served", series)
					continue
				}
				if count := metric.GetHistogram().GetSampleCount(); count != tt.counts[series] {
					t.Errorf("%s counts %d, want %d", series, count, tt.counts[series])
				}
			}
			if saved := got[rewriteSavedName].GetCounter().GetValue(); saved != tt.saved {
				t.Errorf("saved = %v bytes, want %v", saved, tt.saved)
			}
			if took := got["zettel_store_rewrite_seconds "+string(tt.report.Outcome)].GetHistogram().GetSampleSum(); took != tt.report.Duration.Seconds() {
				t.Errorf("took = %vs, want %v", took, tt.report.Duration)
			}
		})
	}
}

// fakeRewriter is a rewrite job that ends with an error, or with the store.
type fakeRewriter struct {
	err    error
	policy db.RewritePolicy
	ended  bool
}

func (f *fakeRewriter) RunRewrites(ctx context.Context, policy db.RewritePolicy) error {
	f.policy = policy
	if f.err == nil {
		<-ctx.Done()
	}
	f.ended = true
	return f.err
}

func TestStopWaitsForTheRewriteJob(t *testing.T) {
	// Arrange
	job := &fakeRewriter{}
	observed := 0
	failed, stop := startRewrites(job, func(db.RewriteReport) { observed++ })

	// Act
	err := stop()

	// Assert
	if err != nil {
		t.Errorf("an orderly stop = %v", err)
	}
	if !job.ended {
		t.Fatal("stop returned before the job had ended")
	}
	job.policy.Observed(db.RewriteReport{})
	if observed != 1 {
		t.Fatal("the job was not given what observes its rewrites")
	}
	select {
	case err := <-failed:
		t.Fatalf("an orderly stop failed with %v", err)
	default:
	}
}

// A signal may end the store while a swap fails, and then nobody reads the job's
// error where it arrives.
func TestStopAnswersTheErrorNobodyRead(t *testing.T) {
	// Arrange
	broken := errors.New("the new file cannot be opened")
	_, stop := startRewrites(&fakeRewriter{err: broken}, nil)

	// Act
	err := stop()

	// Assert
	if !errors.Is(err, broken) {
		t.Fatalf("stop = %v, want the job's error", err)
	}
}

func TestTheRewriteJobsErrorEndsTheStore(t *testing.T) {
	// Arrange
	broken := errors.New("the new file cannot be opened")
	failed, stop := startRewrites(&fakeRewriter{err: broken}, nil)
	log, durable := storePprofLogger()

	// Act
	served, unusable := awaitEnd(nil, nil, failed, log)

	// Assert
	if served != nil || !errors.Is(unusable, broken) {
		t.Fatalf("awaitEnd = %v, %v; want the job's error as the second", served, unusable)
	}
	if err := stop(); err != nil {
		t.Errorf("stop = %v, want the error answered once", err)
	}
	assertShutdownRecord(t, durable, "error", "can no longer serve its database, so it ends and its next start opens the file that is there: "+broken.Error())
}

func TestASignalAndAServersEndAreToldApart(t *testing.T) {
	stopped := errors.New("accept: closed")
	for _, tt := range []struct {
		name    string
		arrange func(signals chan os.Signal, serving chan error)
		served  error
		level   string
		says    string
	}{
		{"a signal", func(signals chan os.Signal, _ chan error) { signals <- syscall.SIGTERM }, nil, "info", "received signal=terminated"},
		{"a server's end", func(_ chan os.Signal, serving chan error) { serving <- stopped }, stopped, "error", "one of the store's servers stopped"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			signals, serving := make(chan os.Signal, 1), make(chan error, 1)
			tt.arrange(signals, serving)
			log, durable := storePprofLogger()

			// Act
			served, unusable := awaitEnd(signals, serving, nil, log)

			// Assert
			if !errors.Is(served, tt.served) || unusable != nil {
				t.Fatalf("awaitEnd = %v, %v; want %v and nil", served, unusable, tt.served)
			}
			assertShutdownRecord(t, durable, tt.level, tt.says)
		})
	}
}

func assertShutdownRecord(t *testing.T, durable *bytes.Buffer, level, says string) {
	t.Helper()
	for _, r := range decodeStoreRecords(t, durable) {
		if r.Operation == "store.shutdown" && r.Level == level && strings.Contains(r.Message, says) {
			return
		}
	}
	t.Fatalf("records = %+v, want a store.shutdown %s record saying %q", decodeStoreRecords(t, durable), level, says)
}

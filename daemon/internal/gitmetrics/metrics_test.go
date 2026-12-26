package gitmetrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"zettel/daemon/internal/gitclient"
)

func TestEveryGitProcessIsCountedByOperationAndOutcome(t *testing.T) {
	// Arrange.
	processes := New()
	reg := prometheus.NewRegistry()
	reg.MustRegister(processes)

	// Act.
	processes.ObserveGitProcess("daemon.gitclient.a", gitclient.ProcessOK, 20*time.Millisecond)
	processes.ObserveGitProcess("daemon.gitclient.a", gitclient.ProcessOK, 2*time.Second)
	processes.ObserveGitProcess("daemon.gitclient.a", gitclient.ProcessNotStarted, 0)
	families, err := reg.Gather()

	// Assert.
	if err != nil || len(families) != 1 || families[0].GetName() != ProcessName {
		t.Fatalf("Gather = %v, %v, want the one series %s", families, err, ProcessName)
	}
	got := map[string]uint64{}
	sums := map[string]float64{}
	for _, m := range families[0].GetMetric() {
		labels := map[string]string{}
		for _, l := range m.GetLabel() {
			labels[l.GetName()] = l.GetValue()
		}
		if len(labels) != 2 || labels["operation"] != "daemon.gitclient.a" {
			t.Fatalf("labels = %v, want the operation and the outcome alone", labels)
		}
		got[labels["outcome"]] = m.GetHistogram().GetSampleCount()
		sums[labels["outcome"]] = m.GetHistogram().GetSampleSum()
	}
	if len(got) != 2 || got["ok"] != 2 || got["not_started"] != 1 {
		t.Fatalf("counts = %v, want 2 ok and 1 not_started", got)
	}
	if sums["ok"] != 2.02 || sums["not_started"] != 0 {
		t.Fatalf("sums = %v, want the seconds the processes ran", sums)
	}
}

package runtimemetrics

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/powerlabels/powerlabelstest"
	"zettel/daemon/internal/recordlock"

	shimv1 "zettel/proto/shim/v1"
)

// daemonOn opens one daemon's surface on root, as each daemon run does.
func daemonOn(t *testing.T, root string) (*Surface, *dlog.TestLogger) {
	t.Helper()
	log := dlog.NewTestLogger()
	s, err := Open(log, root, powerlabelstest.AC())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	s.SetAccountLabeler(func(string) bool { return false })
	t.Cleanup(s.Close)
	return s, log
}

// kindFrame is a frame of counting run 100 stating n observations of kind.
func kindFrame(kind shimv1.ShimLatencyKind, n uint64) *shimv1.ShimMeasurements {
	h := &shimv1.ShimLatencyHistogram{Kind: kind, Count: n, SumSeconds: float64(n)}
	for _, b := range ShimKinds[kind].Buckets {
		h.Buckets = append(h.Buckets, &shimv1.ShimLatencyBucket{UpperBoundSeconds: b, CumulativeCount: n})
	}
	return &shimv1.ShimMeasurements{CountedSinceUnixMs: 100, Latencies: []*shimv1.ShimLatencyHistogram{h}}
}

func errorCauses(log *dlog.TestLogger) []string {
	var out []string
	for _, r := range errorRecords(log) {
		cause, _ := r.Context["error"].(string)
		out = append(out, cause)
	}
	return out
}

func TestASuccessorDaemonCountsAShimsFiguresOnce(t *testing.T) {
	const firstOutput = `zettel_latency_seconds_count{latency="vendor_first_output",workspace="ws1"} `
	const updateGap = `zettel_latency_seconds_count{latency="vendor_update_gap",workspace="ws1"} `
	const loopDelay = `zettel_latency_seconds_count{latency="shim_event_loop_delay",workspace="ws1"} `
	const sent = `zettel_vendor_bytes_sent_total{workspace="ws1"} `
	calls := VendorCallsName + `{` + warmLabels + `} `
	tests := []struct {
		name          string
		before, grown *shimv1.ShimMeasurements
		series        string
		first, rest   string
	}{
		{
			name:   "first output",
			before: kindFrame(shimv1.ShimLatencyKind_SHIM_LATENCY_KIND_FIRST_OUTPUT, 1),
			grown:  kindFrame(shimv1.ShimLatencyKind_SHIM_LATENCY_KIND_FIRST_OUTPUT, 3),
			series: firstOutput, first: "1", rest: "2",
		},
		{
			name:   "update gap",
			before: kindFrame(shimv1.ShimLatencyKind_SHIM_LATENCY_KIND_UPDATE_GAP, 4),
			grown:  kindFrame(shimv1.ShimLatencyKind_SHIM_LATENCY_KIND_UPDATE_GAP, 9),
			series: updateGap, first: "4", rest: "5",
		},
		{
			name:   "event loop delay",
			before: kindFrame(shimv1.ShimLatencyKind_SHIM_LATENCY_KIND_EVENT_LOOP_DELAY, 30),
			grown:  kindFrame(shimv1.ShimLatencyKind_SHIM_LATENCY_KIND_EVENT_LOOP_DELAY, 31),
			series: loopDelay, first: "30", rest: "1",
		},
		{
			name:   "vendor traffic",
			before: frame(100, 500, 10, nil, 0, 0),
			grown:  frame(100, 800, 10, nil, 0, 0),
			series: sent, first: "500", rest: "300",
		},
		{
			name:   "vendor spend",
			before: spendFrame(100, "/home", warmEntry(2, 1000, 50)),
			grown:  spendFrame(100, "/home", warmEntry(5, 1500, 70)),
			series: calls, first: "2", rest: "3",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			old, _ := daemonOn(t, root)
			old.FoldShimMeasurements("ws1", tt.before)
			next, _ := daemonOn(t, root)

			// Act: the adopting daemon sees the totals, then their growth.
			next.FoldShimMeasurements("ws1", tt.before)
			atAdoption := scrape(t, next)
			next.FoldShimMeasurements("ws1", tt.grown)

			// Assert
			mustContain(t, scrape(t, old), tt.series+tt.first+"\n")
			mustContain(t, atAdoption, tt.series+"0\n")
			mustContain(t, scrape(t, next), tt.series+tt.rest+"\n")
		})
	}
}

func TestADaemonBehindTheOtherAddsNothingAndRefusesNothing(t *testing.T) {
	// Arrange: a handover, with the successor already past the old daemon's
	// next frame.
	root := t.TempDir()
	old, oldLog := daemonOn(t, root)
	next, _ := daemonOn(t, root)
	kind := shimv1.ShimLatencyKind_SHIM_LATENCY_KIND_FIRST_OUTPUT
	old.FoldShimMeasurements("ws1", kindFrame(kind, 1))
	next.FoldShimMeasurements("ws1", kindFrame(kind, 5))

	// Act
	old.FoldShimMeasurements("ws1", kindFrame(kind, 3))
	old.FoldShimMeasurements("ws1", kindFrame(kind, 6))

	// Assert: 1 and 1 here, 4 there, 6 in all.
	mustContain(t, scrape(t, old), `zettel_latency_seconds_count{latency="vendor_first_output",workspace="ws1"} 2`+"\n")
	mustContain(t, scrape(t, next), `zettel_latency_seconds_count{latency="vendor_first_output",workspace="ws1"} 4`+"\n")
	if causes := errorCauses(oldLog); strings.Contains(strings.Join(causes, " "), "went") {
		t.Fatalf("a frame behind the other daemon was refused: %v", causes)
	}
}

func TestAClosedSurfaceClaimsNothingSoTheNextDaemonCountsIt(t *testing.T) {
	// Arrange
	root := t.TempDir()
	old, _ := daemonOn(t, root)
	old.Close()

	// Act
	old.FoldShimMeasurements("ws1", frame(100, 500, 10, nil, 0, 0))
	next, _ := daemonOn(t, root)
	next.FoldShimMeasurements("ws1", frame(100, 500, 10, nil, 0, 0))

	// Assert
	mustContain(t, scrape(t, next), `zettel_vendor_bytes_sent_total{workspace="ws1"} 500`+"\n")
}

func TestAFrameWhileAnotherDaemonHoldsTheLedgerIsLeftToALaterOne(t *testing.T) {
	// Arrange
	root := t.TempDir()
	s, _ := daemonOn(t, root)
	lock, held, err := recordlock.HoldIn(filepath.Join(root, countLedgerDir, "ws1"+lockSuffix))
	if err != nil || !held {
		t.Fatalf("hold the lock: held %v, %v", held, err)
	}

	// Act
	s.FoldShimMeasurements("ws1", frame(100, 500, 10, nil, 0, 0))
	during := scrape(t, s)
	if err := lock.Release(); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	s.FoldShimMeasurements("ws1", frame(100, 600, 10, nil, 0, 0))

	// Assert
	if strings.Contains(during, VendorBytesSentName+"{") {
		t.Fatalf("a frame was folded under another holder's lock:\n%s", during)
	}
	mustContain(t, scrape(t, s), `zettel_vendor_bytes_sent_total{workspace="ws1"} 600`+"\n")
}

func TestAClaimWhoseLockFailsToReleaseIsStillCountedAndRecorded(t *testing.T) {
	// Arrange
	s, log := daemonOn(t, t.TempDir())
	s.counted.release = func(lock *recordlock.Record) error {
		return errors.Join(lock.Release(), errors.New("the unlock failed"))
	}

	// Act
	s.FoldShimMeasurements("ws1", frame(100, 500, 10, nil, 0, 0))

	// Assert
	mustContain(t, scrape(t, s), `zettel_vendor_bytes_sent_total{workspace="ws1"} 500`+"\n")
	if got := errorCauses(log); len(got) != 1 || !strings.Contains(got[0], "the unlock failed") {
		t.Fatalf("errors recorded = %q, want the failed release once", got)
	}
}

func TestAnUnreadableMarkFoldsNothingAndIsRecordedOnce(t *testing.T) {
	// Arrange
	root := t.TempDir()
	s, log := daemonOn(t, root)
	mark := filepath.Join(root, countLedgerDir, "ws1.100"+markSuffix)
	if err := os.WriteFile(mark, []byte{0xff, 0xff}, 0o644); err != nil {
		t.Fatalf("write the mark: %v", err)
	}

	// Act
	s.FoldShimMeasurements("ws1", frame(100, 500, 10, nil, 0, 0))
	s.FoldShimMeasurements("ws1", frame(100, 500, 10, nil, 0, 0))
	refused := scrape(t, s)
	if err := os.Remove(mark); err != nil {
		t.Fatalf("remove the mark: %v", err)
	}
	s.FoldShimMeasurements("ws1", frame(100, 500, 10, nil, 0, 0))

	// Assert
	if strings.Contains(refused, VendorBytesSentName+"{") {
		t.Fatalf("figures were folded past an unreadable mark:\n%s", refused)
	}
	errs := errorRecords(log)
	if len(errs) != 1 || errs[0].Context["workspace_id"] != "ws1" || !strings.Contains(errs[0].Context["error"].(string), "decode the count mark") {
		t.Fatalf("error records = %+v, want one naming the mark", errs)
	}
	mustContain(t, scrape(t, s), `zettel_vendor_bytes_sent_total{workspace="ws1"} 500`+"\n")
}

func TestRefusedSpendLeavesTheFramesLatenciesCounted(t *testing.T) {
	// Arrange
	s, _ := daemonOn(t, t.TempDir())
	m := kindFrame(shimv1.ShimLatencyKind_SHIM_LATENCY_KIND_FIRST_OUTPUT, 1)
	m.VendorSpend = spendFrame(100, "/home", warmEntry(1, 1, 1), warmEntry(2, 2, 2)).VendorSpend

	// Act
	s.FoldShimMeasurements("ws1", m)
	body := scrape(t, s)

	// Assert
	mustContain(t, body, `zettel_latency_seconds_count{latency="vendor_first_output",workspace="ws1"} 1`+"\n")
	if strings.Contains(body, VendorCallsName+"{") {
		t.Fatalf("refused spend was folded:\n%s", body)
	}
}

func TestAForgottenWorkspacesMarksAreRemoved(t *testing.T) {
	// Arrange
	root := t.TempDir()
	s, _ := daemonOn(t, root)
	s.FoldShimMeasurements("ws1", frame(100, 500, 10, nil, 0, 0))
	s.FoldShimMeasurements("ws2", frame(100, 500, 10, nil, 0, 0))

	// Act
	s.ForgetWorkspace("ws1")

	// Assert
	entries, err := os.ReadDir(filepath.Join(root, countLedgerDir))
	if err != nil {
		t.Fatalf("read the ledger: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, " "); got != "ws2.100.mark ws2.lock" {
		t.Fatalf("ledger = %q, want only ws2's files", got)
	}
}

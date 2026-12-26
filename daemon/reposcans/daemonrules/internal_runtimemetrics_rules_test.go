package daemonrules

import (
	"slices"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// internalRuntimemetricsDir and internalMetricsapiDir are the packages these rules
// hold, under the daemon module's root: what records a reported duration, and what
// checks it.
const (
	internalRuntimemetricsDir = "internal/runtimemetrics"
	internalMetricsapiDir     = "internal/metricsapi"
)

func TestEveryReportedDurationIsCheckedByValidSeconds(t *testing.T) {
	sourcescan.InPackage(t, internalRuntimemetricsDir)
	// Act
	sites := sourcescan.Sites(t, internalMetricsapiDir, "math.IsNaN(")
	byHand := sourcescan.Sites(t, internalRuntimemetricsDir, "math.IsNaN(")

	// Assert
	if len(byHand) != 0 {
		t.Fatalf("math.IsNaN( in the recorder at %v: a reported duration is checked by internal/metricsapi", byHand)
	}
	if want := []string{"latency.go"}; !slices.Equal(sites, want) {
		t.Fatalf("math.IsNaN( sites = %v, want %v: check a duration with validSeconds", sites, want)
	}
}

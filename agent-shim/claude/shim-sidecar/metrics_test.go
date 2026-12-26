package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/logging/metrics"
	"zettel/shim-claude-sidecar/internal/discover"
)

func TestOpenMetricsSurface(t *testing.T) {
	tests := []struct {
		name      string
		root      func(t *testing.T) string
		wantLevel string
		wantText  string
		wantErr   bool
		wantOpen  bool
	}{
		{name: "off without a root", root: func(*testing.T) string { return "" }, wantLevel: "debug", wantText: "the metrics surface is off"},
		{name: "listening and advertised", root: func(t *testing.T) string { return t.TempDir() }, wantLevel: "info", wantText: "the metrics surface is listening", wantOpen: true},
		{
			name: "a root that cannot hold targets is a boot error",
			root: func(t *testing.T) string {
				root := filepath.Join(t.TempDir(), "root")
				if err := os.WriteFile(root, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				return root
			},
			wantLevel: "error", wantText: "the metrics surface could not open", wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			logf, durable := sidecarPprofLogger()
			root := tt.root(t)

			// Act
			surface, err := openMetricsSurface(root, logf)
			t.Cleanup(func() { closeMetricsSurface(surface, logf) })

			// Assert
			if tt.wantErr != (err != nil) {
				t.Fatalf("err = %v, want error = %v", err, tt.wantErr)
			}
			if tt.wantOpen != (surface != nil) {
				t.Fatalf("surface open = %v, want %v", surface != nil, tt.wantOpen)
			}
			if tt.wantOpen {
				if _, statErr := os.Stat(metrics.TargetPath(root, metrics.ProgramSidecar)); statErr != nil {
					t.Fatalf("no sidecar target advertised: %v", statErr)
				}
			}
			var found bool
			for _, r := range decodeSidecarPprofRecords(t, durable) {
				if r.Operation == "metrics" && r.Level == tt.wantLevel && strings.Contains(r.Message, tt.wantText) {
					found = true
				}
			}
			if !found {
				t.Fatalf("records = %+v, want a metrics %s record containing %q", decodeSidecarPprofRecords(t, durable), tt.wantLevel, tt.wantText)
			}
		})
	}
}

func TestDiscoverysMetricsAreServed(t *testing.T) {
	// Arrange.
	logf, durable := sidecarPprofLogger()
	surface, err := openMetricsSurface(t.TempDir(), logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeMetricsSurface(surface, logf) })
	disc := discover.New(nil, t.TempDir(), logf)

	// Act: once as the boot does, and once more over the same registry.
	first := registerDiscoveryMetrics(surface, disc, logf)
	second := registerDiscoveryMetrics(surface, disc, logf)

	// Assert.
	if first != nil {
		t.Fatalf("registering failed: %v", first)
	}
	families, err := surface.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	var served []string
	for _, family := range families {
		served = append(served, family.GetName())
	}
	if !slices.Contains(served, "zettel_sidecar_scan_seconds") {
		t.Fatalf("the surface serves %v, want the scan's seconds among them", served)
	}
	if second == nil {
		t.Fatal("a second registration of one series was not an error")
	}
	var stated int
	for _, r := range decodeSidecarPprofRecords(t, durable) {
		if r.Operation == "metrics" && r.Level == "error" && strings.Contains(r.Message, "could not register discovery's scan metrics") {
			stated++
		}
	}
	if stated != 1 {
		t.Fatalf("the refused registration was stated %d time(s), want once", stated)
	}
}

func TestDiscoverysMetricsNeedNoSurface(t *testing.T) {
	logf, _ := sidecarPprofLogger()
	if err := registerDiscoveryMetrics(nil, discover.New(nil, t.TempDir(), logf), logf); err != nil {
		t.Fatalf("a surface that is off refused discovery's metrics: %v", err)
	}
}

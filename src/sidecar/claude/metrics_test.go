package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/logging/metrics"
	"zettel/shim-claude-sidecar/internal/discover"

	"github.com/prometheus/client_golang/prometheus"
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

// scrape reads an open surface as the metrics store does.
func scrape(t *testing.T, surface *metrics.Server) string {
	t.Helper()
	response, err := http.Get("http://" + surface.Addr() + "/metrics")
	if err != nil {
		t.Fatalf("scraping the surface: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("reading the scrape: %v", err)
	}
	return string(body)
}

func TestTheSurfaceServesHowManyPathsTheKernelWatches(t *testing.T) {
	// Arrange.
	logf, _ := sidecarPprofLogger()
	surface, err := openMetricsSurface(t.TempDir(), logf)
	if err != nil {
		t.Fatalf("openMetricsSurface: %v", err)
	}
	t.Cleanup(func() { closeMetricsSurface(surface, logf) })
	w := newWatchHarness(t)
	if err := registerWatchMetrics(surface, w.watches, logf); err != nil {
		t.Fatalf("registerWatchMetrics: %v", err)
	}

	// Act.
	w.watches.keep(wanted(w.file(t, "a"), w.file(t, "b"), filepath.Join(w.dir, "absent")))
	got := scrape(t, surface)

	// Assert: only what the kernel took is counted.
	if want := "\nzettel_sidecar_watched_paths 2\n"; !strings.Contains(got, want) {
		t.Fatalf("the scrape holds no %q", want)
	}
}

func TestAWatchGaugeThatCannotBeRegisteredIsABootError(t *testing.T) {
	// Arrange: the name is taken.
	logf, durable := sidecarPprofLogger()
	surface, err := openMetricsSurface(t.TempDir(), logf)
	if err != nil {
		t.Fatalf("openMetricsSurface: %v", err)
	}
	t.Cleanup(func() { closeMetricsSurface(surface, logf) })
	paths := newWatchHarness(t).watches
	if err := registerWatchMetrics(surface, paths, logf); err != nil {
		t.Fatalf("registerWatchMetrics: %v", err)
	}

	// Act.
	err = registerWatchMetrics(surface, paths, logf)

	// Assert.
	if err == nil {
		t.Fatal("a second gauge of the same name was registered")
	}
	for _, r := range decodeSidecarPprofRecords(t, durable) {
		if r.Operation == "metrics" && r.Level == "error" && strings.Contains(r.Message, "could not register zettel_sidecar_watched_paths") {
			return
		}
	}
	t.Fatalf("records = %+v, want the failure on record", decodeSidecarPprofRecords(t, durable))
}

func TestTheOffSurfaceServesNoWatchGauge(t *testing.T) {
	// Arrange.
	logf, _ := sidecarPprofLogger()

	// Act.
	err := registerWatchMetrics(nil, newWatchHarness(t).watches, logf)

	// Assert.
	if err != nil {
		t.Fatalf("registerWatchMetrics(nil) = %v, want nothing to do", err)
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

// TestRegister pins what every metric of the sidecar's shares: a refusal names
// what was refused, is an error, and is on record once.
func TestRegister(t *testing.T) {
	gauge := func(name string) prometheus.Collector {
		return prometheus.NewGauge(prometheus.GaugeOpts{Name: name, Help: "h"})
	}
	tests := []struct {
		name       string
		off        bool
		collectors []prometheus.Collector
		refused    bool
	}{
		{name: "every collector is served", collectors: []prometheus.Collector{gauge("zettel_test_a"), gauge("zettel_test_b")}},
		{name: "a name taken is refused", collectors: []prometheus.Collector{gauge("zettel_test_a"), gauge("zettel_test_a")}, refused: true},
		{name: "a surface that is off takes anything", off: true, collectors: []prometheus.Collector{gauge("zettel_test_a"), gauge("zettel_test_a")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			logf, durable := sidecarPprofLogger()
			var surface *metrics.Server
			if !tt.off {
				opened, err := openMetricsSurface(t.TempDir(), logf)
				if err != nil {
					t.Fatalf("openMetricsSurface: %v", err)
				}
				t.Cleanup(func() { closeMetricsSurface(opened, logf) })
				surface = opened
			}

			// Act.
			err := register(surface, logf, "the test's gauges", tt.collectors...)

			// Assert.
			if (err != nil) != tt.refused {
				t.Fatalf("register = %v, want refused = %v", err, tt.refused)
			}
			stated := 0
			for _, r := range decodeSidecarPprofRecords(t, durable) {
				if r.Operation == "metrics" && r.Level == "error" && strings.Contains(r.Message, "could not register the test's gauges") {
					stated++
				}
			}
			if (stated == 1) != tt.refused || stated > 1 {
				t.Fatalf("the refusal was stated %d time(s), want refused = %v", stated, tt.refused)
			}
		})
	}
}

func TestThePickupDelaysAreServed(t *testing.T) {
	// Arrange.
	logf, durable := sidecarPprofLogger()
	surface, err := openMetricsSurface(t.TempDir(), logf)
	if err != nil {
		t.Fatalf("openMetricsSurface: %v", err)
	}
	t.Cleanup(func() { closeMetricsSurface(surface, logf) })
	read := newPickups(logf)
	read.delays.Observe(0.25)

	// Act: once as the boot does, and once more, when the name is taken.
	first := registerPickupMetrics(surface, read, logf)
	second := registerPickupMetrics(surface, read, logf)

	// Assert.
	if first != nil {
		t.Fatalf("registerPickupMetrics: %v", first)
	}
	if want := "\nzettel_sidecar_pickup_seconds_sum 0.25\n"; !strings.Contains(scrape(t, surface), want) {
		t.Fatalf("the scrape holds no %q", want)
	}
	if second == nil {
		t.Fatal("a second histogram of the same name was registered")
	}
	var stated int
	for _, r := range decodeSidecarPprofRecords(t, durable) {
		if r.Operation == "metrics" && r.Level == "error" && strings.Contains(r.Message, "could not register zettel_sidecar_pickup_seconds") {
			stated++
		}
	}
	if stated != 1 {
		t.Fatalf("the refused registration was stated %d time(s), want once", stated)
	}
}

func TestThePickupDelaysNeedNoSurface(t *testing.T) {
	logf, _ := sidecarPprofLogger()
	if err := registerPickupMetrics(nil, newPickups(logf), logf); err != nil {
		t.Fatalf("a surface that is off refused the pickup delays: %v", err)
	}
}

package metrics

import (
	"maps"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

func TestNewRegistry(t *testing.T) {
	tests := []struct {
		name    string
		program string
		build   string
		wantErr string
	}{
		{name: "known program and build", program: ProgramStore, build: "abc123"},
		{name: "unknown program is refused", program: "emacs", build: "abc123", wantErr: `unknown program "emacs"`},
		{name: "empty build is refused", program: ProgramDaemon, build: "", wantErr: "has no build hash"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			reg, err := NewRegistry(tt.program, tt.build)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
				}
				if reg != nil {
					t.Fatalf("a refused registry was still answered")
				}
				return
			}
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}
			families, err := reg.Gather()
			if err != nil {
				t.Fatalf("Gather: %v", err)
			}
			var info, goRuntime bool
			for _, f := range families {
				if f.GetName() == BuildInfoName {
					labels := map[string]string{}
					for _, l := range f.GetMetric()[0].GetLabel() {
						labels[l.GetName()] = l.GetValue()
					}
					if labels["program"] != tt.program || labels["build"] != tt.build {
						t.Fatalf("build info labels = %v", labels)
					}
					if v := f.GetMetric()[0].GetGauge().GetValue(); v != 1 {
						t.Fatalf("build info value = %v, want 1", v)
					}
					info = true
				}
				if f.GetName() == "go_goroutines" {
					goRuntime = true
				}
			}
			if !info || !goRuntime {
				t.Fatalf("build info present = %v, go runtime present = %v", info, goRuntime)
			}
		})
	}
}

// familyTypes gathers g and answers each family's type by its exported name.
func familyTypes(t *testing.T, g prometheus.Gatherer) map[string]string {
	t.Helper()
	families, err := g.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	types := make(map[string]string, len(families))
	for _, f := range families {
		types[f.GetName()] = f.GetType().String()
	}
	return types
}

// The registry exports what the plain Go collector does, the build info and
// the processor time of garbage collection, and nothing else.
func TestNewRegistryAddsOnlyTheGarbageCollectionCPUClasses(t *testing.T) {
	// Arrange
	plain := prometheus.NewRegistry()
	if err := plain.Register(collectors.NewGoCollector()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	want := familyTypes(t, plain)
	want[BuildInfoName] = "GAUGE"
	for _, name := range []string{
		"go_cpu_classes_gc_total_cpu_seconds_total",
		"go_cpu_classes_gc_mark_assist_cpu_seconds_total",
		"go_cpu_classes_gc_mark_dedicated_cpu_seconds_total",
		"go_cpu_classes_gc_mark_idle_cpu_seconds_total",
		"go_cpu_classes_gc_pause_cpu_seconds_total",
	} {
		want[name] = "COUNTER"
	}

	// Act
	reg, err := NewRegistry(ProgramStore, "abc123")
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	got := familyTypes(t, reg)

	// Assert
	if !maps.Equal(got, want) {
		t.Fatalf("exported families = %v, want %v", got, want)
	}
}

func TestValidProgramCoversExactlyTheClosedSet(t *testing.T) {
	// Arrange
	want := []string{"daemon", "store", "sidecar", "persistent-wifi", "watcher", "login", "chessboard", "news-digest", "resources"}

	// Act / Assert
	if len(Programs) != len(want) {
		t.Fatalf("Programs = %v, want %v", Programs, want)
	}
	for i, p := range want {
		if Programs[i] != p || !ValidProgram(p) {
			t.Fatalf("Programs[%d] = %q, want %q (valid=%v)", i, Programs[i], p, ValidProgram(p))
		}
	}
	if ValidProgram("shim") {
		t.Fatalf("shim is not a scraped program")
	}
}

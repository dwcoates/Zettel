package stack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/integration/harness"
)

func TestASharedWorldWhoseBuildFailedFailsEveryTestThatAsks(t *testing.T) {
	// Arrange
	var s sharedWorld
	build := func() *World { panic(harness.SuiteFatal{Message: "no store binary"}) }
	first, second := harness.NewRecordingTB(t, "TestFirst"), harness.NewRecordingTB(t, "TestSecond")

	// Act
	harness.Within(func() { s.viewFor(first, build) })
	harness.Within(func() { s.viewFor(second, build) })

	// Assert
	for _, r := range []*harness.RecordingTB{first, second} {
		if !strings.Contains(r.Failures(), "the shared World did not build: no store binary") {
			t.Errorf("%s failures = %q, want the build's failure", r.Name(), r.Failures())
		}
	}
}

func TestASharedWorldWhoseBuildLackedAPreconditionSkipsEveryTestThatAsks(t *testing.T) {
	// Arrange
	var s sharedWorld
	build := func() *World { panic(harness.SuiteSkip{Reason: "no node on PATH"}) }
	r := harness.NewRecordingTB(t, "TestFirst")

	// Act
	harness.Within(func() { s.viewFor(r, build) })

	// Assert
	if r.Failures() != "SKIP: e2e: the shared World did not build: no node on PATH" {
		t.Fatalf("failures = %q, want the build's skip", r.Failures())
	}
}

func TestASharedWorldIsBuiltOnceForEveryTestThatAsks(t *testing.T) {
	// Arrange
	var s sharedWorld
	builds := 0
	build := func() *World { builds++; panic(harness.SuiteFatal{Message: "stop after counting"}) }

	// Act
	for i := 0; i < 3; i++ {
		harness.Within(func() { s.viewFor(harness.NewRecordingTB(t, "TestAsker"), build) })
	}

	// Assert
	if builds != 1 {
		t.Fatalf("builds = %d, want 1", builds)
	}
}

func TestStoppingASharedStoreIsRefused(t *testing.T) {
	// Arrange
	s := &Store{t: t, shared: true}
	var got any

	// Act
	func() {
		defer func() { got = recover() }()
		s.Stop()
	}()

	// Assert
	if msg, _ := got.(string); !strings.Contains(msg, "Stop on the shared World's store") {
		t.Fatalf("recovered %v, want the shared store's Stop refused", got)
	}
}

func TestStoppingASharedSidecarIsRefused(t *testing.T) {
	// Arrange
	s := &Sidecar{t: t, shared: true}
	var got any

	// Act
	func() {
		defer func() { got = recover() }()
		s.Stop()
	}()

	// Assert
	if msg, _ := got.(string); !strings.Contains(msg, "Stop on the shared World's sidecar") {
		t.Fatalf("recovered %v, want the shared sidecar's Stop refused", got)
	}
}

func TestReleaseDetachedShellOpensTheGateOnce(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		world    func(gate string) *World
		wantFail string
		wantGate bool
	}{
		{
			name:     "a parked shell is released",
			world:    func(gate string) *World { return &World{detachGate: gate} },
			wantGate: true,
		},
		{
			name: "a gate another step opened never parks this one's shell",
			world: func(gate string) *World {
				w := &World{detachGate: gate}
				w.ReleaseDetachedShell(t)
				return w
			},
			wantFail: "open the detach gate",
			wantGate: true,
		},
		{
			name:     "a World whose vendor has no gate",
			world:    func(string) *World { return &World{} },
			wantFail: "has no detach gate",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Arrange
			gate := filepath.Join(t.TempDir(), "detach-gate")
			w := tt.world(gate)
			r := harness.NewRecordingTB(t, "TestStep")

			// Act
			harness.Within(func() { w.ReleaseDetachedShell(r) })

			// Assert
			if got := r.Failures(); (tt.wantFail == "") != (got == "") || !strings.Contains(got, tt.wantFail) {
				t.Errorf("failures = %q, want %q", got, tt.wantFail)
			}
			if _, err := os.Stat(gate); (err == nil) != tt.wantGate {
				t.Errorf("stat the gate = %v, want it open: %v", err, tt.wantGate)
			}
		})
	}
}

package profile

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
	"zettel/testrun/testenv"
)

func unit(id string, p run.Profiler, env ...string) run.Spec {
	return run.Spec{Unit: sched.Unit{ID: id}, Argv: []string{"prog", "-x"}, Env: env, Profiler: p}
}

func TestDir(t *testing.T) {
	tests := []struct {
		name, log, want, wantErr string
	}{
		{name: "beside the log, in the log's directory", log: "/logs/run-1/test-all.log", want: "/logs/run-1/profiles"},
		{name: "a run with no log cannot profile", log: "", wantErr: "has none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got, err := Dir(tt.log)

			// Assert.
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Dir(%q) = %q, %v; want %q", tt.log, got, err, tt.want)
			}
		})
	}
}

func TestApply(t *testing.T) {
	noEnv := func(string) string { return "" }
	tests := []struct {
		name     string
		spec     run.Spec
		getenv   func(string) string
		wantArgv []string
		wantEnv  []string
	}{
		{
			name:     "a Go test binary writes its profile into its unit's directory",
			spec:     unit("d:internal/x#0", run.GoTestProfiler, "A=1"),
			getenv:   noEnv,
			wantArgv: []string{"prog", "-x", "-test.cpuprofile=@D@/d_internal_x_0/" + GoProfile},
			wantEnv:  []string{"A=1", testenv.ProfileDir + "=@D@/d_internal_x_0"},
		},
		{
			name:     "a node unit turns on node's profiler",
			spec:     unit("w/feed#1", run.NodeProfiler),
			getenv:   noEnv,
			wantArgv: []string{"prog", "-x"},
			wantEnv:  []string{testenv.ProfileDir + "=@D@/w_feed_1", `NODE_OPTIONS=--cpu-prof --cpu-prof-dir="@D@/w_feed_1" --import=` + exitOnTerm},
		},
		{
			name:     "a node unit keeps the runner's NODE_OPTIONS",
			spec:     unit("w", run.NodeProfiler),
			getenv:   func(k string) string { return map[string]string{"NODE_OPTIONS": "--max-old-space-size=99"}[k] },
			wantArgv: []string{"prog", "-x"},
			wantEnv:  []string{testenv.ProfileDir + "=@D@/w", `NODE_OPTIONS=--max-old-space-size=99 --cpu-prof --cpu-prof-dir="@D@/w" --import=` + exitOnTerm},
		},
		{
			name:     "a node unit's own NODE_OPTIONS wins over the runner's",
			spec:     unit("w", run.NodeProfiler, "NODE_OPTIONS=--own"),
			getenv:   func(k string) string { return map[string]string{"NODE_OPTIONS": "--runner"}[k] },
			wantArgv: []string{"prog", "-x"},
			wantEnv:  []string{"NODE_OPTIONS=--own", testenv.ProfileDir + "=@D@/w", `NODE_OPTIONS=--own --cpu-prof --cpu-prof-dir="@D@/w" --import=` + exitOnTerm},
		},
		{
			name:     "any other unit is only told its directory",
			spec:     unit("ert:x", run.NoProfiler),
			getenv:   noEnv,
			wantArgv: []string{"prog", "-x"},
			wantEnv:  []string{testenv.ProfileDir + "=@D@/ert_x"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			dir := t.TempDir()
			sub := func(xs []string) []string {
				out := make([]string, len(xs))
				for i, x := range xs {
					out[i] = strings.ReplaceAll(x, "@D@", dir)
				}
				return out
			}
			before := slices.Clone(tt.spec.Argv)

			// Act.
			got, err := Apply([]run.Spec{tt.spec}, dir, tt.getenv)

			// Assert.
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got[0].Argv, sub(tt.wantArgv)) {
				t.Errorf("argv = %q, want %q", got[0].Argv, sub(tt.wantArgv))
			}
			if !slices.Equal(got[0].Env, sub(tt.wantEnv)) {
				t.Errorf("env = %q, want %q", got[0].Env, sub(tt.wantEnv))
			}
			if !slices.Equal(tt.spec.Argv, before) {
				t.Errorf("the input spec's argv changed to %q", tt.spec.Argv)
			}
			unitDir := filepath.Join(dir, testenv.ProfileName(tt.spec.ID))
			if info, err := os.Stat(unitDir); err != nil || !info.IsDir() {
				t.Errorf("the unit's directory %s was not created: %v", unitDir, err)
			}
		})
	}
}

// profiledNodeBound bounds a node process that starts, is terminated and writes
// its profile. Measured 0.13s to 0.92s over 8 runs at a load average of 45 on
// 16 cores (2026-12-23), so this is 2.7 times the slowest.
const profiledNodeBound = 2500 * time.Millisecond

func TestApplyProfilesATerminatedVitestProcess(t *testing.T) {
	tests := []struct {
		name string
		// program is the node program started, under the test's directory.
		program      string
		wantStatus   string
		wantProfiles int
	}{
		{name: "vitest's worker exits and writes its profile", program: "node_modules/vitest/dist/workers/forks.mjs", wantStatus: "exit status 143", wantProfiles: 1},
		{name: "a process a test starts still ends by the signal", program: "src/main.mjs", wantStatus: "signal: terminated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a node process that says it is up and then only waits,
			// as a vitest worker does once its tests are done.
			dir := t.TempDir()
			program := filepath.Join(dir, tt.program)
			if err := os.MkdirAll(filepath.Dir(program), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(program, []byte(`console.log("up"); setInterval(() => {}, 1e6)`), 0o644); err != nil {
				t.Fatal(err)
			}
			specs, err := Apply([]run.Spec{unit("w", run.NodeProfiler)}, dir, func(string) string { return "" })
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), profiledNodeBound)
			defer cancel()
			cmd := exec.CommandContext(ctx, "node", program)
			cmd.Env = append(os.Environ(), specs[0].Env...)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
				t.Fatalf("the node process said %q, never that it was up: %v", line, err)
			}

			// Act.
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			waitErr := cmd.Wait()

			// Assert.
			if waitErr == nil || waitErr.Error() != tt.wantStatus {
				t.Fatalf("the terminated process ended with %v, want %s", waitErr, tt.wantStatus)
			}
			profiles, err := filepath.Glob(filepath.Join(dir, "w", "*.cpuprofile"))
			if err != nil || len(profiles) != tt.wantProfiles {
				t.Fatalf("profiles = %q, %v; want %d", profiles, err, tt.wantProfiles)
			}
		})
	}
}

// A confined unit reads only what its confine line keeps, which was written
// before the profiling variables were set.
func TestApplyHasAConfinedUnitKeepWhatProfilingSets(t *testing.T) {
	tests := []struct {
		name     string
		profiler run.Profiler
		want     []string
	}{
		{name: "a script", profiler: run.NoProfiler, want: []string{testenv.ProfileDir}},
		{name: "a Go test binary", profiler: run.GoTestProfiler, want: []string{testenv.ProfileDir}},
		{name: "a node process", profiler: run.NodeProfiler, want: []string{testenv.ProfileDir, "NODE_OPTIONS"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			spec := unit("u", tt.profiler, "OWN=1")
			spec.Argv = confine.ConfineCommand("/bin/testrun", "/w/u.sb", spec.Env, spec.Argv)

			// Act
			got, err := Apply([]run.Spec{spec}, t.TempDir(), func(string) string { return "" })
			if err != nil {
				t.Fatal(err)
			}

			// Assert
			line, err := confine.ParseConfine(got[0].Argv[2:])
			if err != nil {
				t.Fatal(err)
			}
			seen := confine.ConfinedEnv(got[0].Env, line.Keep)
			for _, name := range append(tt.want, "OWN") {
				if !slices.ContainsFunc(seen, func(kv string) bool { return strings.HasPrefix(kv, name+"=") }) {
					t.Errorf("the confined unit's environment %q lacks %s", seen, name)
				}
			}
		})
	}
}

func TestApplyFailsWhenAUnitsDirectoryCannotBeMade(t *testing.T) {
	// Arrange.
	blocked := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act.
	got, err := Apply([]run.Spec{unit("u", run.NoProfiler)}, blocked, func(string) string { return "" })

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "create the profiles directory of unit u") {
		t.Fatalf("err = %v, want the unit's directory named", err)
	}
	if got != nil {
		t.Fatalf("specs = %v, want none on failure", got)
	}
}

func TestApplyRefusesADirectoryNodeOptionsCannotCarry(t *testing.T) {
	// Act.
	_, err := Apply([]run.Spec{unit("u", run.NodeProfiler)}, filepath.Join(t.TempDir(), `a"b`), func(string) string { return "" })

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "double quote") {
		t.Fatalf("err = %v, want the double quote refused", err)
	}
}

func TestApplyPanicsOnAnUndefinedProfiler(t *testing.T) {
	// Arrange.
	defer func() {
		// Assert.
		if r := recover(); r == nil || !strings.Contains(r.(string), "does not define") {
			t.Fatalf("recovered %v, want the undefined Profiler named", r)
		}
	}()

	// Act.
	_, _ = Apply([]run.Spec{unit("u", run.Profiler(99))}, t.TempDir(), func(string) string { return "" })
}

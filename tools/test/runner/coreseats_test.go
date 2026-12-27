package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/logging/testgovernor"
	"zettel/logging/zettelhome"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/proctable"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/seats"
)

func TestAMeasurementSharesTheTestRunsCores(t *testing.T) {
	// Arrange: the user has turned the governor off.
	home := t.TempDir()
	t.Setenv(zettelhome.Env, home)
	if err := testgovernor.For(zettelhome.At(home)).Set(true); err != nil {
		t.Fatal(err)
	}
	getenv := func(name string) string { return map[string]string{cores.EnvBackground: "nice-19"}[name] }
	dir := t.TempDir()
	var said bytes.Buffer

	// Act
	host, off, err := measurementHost(getenv, 16, dir, &run.Log{Out: &said, Err: &said, Now: time.Now})

	// Assert
	seats, seatsErr := cores.PoolSeats(16)
	if err != nil || seatsErr != nil || host.Pool.Dir != dir || host.Pool.N != seats || host.Rank != 19 {
		t.Fatalf("pool %+v at rank %d (%v, %v); want the %d seats under %s at rank 19", host.Pool, host.Rank, err, seatsErr, seats, dir)
	}
	if isOff, err := off(); err != nil || !isOff {
		t.Fatalf("the governor off = %v, %v; want the user's switch", isOff, err)
	}
}

func TestPlanHostReadsWhatIsInForce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		off      bool
		shared   bool
		governed bool
		budget   func(float64) bool
	}{
		{"a run that shares the host obeys a governor that is on", false, true, true, func(b float64) bool { return b == 0 }},
		{"and a budget by the machine's setup while it is off", true, true, false, func(b float64) bool {
			return b == cores.PluggedInBudget || b == cores.BatteryBudget || b == cores.LidOpenBudget
		}},
		{"a run told to use the whole host obeys neither", false, false, false, func(b float64) bool { return b == 16 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			home := t.TempDir()
			t.Setenv(zettelhome.Env, home)
			if err := testgovernor.For(zettelhome.At(home)).Set(tc.off); err != nil {
				t.Fatal(err)
			}
			var said bytes.Buffer
			plan := cores.Plan{Seats: 11, Dir: filepath.Join(t.TempDir(), "cores"), Shared: tc.shared}

			// Act
			host, off, err := planHost(plan, 16, 19, &run.Log{Out: &said, Err: &said, Now: time.Now})
			if err != nil {
				t.Fatal(err)
			}
			force, err := host.InForce()

			// Assert
			if err != nil || force.Governed != tc.governed || !tc.budget(force.Budget) || (off != nil) != tc.shared {
				t.Fatalf("in force = %+v, %v, switch read %v; want governed %v", force, err, off != nil, tc.governed)
			}
		})
	}
}

func TestPlanHostRefusesAnUngovernedRunAPoolItCannotMake(t *testing.T) {
	// Arrange: a file stands where the run's own pool goes.
	dir := filepath.Join(t.TempDir(), "cores")
	if err := os.WriteFile(dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer

	// Act
	_, _, err := planHost(cores.Plan{Seats: 11, Dir: dir}, 16, 19, &run.Log{Out: &said, Err: &said, Now: time.Now})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "create the ungoverned run's own core pool") {
		t.Fatalf("err = %v, want the pool's directory named", err)
	}
}

func TestAMeasurementIsRefusedSeatsItMayNotTake(t *testing.T) {
	cases := []struct {
		name   string
		env    map[string]string
		numCPU int
		want   string
	}{
		{"inside another run's unit", map[string]string{cores.EnvBackground: "nice-19", cores.NestedEnv: "1"}, 16, "started inside another run's unit"},
		{"asked to run ungoverned", map[string]string{cores.EnvBackground: "nice-19", cores.UngovernedEnv: "1"}, 16, "never runs outside the cores"},
		{"with no rank", map[string]string{cores.EnvBackground: "yes"}, 16, "is not the nice-<niceness>"},
		{"on a host too small to share", map[string]string{cores.EnvBackground: "nice-19"}, 1, "not one whole core"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var said bytes.Buffer

			// Act
			_, _, err := measurementHost(func(name string) string { return tc.env[name] }, tc.numCPU, t.TempDir(), &run.Log{Out: &said, Err: &said, Now: time.Now})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTheGovernorsSwitchIsReadUnderZettelsHome(t *testing.T) {
	for _, tc := range []struct {
		name string
		off  bool
	}{
		{"turned off", true},
		{"left on", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			home := t.TempDir()
			t.Setenv(zettelhome.Env, home)
			if err := testgovernor.For(zettelhome.At(home)).Set(tc.off); err != nil {
				t.Fatal(err)
			}

			// Act
			read, err := governorSwitch()
			if err != nil {
				t.Fatal(err)
			}
			off, err := read()

			// Assert
			if err != nil || off != tc.off {
				t.Fatalf("off = %v (%v), want %v", off, err, tc.off)
			}
		})
	}
}

func TestTheGovernorsSwitchIsNotFoundWithoutAHome(t *testing.T) {
	// Arrange
	t.Setenv(zettelhome.Env, "not/absolute")

	// Act
	_, err := governorSwitch()

	// Assert
	if err == nil || !strings.Contains(err.Error(), "find the CPU governor's switch") {
		t.Fatalf("err = %v, want it to say the governor's switch was not found", err)
	}
}

// The governor is wired to take off, of a unit that ended, what its own reads of
// the tests' CPU counted of it: a real process with a unit's marks, as the kernel
// answers it.
func TestTheGovernorTakesWhatItsReadsCountedOffAUnitThatEnded(t *testing.T) {
	// Arrange: a unit's process that has used some CPU and now waits.
	tag := cores.UnitTag(os.Getpid(), "u")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), envIdles+"=1", cores.NestedEnv+"=1", cores.UnitEnvEntry(os.Getpid(), "u"))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(in.Close(), cmd.Wait()); err != nil {
			t.Errorf("the unit's process: %v", err)
		}
	})
	if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	used, err := proctable.ProcessCPU(cmd.Process.Pid)
	if err != nil || used <= 0 {
		t.Fatalf("the unit's process used %v, %v; want some CPU", used, err)
	}
	g, err := newGovernor(seats.Pool{}, nil, nil, &run.Log{Out: io.Discard, Err: io.Discard, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, readErr := g.Tests()
	unseen := g.Unseen([]cores.EndedUnit{{Tag: tag, CPU: used}})

	// Assert
	if readErr != nil || unseen != 0 {
		t.Fatalf("%v of the unit's %vs unseen (%v); want none, as the read saw them all", unseen, used, readErr)
	}
}

package profiling

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// recorder keeps every event a profile records.
type recorder struct{ events []Event }

func (r *recorder) record(e Event) { r.events = append(r.events, e) }

func (r *recorder) kinds() []EventKind {
	out := make([]EventKind, len(r.events))
	for i, e := range r.events {
		out[i] = e.Kind
	}
	return out
}

func TestStartExitProfileWritesItsProfileWhenStopped(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "unit", "TestX")
	rec := &recorder{}
	want := filepath.Join(dir, fmt.Sprintf("daemon-%d.cpu.pprof", os.Getpid()))

	// Act
	stop, err := startExitProfile("daemon", dir, newFakeCPU(t), rec.record)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	stop()

	// Assert
	if !slices.Equal(rec.kinds(), []EventKind{ExitStarted, ExitStopped}) {
		t.Fatalf("events = %v, want one start and one stop however often stop is called", rec.events)
	}
	if !slices.Equal(rec.events[0].Files, []string{want}) || !slices.Equal(rec.events[1].Files, []string{want}) || rec.events[1].Reason != "exit" {
		t.Fatalf("events = %+v, want both naming %s and the stop's reason exit", rec.events, want)
	}
	raw, err := os.ReadFile(want)
	if err != nil || len(raw) == 0 {
		t.Fatalf("the profile %s = %d bytes, %v; want a written profile", want, len(raw), err)
	}
}

func TestAWholeLifeProfileIsFinishedWhenItsProcessIsSignalled(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	taken := make(chan Event, 1)
	rec := &recorder{}
	stop, err := startExitProfile("daemon", dir, newFakeCPU(t), func(e Event) {
		if e.Kind == ExitTaken {
			taken <- e
			return
		}
		rec.record(e)
	})
	if err != nil {
		t.Fatal(err)
	}
	standing, err := UnfinishedExitProfiles(dir)
	path := filepath.Join(dir, fmt.Sprintf("daemon-%d.cpu.pprof", os.Getpid()))
	if want := (ExitProfile{PID: os.Getpid(), Path: path, Unfinished: path + ".unfinished"}); err != nil || !slices.Equal(standing, []ExitProfile{want}) {
		t.Fatalf("UnfinishedExitProfiles = %+v, %v, want %+v", standing, err, want)
	}
	self, err := os.FindProcess(standing[0].PID)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	if err := self.Signal(Signal); err != nil {
		t.Fatal(err)
	}
	e := <-taken
	stop()

	// Assert
	if raw, err := os.ReadFile(path); err != nil || len(raw) == 0 {
		t.Fatalf("the profile %s = %d bytes, %v; want a written profile", path, len(raw), err)
	}
	if left, err := UnfinishedExitProfiles(dir); err != nil || len(left) != 0 {
		t.Fatalf("UnfinishedExitProfiles = %+v, %v, want none left", left, err)
	}
	if e.Reason != "signal" || !slices.Equal(e.Files, []string{path}) || !slices.Equal(rec.kinds(), []EventKind{ExitStarted}) {
		t.Fatalf("taken = %+v, other events = %v, want the profile written once, for the signal", e, rec.events)
	}
	if d := Describe("daemon", e); d.Operation != "profiling.exit_taken" || d.Level != "info" {
		t.Fatalf("the taking is recorded as %+v, want profiling.exit_taken at info", d)
	}
}

func TestAWholeLifeProfileThatCannotBeNamedIsRecordedAsAFailure(t *testing.T) {
	// Arrange: a directory stands where the finished profile goes.
	dir := t.TempDir()
	rec := &recorder{}
	stop, err := startExitProfile("daemon", dir, newFakeCPU(t), rec.record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, fmt.Sprintf("daemon-%d.cpu.pprof", os.Getpid()), "x"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	stop()

	// Assert
	if !slices.Equal(rec.kinds(), []EventKind{ExitStarted, Failed}) || !strings.Contains(rec.events[1].Err.Error(), "name the whole-life cpu profile") {
		t.Fatalf("events = %+v, want the failure to name the profile recorded", rec.events)
	}
}

func TestUnfinishedExitProfilesReadsOnlyWhatIsStillBeingTaken(t *testing.T) {
	tests := []struct {
		name    string
		files   []string
		missing bool
		want    []int
		wantErr string
	}{
		{name: "a directory that is not there", missing: true},
		{name: "finished and foreign files", files: []string{"daemon-7.cpu.pprof", "workspaces.tsv"}},
		{name: "two processes'", files: []string{"daemon-7.cpu.pprof.unfinished", "store-9.cpu.pprof.unfinished", "daemon-8.cpu.pprof"}, want: []int{7, 9}},
		{name: "one naming no process", files: []string{"daemon.cpu.pprof.unfinished"}, wantErr: "names no process"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			for _, name := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tt.missing {
				dir = filepath.Join(dir, "missing")
			}

			// Act
			got, err := UnfinishedExitProfiles(dir)

			// Assert
			if (err != nil) != (tt.wantErr != "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
			}
			var pids []int
			for _, p := range got {
				pids = append(pids, p.PID)
			}
			if !slices.Equal(pids, tt.want) {
				t.Fatalf("UnfinishedExitProfiles = %+v, want processes %v", got, tt.want)
			}
		})
	}
}

func TestStartExitProfileFailsLoudly(t *testing.T) {
	blocked := func(t *testing.T) string {
		file := filepath.Join(t.TempDir(), "a-file")
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(file, "sub")
	}
	open := func(t *testing.T) string { return t.TempDir() }
	tests := []struct {
		name    string
		dir     func(t *testing.T) string
		cpu     *fakeCPU
		wantErr string
	}{
		{name: "a directory that cannot be made", dir: blocked, cpu: &fakeCPU{}, wantErr: "create the whole-life profile's directory"},
		{name: "a process already profiling", dir: open, cpu: &fakeCPU{into: io.Discard}, wantErr: "start the whole-life cpu profile"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			rec := &recorder{}

			// Act
			stop, err := startExitProfile("store", tt.dir(t), tt.cpu, rec.record)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) || stop != nil {
				t.Fatalf("stop %v, err %v; want no stop and an error containing %q", stop != nil, err, tt.wantErr)
			}
			if len(rec.events) != 1 || rec.events[0].Kind != Failed || rec.events[0].Reason != "exit_profile" || !errors.Is(rec.events[0].Err, err) {
				t.Fatalf("events = %+v, want one failure recording the cause", rec.events)
			}
			if d := Describe("store", rec.events[0]); d.Level != "error" || !strings.Contains(fmt.Sprint(d.Context()["cause"]), tt.wantErr) {
				t.Fatalf("the failure is recorded as %+v, want an error naming the cause", d)
			}
		})
	}
}

func TestArmProfilesTheWholeLifeWhenAskedAndArmsNoSession(t *testing.T) {
	// Arrange
	root, dir := t.TempDir(), t.TempDir()
	getenv := func(k string) string {
		return map[string]string{RootEnvironment: root, ExitProfileEnvironment: dir}[k]
	}
	rec := &recorder{}

	// Act
	stop, err := arm("sidecar", &fakeLevel{}, newFakeCPU(t), rec.record, getenv)
	if err != nil {
		t.Fatal(err)
	}
	stop()

	// Assert
	if !slices.Equal(rec.kinds(), []EventKind{ExitStarted, ExitStopped}) {
		t.Fatalf("events = %v, want the whole-life profile started and written", rec.events)
	}
	if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf("sidecar-%d.cpu.pprof", os.Getpid()))); err != nil {
		t.Fatalf("the whole-life profile was not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ArmedDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the armed directory stat = %v, want none: a whole-life profile arms no session", err)
	}
}

func TestArmFailsWhenTheWholeLifeProfileCannotStart(t *testing.T) {
	// Arrange
	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	getenv := func(k string) string { return map[string]string{ExitProfileEnvironment: file}[k] }
	rec := &recorder{}

	// Act
	_, err := arm("daemon", &fakeLevel{}, newFakeCPU(t), rec.record, getenv)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "start the whole-life profile") {
		t.Fatalf("err = %v, want the whole-life profile's failure", err)
	}
	if !slices.Equal(rec.kinds(), []EventKind{Failed}) {
		t.Fatalf("events = %v, want the failure recorded", rec.events)
	}
}

func TestWholeLifeProfilesOnlyWhenAskedTo(t *testing.T) {
	blocked := func(t *testing.T) string {
		file := filepath.Join(t.TempDir(), "a-file")
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return file
	}
	tests := []struct {
		name    string
		dir     func(t *testing.T) string
		want    []EventKind
		wantErr string
	}{
		{name: "not asked", dir: func(*testing.T) string { return "" }},
		{name: "asked", dir: func(t *testing.T) string { return t.TempDir() }, want: []EventKind{ExitStarted, ExitStopped}},
		{name: "asked into a directory that cannot be made", dir: blocked, want: []EventKind{Failed}, wantErr: "start the whole-life profile"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := tt.dir(t)
			getenv := func(k string) string { return map[string]string{ExitProfileEnvironment: dir}[k] }
			rec := &recorder{}

			// Act
			stop, err := WholeLife("zettel-login", newFakeCPU(t), rec.record, getenv)
			if stop != nil {
				stop()
			}

			// Assert
			if (err != nil) != (tt.wantErr != "") || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
			}
			if !slices.Equal(rec.kinds(), tt.want) {
				t.Fatalf("events = %v, want %v", rec.events, tt.want)
			}
		})
	}
}

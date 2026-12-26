package profiling

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// fakeCPU is a CPU profile that costs nothing: it refuses a second start as
// the runtime does, and writes its whole content as it stops, so a profile
// closed before its stop is found empty.
type fakeCPU struct {
	into io.Writer
	err  error
}

var errProfiling = errors.New("cpu profiling already in use")

func (f *fakeCPU) Start(w io.Writer) error {
	if f.into != nil {
		return errProfiling
	}
	f.into = w
	return nil
}

func (f *fakeCPU) Stop() {
	_, f.err = f.into.Write([]byte("a cpu profile"))
	f.into = nil
}

// newFakeCPU is a fakeCPU whose test fails when a stopped profile could not be
// written.
func newFakeCPU(t *testing.T) *fakeCPU {
	t.Helper()
	f := &fakeCPU{}
	t.Cleanup(func() {
		if f.err != nil {
			t.Errorf("the cpu profile could not be written: %v", f.err)
		}
	})
	return f
}

// TestTheRuntimesProfileIsReadable is the one test on the real profile, taken
// the way a runtime takes it: each costs the 200 ms the runtime's stop sleeps.
// It never runs in parallel, since Go holds one CPU profile per process.
func TestTheRuntimesProfileIsReadable(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	getenv := func(k string) string { return map[string]string{ExitProfileEnvironment: dir}[k] }
	rec := &recorder{}

	// Act
	stop, err := Arm("daemon", &fakeLevel{}, rec.record, getenv)
	if err != nil {
		t.Fatal(err)
	}
	secondErr := runtimeCPU{}.Start(io.Discard)
	stop()

	// Assert: a pprof profile is a gzipped protobuf message.
	if secondErr == nil {
		t.Fatal("a second profile started, want it refused while the first runs")
	}
	f, err := os.Open(filepath.Join(dir, fmt.Sprintf("daemon-%d.cpu.pprof", os.Getpid())))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	unzipped, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("the profile is no gzip stream: %v", err)
	}
	raw, err := io.ReadAll(unzipped)
	if err != nil || len(raw) == 0 {
		t.Fatalf("the profile unzips to %d bytes, %v; want a whole one", len(raw), err)
	}
}

func TestProductionProfilesWithTheRuntimesProfile(t *testing.T) {
	// Act
	p, err := New(Options{Runtime: "daemon", Root: "/r", Events: func(Event) {}, Level: &fakeLevel{}})

	// Assert
	if err != nil || p.opts.CPU != (runtimeCPU{}) {
		t.Fatalf("New = %+v, %v; want the runtime's own cpu profile when none is given", p, err)
	}
}

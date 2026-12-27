package unitproc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestCommand(t *testing.T) {
	// Arrange
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	environ := []string{"PATH=/bin", "ZETTEL_HOME=/home/zettel", "TMPDIR=/run", "ZETTEL_STATE_DIR=/state"}
	before := slices.Clone(environ)
	tests := []struct {
		name string
		unit Unit
		argv []string
		env  []string
	}{
		{
			name: "it names no running install and its own temp root",
			unit: Unit{Argv: []string{"/bin/a.test", "-v"}, Dir: "/repo/m", Root: "/tmp/tu-1"},
			argv: []string{"/bin/a.test", "-v"},
			env:  []string{"PATH=/bin", "TMPDIR=/run", "TMPDIR=/tmp/tu-1", BashCompat},
		},
		{
			name: "a prefix goes before its command, and its own environment last",
			unit: Unit{Prefix: []string{"/usr/sbin/taskpolicy", "-d", "default"}, Argv: []string{"/bin/a.test"}, Dir: "/repo/m", Env: []string{"TMPDIR=/own"}, Root: "/tmp/tu-1"},
			argv: []string{"/usr/sbin/taskpolicy", "-d", "default", "/bin/a.test"},
			env:  []string{"PATH=/bin", "TMPDIR=/run", "TMPDIR=/tmp/tu-1", BashCompat, "TMPDIR=/own"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			cmd := Command(tt.unit, environ, out)

			// Assert
			if cmd.Path != tt.argv[0] || !slices.Equal(cmd.Args, tt.argv) || cmd.Dir != "/repo/m" {
				t.Errorf("command = %q %q in %q, want %q in /repo/m", cmd.Path, cmd.Args, cmd.Dir, tt.argv)
			}
			if !slices.Equal(cmd.Env, tt.env) {
				t.Errorf("env = %q, want %q", cmd.Env, tt.env)
			}
			if cmd.Stdout != out || cmd.Stderr != out {
				t.Errorf("a stream does not go to the unit's output")
			}
			if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
				t.Errorf("the unit does not lead its own process group")
			}
			if !slices.Equal(environ, before) {
				t.Errorf("the run's own environment was changed to %q", environ)
			}
		})
	}
}

func TestNewRootIsAFreshDirectoryUnderItsParent(t *testing.T) {
	// Arrange
	parent := t.TempDir()

	// Act
	a, errA := NewRoot(parent)
	b, errB := NewRoot(parent)

	// Assert
	if errA != nil || errB != nil || a == b || filepath.Dir(a) != parent {
		t.Fatalf("NewRoot = %q, %v and %q, %v; want two directories under %s", a, errA, b, errB, parent)
	}
}

// endEnv has this test binary, run again, end the way it names.
const endEnv = "UNITPROC_TEST_END"

func TestMain(m *testing.M) {
	switch os.Getenv(endEnv) {
	case "":
		os.Exit(m.Run())
	case "exit 3":
		os.Exit(3)
	case "signal":
		// SIGKILL cannot be caught, so nothing runs past it.
		if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
			panic(err)
		}
		select {}
	}
	os.Exit(0)
}

func TestStatus(t *testing.T) {
	ends := func(how string) func() error {
		return func() error {
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), endEnv+"="+how)
			return cmd.Run()
		}
	}
	lost := errors.New("no child")
	tests := []struct {
		name    string
		wait    func() error
		want    int
		wantErr error
	}{
		{name: "a clean exit", wait: ends("cleanly"), want: 0},
		{name: "its own status", wait: ends("exit 3"), want: 3},
		{name: "the signal that ended it", wait: ends("signal"), want: 128 + int(syscall.SIGKILL)},
		{name: "a process that could not be waited for", wait: func() error { return lost }, want: -1, wantErr: lost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := Status(tt.wait())

			// Assert
			if got != tt.want || !errors.Is(err, tt.wantErr) {
				t.Fatalf("Status = %d, %v; want %d, %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestEnded(t *testing.T) {
	lost := errors.New("no child")
	tests := []struct {
		name     string
		locked   bool
		exit     int
		err      error
		want     int
		wantSaid []string
	}{
		{name: "a unit keeps its status", exit: 3, want: 3},
		{name: "a unit that could not be waited for keeps its error", exit: -1, err: lost, want: -1, wantSaid: []string{"no child"}},
		{name: "a root that cannot be removed fails a unit that passed", locked: true, want: -1, wantSaid: []string{"remove the temp root", "m:a"}},
		{name: "both failures are said", locked: true, exit: -1, err: lost, want: -1, wantSaid: []string{"no child", "remove the temp root"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a directory whose entries cannot be unlinked.
			root := filepath.Join(t.TempDir(), "tu-1")
			held := filepath.Join(root, "held")
			if err := os.MkdirAll(filepath.Join(held, "inner"), 0o700); err != nil {
				t.Fatal(err)
			}
			if tt.locked {
				if err := os.Chmod(held, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(held, 0o700); err != nil {
						t.Error(err)
					}
				})
			}

			// Act
			got, err := Ended("m:a", root, tt.exit, tt.err)

			// Assert
			if got != tt.want || (err == nil) != (len(tt.wantSaid) == 0) {
				t.Fatalf("Ended = %d, %v; want %d, saying %q", got, err, tt.want, tt.wantSaid)
			}
			for _, said := range tt.wantSaid {
				if !strings.Contains(err.Error(), said) {
					t.Errorf("err = %v, want it to say %q", err, said)
				}
			}
			if _, statErr := os.Stat(root); os.IsNotExist(statErr) == tt.locked {
				t.Errorf("the root's own state is %v", statErr)
			}
		})
	}
}

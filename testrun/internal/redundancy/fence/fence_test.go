package fence

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy/proc"
)

// bound is three times the slowest shell here, measured at 1.1s under a load
// of 130 (2026-12-23).
const bound = 4 * time.Second

type quiet struct{}

func (quiet) Infof(string, ...any)  {}
func (quiet) Errorf(string, ...any) {}

func up(t *testing.T) *Fence {
	t.Helper()
	f, err := New(context.Background(), quiet{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	return f
}

// sh runs a script fenced, answering its output and exit.
func sh(t *testing.T, f *Fence, script string, writable ...string) (string, int) {
	t.Helper()
	res, err := f.Exec(proc.OSExec, writable...)(context.Background(), proc.Cmd{
		Dir: "/", Path: "/bin/sh", Args: []string{"-c", script}, Env: []string{"OWN=mine"}, Timeout: bound})
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(res.Text()), res.Exit
}

func TestAFencedProcessWritesOnlyInItsOwnPlaces(t *testing.T) {
	outside, shared := t.TempDir(), t.TempDir()
	kept, linked := filepath.Join(outside, "kept"), filepath.Join(shared, "linked")
	for _, p := range []string{kept, linked} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := up(t)
	cases := []struct {
		name, script string
		ok           bool
	}{
		{"its temporary directory", `touch "$TMPDIR/f"`, true},
		{"its home", `touch "$HOME/f"`, true},
		{"its short base", `touch "$ZETTEL_TEST_SHORT_BASE/f"`, true},
		{"a directory it was given", "touch " + shared + "/f", true},
		{"the null device", "echo x > /dev/null", true},
		{"a file elsewhere", "touch " + outside + "/f", false},
		{"linking a file it was given", "ln " + linked + ` "$TMPDIR/linked"`, true},
		{"linking a file elsewhere", "ln " + kept + ` "$TMPDIR/kept"`, false},
		{"removing a file elsewhere", "rm -f " + kept, false},
		{"the temporary directory everything shares", "touch /tmp/zettel-fence-test-escape", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			out, code := sh(t, f, tc.script, shared)

			// Assert
			if (code == 0) != tc.ok {
				t.Fatalf("exit %d, want success %t: %s", code, tc.ok, out)
			}
		})
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("a fenced process removed a file outside: %v", err)
	}
}

func TestAFencedProcessSignalsOnlyItsOwn(t *testing.T) {
	// Arrange
	other := exec.Command("/bin/cat")
	in, err := other.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	f := up(t)

	// Act
	out, code := sh(t, f, fmt.Sprintf(`cat </dev/zero >/dev/null & kill $! && echo own; kill %d && echo other; exit 0`, other.Process.Pid))

	// Assert
	if code != 0 || !strings.Contains(out, "own") || strings.Contains(out, "other\n") || strings.HasSuffix(out, "other") {
		t.Errorf("exit %d: %s", code, out)
	}
	in.Close()
	if err := other.Wait(); err != nil {
		t.Errorf("the process outside did not live to its own end: %v", err)
	}
}

func TestAFencedProcessReachesNoServiceOfTheHost(t *testing.T) {
	// Arrange
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	before := listen()
	f := up(t)
	between := listen()
	if err := f.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := listen()
	connect := func(a net.Addr) string {
		return fmt.Sprintf("/usr/bin/nc -z 127.0.0.1 %d", a.(*net.TCPAddr).Port)
	}
	cases := []struct {
		name, script string
		ok           bool
	}{
		{"a port opened since", connect(after.Addr()), true},
		{"a port something else listened on", connect(before.Addr()), false},
		{"a port opened before the last refresh", connect(between.Addr()), false},
		{"another host", "/usr/bin/nc -z -G 1 192.0.2.1 80", false},
		{"the service manager", "/bin/launchctl list", false},
		{"keeping the host awake", "/usr/bin/caffeinate /usr/bin/true", false},
		{"the Go toolchain", "go version", true},
		{"reading the process table", "/bin/ps -p 1", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			out, code := sh(t, f, tc.script)

			// Assert
			if (code == 0) != tc.ok {
				t.Fatalf("exit %d, want success %t: %s", code, tc.ok, out)
			}
		})
	}
}

func TestAFencedProcessSeesOnlyItsOwnEnvironment(t *testing.T) {
	// Arrange
	t.Setenv("ZETTEL_HOME", "/live")
	f := up(t)

	// Act
	out, code := sh(t, f, `echo "[$ZETTEL_HOME][$OWN]"; test "$HOME" != "`+os.Getenv("HOME")+`"`)

	// Assert
	if code != 0 || out != "[][mine]" {
		t.Fatalf("exit %d: %s", code, out)
	}
}

// stray leaves a process in a session of its own, which its group's end does
// not reach, and prints its pid.
const stray = `/usr/bin/perl -MPOSIX -e 'pipe(R, W); if (fork) { close W; <R>; exit } close R; setsid; $| = 1; print "$$\n"; open STDOUT, ">/dev/null"; open STDERR, ">/dev/null"; close W; sleep 600' "$TMPDIR/stray"`

// A PROCESS THAT CRASHED HAS WHAT IT LEFT RUNNING ENDED AT ONCE, not when
// the measurement ends hours later.
func TestAProcessThatCrashedLeavesNothingRunning(t *testing.T) {
	// Arrange
	f := up(t)

	// Act
	out, code := sh(t, f, stray+"; exit 2")

	// Assert
	var pid int
	if _, err := fmt.Sscan(out, &pid); err != nil || code != 2 {
		t.Fatalf("exit %d, no stray to end: %s", code, out)
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Errorf("the stray %d outlived the process: %v", pid, err)
	}
}

func TestAFencedProcessLeavesNothingBehind(t *testing.T) {
	// Arrange
	f, err := New(context.Background(), quiet{})
	if err != nil {
		t.Fatal(err)
	}

	// Act: a root it may not remove as it stands, and a process in a session
	// of its own, which its group's end does not reach.
	out, code := sh(t, f, `mkdir "$TMPDIR/d" && touch "$TMPDIR/d/f" && chmod 500 "$TMPDIR/d"; `+stray)
	left, _ := os.ReadDir(f.base)

	// Assert
	var pid int
	if _, err := fmt.Sscan(out, &pid); err != nil || code != 0 {
		t.Fatalf("exit %d, no stray to end: %s", code, out)
	}
	if len(left) != 0 {
		t.Errorf("the process's root is left: %v", left)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Errorf("the stray %d outlived the fence: %v", pid, err)
	}
	if _, err := os.Stat(f.base); !os.IsNotExist(err) {
		t.Errorf("%s is left: %v", f.base, err)
	}
}

func TestListening(t *testing.T) {
	// Arrange
	const netstat = `Active Internet connections (including servers)
Proto Recv-Q Send-Q  Local Address          Foreign Address        (state)
tcp4       0      0  127.0.0.1.61022        127.0.0.1.50111        ESTABLISHED
tcp46      0      0  *.8428                 *.*                    LISTEN
tcp4       0      0  127.0.0.1.443          *.*                    LISTEN
tcp6       0      0  ::1.443                *.*                    LISTEN
`
	// Act
	got := listening(netstat)

	// Assert
	if want := []int{443, 8428}; !reflect.DeepEqual(got, want) {
		t.Fatalf("listening = %v, want %v", got, want)
	}
}

// NO APPLICATION AND NO PROGRAM THE USER INSTALLED STARTS, but a toolchain's
// own: read off the profile, since starting one is what must not happen.
func TestTheProfileRefusesInstalledProgramsButTheToolchains(t *testing.T) {
	// Arrange
	f := &Fence{tools: []string{"/opt/homebrew/Cellar/go/1"}}

	// Act
	p, err := f.profile([]string{t.TempDir()})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	allowed := strings.Index(p, `(allow process-exec (subpath "/opt/homebrew/Cellar/go/1"))`)
	for _, dir := range refusedTrees {
		if at := strings.Index(p, `(deny process-exec (subpath "`+dir+`"))`); at < 0 || at > allowed {
			t.Errorf("%s: refused at %d, the toolchain allowed at %d\n%s", dir, at, allowed, p)
		}
	}
}

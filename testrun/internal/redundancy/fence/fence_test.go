package fence

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/unitproc"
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
	// Beside the fence's own root: a file is linked within one volume alone.
	shared, err := os.MkdirTemp("/tmp", "zf-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(shared) })
	outside := t.TempDir()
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

// A FAULTED PID MAY COME OUT AS -1, every process there is. The signal is one
// nothing dies of, should it get out.
func TestAFencedProcessSignalsOnlyItsOwn(t *testing.T) {
	// Arrange: a process outside, saying what it gets.
	const listener = `$| = 1; $SIG{URG} = sub { print "got\n" }; print "up\n"; while (sysread STDIN, my $b, 1) { print "still\n" }`
	other := exec.Command("/usr/bin/perl", "-e", listener)
	in, err := other.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := other.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	said := bufio.NewReader(out)
	if up, err := said.ReadString('\n'); up != "up\n" {
		t.Fatalf("the process outside said %q: %v", up, err)
	}
	f := up(t)

	// Act
	got, code := sh(t, f, fmt.Sprintf(`cat </dev/zero >/dev/null & kill $! && echo own; kill -URG %d && echo other; perl -e 'kill "URG", -1'; exit 0`, other.Process.Pid))

	// Assert
	if code != 0 || !strings.Contains(got, "own") || regexp.MustCompile(`(?m)^other$`).MatchString(got) {
		t.Errorf("exit %d: %s", code, got)
	}
	// It would have printed the signal before answering what came after.
	if _, err := in.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if line, err := said.ReadString('\n'); line != "still\n" {
		t.Errorf("the process outside said %q: %v", line, err)
	}
	in.Close()
	if err := other.Wait(); err != nil {
		t.Errorf("the process outside did not live to its own end: %v", err)
	}
}

func TestAFencedProcessReachesNoServiceOfTheHost(t *testing.T) {
	// Arrange
	listen := func(network, address string) net.Listener {
		l, err := net.Listen(network, address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	local := func() net.Listener { return listen("tcp", "127.0.0.1:0") }
	udp, err := net.ListenPacket("udp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { udp.Close() })
	dir, err := os.MkdirTemp("/tmp", "zf-") // a socket's path is short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := listen("unix", filepath.Join(dir, "s"))
	before := local()
	f := up(t)
	between := local()
	if err := f.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := local()
	perl := func(open string) string { return "/usr/bin/perl -MSocket -e '" + open + " or die $!'" }
	connect := func(a net.Addr) string {
		return perl(fmt.Sprintf("socket(S, PF_INET, SOCK_STREAM, 0) && connect(S, sockaddr_in(%d, INADDR_LOOPBACK))", a.(*net.TCPAddr).Port))
	}
	const refused = "not permitted"
	cases := []struct {
		name, script string
		// refused is the kernel's word for it, "" where it goes through.
		refused string
	}{
		{"a port opened since", connect(after.Addr()), ""},
		{"a port something else listened on", connect(before.Addr()), refused},
		{"a port opened before the last refresh", connect(between.Addr()), refused},
		{"a UDP port something else listened on", perl(fmt.Sprintf(`socket(S, PF_INET, SOCK_DGRAM, 0) && send(S, "x", 0, sockaddr_in(%d, INADDR_LOOPBACK))`, udp.LocalAddr().(*net.UDPAddr).Port)), refused},
		{"another host", perl(`socket(S, PF_INET, SOCK_STREAM, 0) && connect(S, sockaddr_in(80, inet_aton("192.0.2.1")))`), refused},
		{"a unix socket elsewhere", perl(`socket(S, PF_UNIX, SOCK_STREAM, 0) && connect(S, sockaddr_un("` + socket.Addr().String() + `"))`), refused},
		{"a unix socket of its own", perl(`chdir $ENV{ZETTEL_TEST_SHORT_BASE}; socket(L, PF_UNIX, SOCK_STREAM, 0) && bind(L, sockaddr_un("own")) && listen(L, 1) && socket(S, PF_UNIX, SOCK_STREAM, 0) && connect(S, sockaddr_un("own"))`), ""},
		{"the service manager", "/bin/launchctl list", refused},
		{"keeping the host awake", "/usr/bin/caffeinate /usr/bin/true", refused},
		{"the Go toolchain", "go version", ""},
		{"Apple's own compiler", "/usr/bin/clang --version", ""},
		{"reading the process table", "/bin/ps -p 1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			out, code := sh(t, f, tc.script)

			// Assert
			if (code == 0) != (tc.refused == "") || strings.Contains(out, refused) != (tc.refused != "") {
				t.Fatalf("exit %d, want it to say %q: %s", code, tc.refused, out)
			}
		})
	}
}

// A TERMINAL OF THE USER'S IS WRITTEN TO BY NO FENCED PROCESS, though one it
// opens itself is.
func TestAFencedProcessWritesToNoTerminalButItsOwn(t *testing.T) {
	// Arrange: a terminal opened out here stands for the user's.
	theirs := exec.Command("/usr/bin/perl", "-MIO::Pty", "-e", `$| = 1; my $p = IO::Pty->new; print $p->ttyname, "\n"; <STDIN>`)
	in, err := theirs.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	said, err := theirs.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := theirs.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		if err := theirs.Wait(); err != nil {
			t.Error(err)
		}
	})
	name, err := bufio.NewReader(said).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	const script = `$| = 1; my $p = IO::Pty->new; open(X, ">", $p->ttyname) or die "its own: $!"; print "own\n"; open(X, ">", $ARGV[0]) or die $!`
	f := up(t)

	// Act
	out, code := sh(t, f, "/usr/bin/perl -MIO::Pty -e '"+script+"' "+strings.TrimSpace(name))

	// Assert
	if code == 0 || !strings.Contains(out, "own") || !strings.Contains(out, "not permitted") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestAFencedProcessSeesOnlyItsOwnEnvironment(t *testing.T) {
	// Arrange
	t.Setenv("ZETTEL_HOME", "/live")
	f := up(t)

	// Act
	out, code := sh(t, f, `echo "[$ZETTEL_HOME][$OWN][$BASH_COMPAT]"; test "$HOME" != "`+os.Getenv("HOME")+`"`)

	// Assert
	if code != 0 || out != "[][mine]["+unitproc.BashCompatLevel+"]" {
		t.Fatalf("exit %d: %s", code, out)
	}
}

// stray leaves a process in a session of its own, which its group's end does
// not reach, and prints its pid.
const stray = `/usr/bin/perl -MPOSIX -e 'pipe(R, W); if (fork) { close W; <R>; exit } close R; setsid; $| = 1; print "$$\n"; open STDOUT, ">/dev/null"; open STDERR, ">/dev/null"; close W; sleep 600' "$TMPDIR/stray"`

// checkEnded fails the test unless the process a script printed the pid of
// has ended: gone, or a zombie nobody has collected yet.
func checkEnded(t *testing.T, printed string) {
	t.Helper()
	var pid int
	if _, err := fmt.Sscan(printed, &pid); err != nil {
		t.Fatalf("no stray to end: %s", printed)
	}
	state, err := exec.Command("/bin/ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	var gone *exec.ExitError
	if err != nil && !errors.As(err, &gone) {
		t.Fatal(err)
	}
	if s := strings.TrimSpace(string(state)); s != "" && !strings.HasPrefix(s, "Z") {
		t.Errorf("the stray %d is still running, in state %s", pid, s)
	}
}

// WHAT A PROCESS LEFT RUNNING ENDS LONG BEFORE THE MEASUREMENT, which goes on
// for hours: at once when it crashed, else at the next refresh.
func TestAProcessLeavesNothingRunning(t *testing.T) {
	cases := []struct {
		name, exit string
		code       int
		refresh    bool
	}{
		{"one that crashed", "; exit 2", 2, false},
		{"one that ended well", "", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := up(t)

			// Act
			out, code := sh(t, f, stray+tc.exit)
			if tc.refresh {
				if err := f.Refresh(context.Background()); err != nil {
					t.Fatal(err)
				}
			}

			// Assert
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s", code, tc.code, out)
			}
			checkEnded(t, out)
		})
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
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if len(left) != 0 {
		t.Errorf("the process's root is left: %v", left)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	checkEnded(t, out)
	if _, err := os.Stat(f.base); !os.IsNotExist(err) {
		t.Errorf("%s is left: %v", f.base, err)
	}
}

func TestToolchain(t *testing.T) {
	refused := refusedUnder("/Users/someone")
	cases := []struct{ name, path, want string }{
		{"in a directory of its own", "/opt/homebrew/Cellar/go/1.24/bin/go", within("/opt/homebrew/Cellar/go/1.24")},
		{"loose in a refused tree", "/usr/local/bin/node", exactly("/usr/local/bin/node")},
		{"in a directory above one", "/Users/someone/bin/node", exactly("/Users/someone/bin/node")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act and assert
			if got := toolchain(tc.path, refused); got != tc.want {
				t.Fatalf("may start %s, want %s", got, tc.want)
			}
		})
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
udp4       0      0  192.168.1.2.65495      192.0.2.1.443                     
udp4       0      0  *.5353                 *.*                               
`
	// Act
	got := listening(netstat)

	// Assert
	if want := []int{443, 5353, 8428}; !reflect.DeepEqual(got, want) {
		t.Fatalf("listening = %v, want %v", got, want)
	}
}

// NO APPLICATION AND NO PROGRAM THE USER INSTALLED STARTS, but a toolchain's
// own, Apple's and Emacs's, and nothing asks the pasteboard or the window server: read
// off the profile, since doing one is what must not happen.
func TestTheProfileRefusesWhatActsForTheUser(t *testing.T) {
	// Arrange
	const app = "/Applications/An Emacs.app/Contents/MacOS"
	trees := refusedUnder("/Users/someone")
	f := &Fence{refused: trees, tools: slices.Concat(emacsPrograms(app+"/emacs"), developerTools("/Applications/Xcode.app/D"), []string{within("/opt/homebrew/Cellar/go/1")})}

	// Act
	p, err := f.profile([]string{t.TempDir()})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"com.apple.pasteboard", "com.apple.pboard", "com.apple.windowserver"} {
		if !strings.Contains(p, `(global-name-prefix "`+name+`")`) {
			t.Errorf("%s may be asked for\n%s", name, p)
		}
	}
	// The last rule to match a program decides it.
	refused := 0
	for _, dir := range trees {
		at := strings.Index(p, `(deny process-exec (subpath "`+dir+`"))`)
		if at < 0 {
			t.Errorf("%s is not refused\n%s", dir, p)
		}
		refused = max(refused, at)
	}
	var allowed []string
	for _, line := range strings.Split(p[refused:], "\n") {
		if rule, ok := strings.CutPrefix(line, "(allow process-exec "); ok && !strings.Contains(rule, "no-sandbox") {
			allowed = append(allowed, strings.TrimSuffix(rule, ")"))
		}
	}
	want := []string{exactly(app + "/Emacs"), exactly(app + "/emacs"), within(app + "/libexec"),
		within("/Applications/Xcode.app/D/usr"), within("/Applications/Xcode.app/D/Toolchains"), within("/Applications/Xcode.app/D/Library/Frameworks"),
		within("/opt/homebrew/Cellar/go/1")}
	if !reflect.DeepEqual(allowed, want) {
		t.Errorf("of what the user installed, %q may start, want %q", allowed, want)
	}
}

func TestAskSaysWhatTheProgramAnsweredOrWhyItDidNot(t *testing.T) {
	was := askLimit
	t.Cleanup(func() { askLimit = was })
	cases := []struct {
		name, script, want, wantErr string
		bound                       time.Duration
		exited                      bool
	}{
		{name: "an answer", script: "echo here", want: "here\n", bound: was.Bound},
		{name: "a refusal carries its status and its words", script: "echo none >&2; exit 2", wantErr: "exit status 2: none", bound: was.Bound, exited: true},
		{name: "no answer within the bound", script: "exec sleep 300", wantErr: "did not answer within 50ms", bound: 50 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			askLimit.Bound = tc.bound

			// Act
			got, err := ask(context.Background(), "/bin/sh", "-c", tc.script)

			// Assert
			var exit *exec.ExitError
			if got != tc.want || (err == nil) != (tc.wantErr == "") || errors.As(err, &exit) != tc.exited {
				t.Fatalf("ask = %q, %v", got, err)
			}
			if err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ask failed with %v, want %q", err, tc.wantErr)
			}
		})
	}
}

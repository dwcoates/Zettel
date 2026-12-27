// Package fence runs the processes a fault is injected into, so that no fault
// can reach past its own run.
//
// A FAULTED TEST DOES WHAT ITS AUTHOR NEVER WROTE. Blank the path a test
// removes, zero the pid it signals, or drop the flag that made a launchctl
// call a fake one, and the process acts on the host with the rights of
// whoever started the measurement. So every one of them runs under seatbelt
// (sandbox-exec(1)) and, for the whole of its life and of everything it
// starts:
//
//   - writes only beneath a root of its own, made for it and removed after,
//     and what the caller hands it (the kernel refuses it a hard link to
//     anything it may not write), and one cache of Apple's (xcrunCache);
//   - signals only processes of its own sandbox, even when it signals all;
//   - connects to nothing but localhost, there to none of the ports something
//     else had open at the Refresh before it started, and to no unix socket
//     outside its root but the resolver's, which looks names up elsewhere;
//   - starts no application, no program the user installed but a toolchain's,
//     and none of the listed ones that act through a system service, which a
//     file or signal rule does not see (refusedPrograms);
//   - sees none of the measurement's environment but what env names, with
//     HOME and TMPDIR inside its root.
//
// The kernel holds every one of these, so none depends on what the faulted
// code does. It does not hold what does no lasting harm: listening on a port,
// a lock on a file it may read, another process's priority.
//
// A test that needs more fails with no fault active too, which its
// measurement reports, but for one kind: a test asserting that a program or a
// connection fails passes because the fence refused it.
package fence

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zettel/logging/clock"
	"zettel/testrun/internal/command"
	"zettel/testrun/internal/ramdisk"
	"zettel/testrun/internal/redundancy/proc"
	"zettel/testrun/internal/unitproc"
	"zettel/testrun/reap"
)

const (
	sandboxExec = "/usr/bin/sandbox-exec"
	envProgram  = "/usr/bin/env"
)

// refusedPrograms act on the host through a system service: the service does
// the work outside the sandbox.
var refusedPrograms = []string{
	"/bin/launchctl",
	"/usr/bin/afplay",
	"/usr/bin/at",
	"/usr/bin/caffeinate",
	"/usr/bin/crontab",
	"/usr/bin/defaults",
	"/usr/bin/hdiutil",
	"/usr/bin/open",
	"/usr/bin/osascript",
	"/usr/bin/pbcopy",
	"/usr/bin/pmset",
	"/usr/bin/say",
	"/usr/bin/security",
	"/usr/bin/shortcuts",
	"/usr/bin/tccutil",
	"/usr/bin/tmutil",
	"/usr/sbin/diskutil",
	"/usr/sbin/networksetup",
	"/usr/sbin/scutil",
	"/usr/sbin/systemsetup",
	"/System/Library/Frameworks/CoreServices.framework/Versions/A/Frameworks/LaunchServices.framework/Versions/A/Support/lsregister",
}

// refusedTrees hold programs that do the same and that nobody listed: the
// applications, and what the user installed but for a toolchain's own.
// refusedAtHome are those beneath the user's home.
var (
	refusedTrees  = []string{"/Applications", "/System/Applications", "/opt/homebrew", "/usr/local"}
	refusedAtHome = []string{"Applications", ".local", ".cargo/bin", "go/bin"}
)

// toolchains are the installed programs a test may start all the same, by
// name: what they do is held by the rest of the fence.
var toolchains = []string{"go", "node", "npx"}

// services are the system services no process inside may ask for: what each
// does, it does outside. The pasteboard is the user's, and through the window
// server a program puts windows on their screen.
const services = `(deny mach-lookup (global-name-prefix "com.apple.pasteboard") (global-name-prefix "com.apple.pboard")
  (global-name-prefix "com.apple.windowserver"))
`

// devices are what a process may write beneath /dev: where output is thrown
// away, its own descriptors, and a terminal it opened for itself, which the
// kernel tells from the user's by the extension it gives the opener. /dev/tty
// is the one the measurement was started from.
const devices = `(allow file-write* (literal "/dev/null") (literal "/dev/zero") (literal "/dev/ptmx") (literal "/dev/dtracehelper")
  (literal "/dev/stdout") (literal "/dev/stderr") (subpath "/dev/fd") (require-all (regex #"^/dev/ttys[0-9]+$") (extension "com.apple.sandbox.pty")))
(deny file-read* file-ioctl (literal "/dev/tty"))
`

// xcrunCache is where /usr/bin's clang and its like remember what they found
// in the Xcode. They take the place from the system, never from TMPDIR, and
// say so on every run that may not write it.
const xcrunCache = `(allow file-write* (regex #"^/private/var/folders/.*/T/xcrun_db[^/]*$"))
`

// unsandboxedPrograms are setuid, which the kernel refuses to start inside a
// sandbox, and only read.
var unsandboxedPrograms = []string{"/bin/ps"}

// askLimit bounds each question New and Refresh ask of the host (xcode-select,
// netstat): 89ms at worst over 850 runs of each at the tests' priority on a
// host at load 12 (2026-12-25), and about 7x that beside a full test run, as
// reuse's limits have it.
var askLimit = command.Limit{Expected: 600 * time.Millisecond, Bound: 1500 * time.Millisecond}

// ask answers what one of the host's programs prints, held to askLimit.
func ask(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := clock.System{}.WithTimeout(ctx, askLimit.Bound)
	defer cancel()
	out, err := command.Bounded(ctx, name, args...).Output()
	var printed []byte
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		printed = exit.Stderr
	}
	return string(out), command.Outcome(ctx, askLimit.Bound, command.Line(name, args), "", printed, err)
}

// Fence holds the roots of the processes one measurement runs.
type Fence struct {
	base string
	// tools are the programs of the toolchains on this host, as the profile
	// names them: a (literal ...) or a (subpath ...) each.
	tools []string
	// refused are the trees no program starts from but a tool.
	refused []string
	mu      sync.Mutex // guards ports
	ports   []int
	table   reap.Table
	log     reap.Logger
	next    atomic.Int64
}

// New puts a fence up. The caller Closes it.
func New(ctx context.Context, log reap.Logger) (*Fence, error) {
	if runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("fence: faults run only under macOS's seatbelt, and this is %s", runtime.GOOS)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("fence: %w", err)
	}
	f := &Fence{table: reap.OSTable{}, log: log, refused: refusedUnder(home)}
	for _, name := range toolchains {
		path, err := located(name)
		if err != nil {
			return nil, err
		}
		if path != "" {
			f.tools = append(f.tools, toolchain(path, f.refused))
		}
	}
	emacs, err := located("emacs")
	if err != nil {
		return nil, err
	}
	if emacs != "" {
		f.tools = append(f.tools, emacsPrograms(emacs)...)
	}
	// The Xcode in use: /usr/bin's clang, make and python3 only start the ones
	// in it. It exits non-zero where there is none.
	var none *exec.ExitError
	switch dir, err := ask(ctx, "/usr/bin/xcode-select", "-p"); {
	case err == nil:
		f.tools = append(f.tools, developerTools(strings.TrimSpace(dir))...)
	case !errors.As(err, &none):
		return nil, fmt.Errorf("fence: find Xcode: %w", err)
	}
	if err := f.Refresh(ctx); err != nil {
		return nil, err
	}
	// Beneath /tmp: a unix socket's path is at most 104 bytes.
	base, err := os.MkdirTemp("/tmp", "zettel-fence-")
	if err != nil {
		return nil, fmt.Errorf("fence: %w", err)
	}
	f.base = base
	return f, nil
}

// emacsPrograms are what an Emacs suite starts, of the application holding the
// program at path: that program, however a lookup spelled it, and its helpers.
// The rest of the application stays refused.
func emacsPrograms(path string) []string {
	dir := filepath.Dir(path)
	return []string{exactly(filepath.Join(dir, "Emacs")), exactly(filepath.Join(dir, "emacs")), within(filepath.Join(dir, "libexec"))}
}

func within(dir string) string   { return `(subpath "` + dir + `")` }
func exactly(path string) string { return `(literal "` + path + `")` }

// developerTools are the command line programs of the Xcode at dir. Its
// applications stay refused.
func developerTools(dir string) []string {
	return []string{within(filepath.Join(dir, "usr")), within(filepath.Join(dir, "Toolchains")), within(filepath.Join(dir, "Library", "Frameworks"))}
}

// refusedUnder are the refused trees of the user whose home it is.
func refusedUnder(home string) []string {
	out := slices.Clone(refusedTrees)
	for _, d := range refusedAtHome {
		out = append(out, filepath.Join(home, d))
	}
	return out
}

// toolchain is what may start of the toolchain whose program is at path: the
// directory it is installed in, with all it starts, or the program alone
// where that directory holds a whole refused tree, as /usr/local does for a
// /usr/local/bin/node.
func toolchain(path string, refused []string) string {
	dir := filepath.Dir(filepath.Dir(path))
	for _, tree := range refused {
		if rel, err := filepath.Rel(dir, tree); err == nil && !strings.HasPrefix(rel, "..") {
			return exactly(path)
		}
	}
	return within(dir)
}

// located is where a program on PATH really is, "" for one this host does not
// have.
func located(name string) (string, error) {
	path, err := exec.LookPath(name)
	if errors.Is(err, exec.ErrNotFound) {
		return "", nil
	}
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil {
		return "", fmt.Errorf("fence: find %s: %w", name, err)
	}
	return path, nil
}

// Refresh ends whatever the fenced processes so far left running, and lists
// again the ports no later one may reach. The caller runs it only while none
// runs: it would end them, and list theirs.
func (f *Fence) Refresh(ctx context.Context) error {
	if f.base != "" {
		if err := f.reap(f.base); err != nil {
			return err
		}
	}
	var listed strings.Builder
	for _, protocol := range []string{"tcp", "udp"} {
		out, err := ask(ctx, "/usr/sbin/netstat", "-an", "-p", protocol)
		if err != nil {
			return fmt.Errorf("fence: list the open %s ports: %w", protocol, err)
		}
		listed.WriteString(out)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ports = listening(listed.String())
	return nil
}

// Close ends whatever the fenced processes left running and removes their
// roots.
func (f *Fence) Close() error { return errors.Join(f.reap(f.base), Remove(f.base)) }

// reap ends every process whose command line or environment names dir. Each
// is given both, so what escapes is only one that left its group, started
// with a cleared environment and names nothing of its own.
func (f *Fence) reap(dir string) error {
	if _, err := reap.Under(f.table, dir, f.log); err != nil {
		return fmt.Errorf("fence: end what ran beneath %s: %w", dir, err)
	}
	return nil
}

// Wrap is c run inside the fence: the command to start instead of it, and
// what removes its root once it has ended. ran is how: a process that crashed,
// hung or left something holding its output has what it started ended first,
// and so has one whose root will not go. What else it left ends at the next
// Refresh. It may write beneath writable too, which the caller reads after.
func (f *Fence) Wrap(c proc.Cmd, writable ...string) (fenced proc.Cmd, done func(ran proc.Result) error, err error) {
	root := filepath.Join(f.base, strconv.FormatInt(f.next.Add(1), 36))
	for _, d := range []string{"home", "tmp", "s"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			return c, nil, fmt.Errorf("fence: %w", err)
		}
	}
	profile, err := f.profile(append([]string{root}, writable...))
	if err != nil {
		return c, nil, errors.Join(err, Remove(root))
	}
	args := append([]string{"-p", profile, envProgram, "-i"}, f.env(os.Getenv, root, c.Env)...)
	c.Path, c.Args, c.Env = sandboxExec, append(append(args, c.Path), c.Args...), nil
	return c, func(ran proc.Result) error {
		if !ran.TimedOut && !ran.Strays && (ran.Exit == 0 || ran.Exit == testsFailed) && Remove(root) == nil {
			return nil
		}
		return errors.Join(f.reap(root), Remove(root))
	}, nil
}

// testsFailed is the exit of a test process that ran to its end, its tests'
// own cleanups with it.
const testsFailed = 1

// Exec runs each process of inner inside the fence (Wrap).
func (f *Fence) Exec(inner proc.Exec, writable ...string) proc.Exec {
	return func(ctx context.Context, c proc.Cmd) (res proc.Result, err error) {
		c, done, err := f.Wrap(c, writable...)
		if err != nil {
			return res, err
		}
		res, err = inner(ctx, c)
		return res, errors.Join(err, done(res))
	}
}

// env is a fenced process's whole environment: who the user is, the Go
// toolchain kept offline, how a bash writes a here-document (unitproc's rule
// for every unit), the process's own places, then the command's own.
func (f *Fence) env(getenv func(string) string, root string, own []string) []string {
	var env []string
	for _, name := range []string{"PATH", "USER", "LOGNAME", "SHELL"} {
		env = append(env, name+"="+getenv(name))
	}
	modules := getenv("GOMODCACHE")
	if modules == "" {
		modules = filepath.Join(getenv("HOME"), "go", "pkg", "mod")
	}
	env = append(env,
		"GOMODCACHE="+modules, "GOPROXY=off", "GOENV=off", "GOTOOLCHAIN=local",
		unitproc.BashCompat,
		"GOCACHE="+filepath.Join(root, "gocache"),
		"HOME="+filepath.Join(root, "home"),
		"TMPDIR="+filepath.Join(root, "tmp"),
		ramdisk.EnvShortBase+"="+filepath.Join(root, "s"))
	return append(env, own...)
}

// profile is the seatbelt profile letting a process write beneath roots.
// Rules are matched last-wins.
func (f *Fence) profile(roots []string) (string, error) {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n(deny file-write*)\n(deny signal)\n(deny network-outbound)\n")
	b.WriteString(services + devices + xcrunCache + "(allow signal (target same-sandbox))\n")
	// The resolver's socket; what a name resolves to is still refused.
	b.WriteString("(allow network-outbound (remote ip \"localhost:*\") (literal \"/private/var/run/mDNSResponder\"))\n")
	f.mu.Lock()
	ports := f.ports
	f.mu.Unlock()
	for _, p := range ports {
		fmt.Fprintf(&b, "(deny network-outbound (remote ip \"localhost:%d\"))\n", p)
	}
	for _, r := range roots {
		// The kernel matches the path with its symlinks resolved.
		real, err := filepath.EvalSymlinks(r)
		if err != nil {
			return "", fmt.Errorf("fence: %w", err)
		}
		if strings.ContainsAny(real, `"\`) {
			return "", fmt.Errorf("fence: the profile cannot spell %q", real)
		}
		fmt.Fprintf(&b, "(allow file-write* network-outbound (subpath \"%s\"))\n", real)
	}
	for _, d := range f.refused {
		fmt.Fprintf(&b, "(deny process-exec (subpath \"%s\"))\n", d)
	}
	for _, t := range f.tools {
		fmt.Fprintf(&b, "(allow process-exec %s)\n", t)
	}
	for _, p := range refusedPrograms {
		fmt.Fprintf(&b, "(deny process-exec (literal \"%s\"))\n", p)
	}
	for _, p := range unsandboxedPrograms {
		fmt.Fprintf(&b, "(allow process-exec (literal \"%s\") (with no-sandbox))\n", p)
	}
	return b.String(), nil
}

// listenLine is a TCP port listened on, or a UDP one that hears from anyone.
var listenLine = regexp.MustCompile(`(?m)^(?:tcp|udp)\S*\s+\d+\s+\d+\s+\S+\.(\d+)\s+(?:\S+\s+LISTEN|\*\.\*\s*$)`)

// listening reads the ports netstat -an lists as open to be reached.
func listening(netstat string) []int {
	seen := map[int]bool{}
	var out []int
	for _, m := range listenLine.FindAllStringSubmatch(netstat, -1) {
		p, err := strconv.Atoi(m[1])
		if err != nil {
			panic("fence: a port of digits alone does not read: " + m[1])
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Ints(out)
	return out
}

// Remove is os.RemoveAll of a tree a faulted process may have left without
// write permission on its directories.
func Remove(root string) error {
	if err := os.RemoveAll(root); err == nil {
		return nil
	}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if d != nil && d.IsDir() {
			return os.Chmod(p, 0o700)
		}
		return err
	})
	if err := errors.Join(err, os.RemoveAll(root)); err != nil {
		return fmt.Errorf("fence: remove %s: %w", root, err)
	}
	return nil
}

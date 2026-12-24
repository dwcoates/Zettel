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
//   - writes only beneath a root of its own, made for it and removed after
//     (the kernel refuses it a hard link to anything it may not write);
//   - signals only processes of its own sandbox;
//   - reaches no network but localhost, there none of the ports something
//     else was listening on at the last Refresh, and no unix socket outside
//     its root;
//   - starts none of the programs that act through a system service, which a
//     file or signal rule does not see (refusedPrograms);
//   - sees none of the measurement's environment but what Env names, with
//     HOME and TMPDIR inside its root.
//
// The kernel holds every one of these, so none depends on what the faulted
// code does. A test that needs more fails with no fault active too, which its
// measurement reports.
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"zettel/testrun/internal/ramdisk"
	"zettel/testrun/internal/redundancy/proc"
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
}

// refusedTrees hold programs that do the same and that nobody listed: every
// application, and what the user installed but for a toolchain's own.
var refusedTrees = []string{"/Applications", "/System/Applications", "/opt/homebrew", "/usr/local"}

// toolchains are the installed programs a test may start all the same, by
// name: what they do is held by the rest of the fence.
var toolchains = []string{"go", "node", "npx"}

// devices are what a process may write beneath /dev: where output is thrown
// away, its own descriptors and a terminal it opens for itself.
const devices = `(allow file-write* (literal "/dev/null") (literal "/dev/zero") (literal "/dev/ptmx") (literal "/dev/tty") (literal "/dev/dtracehelper")
  (literal "/dev/stdout") (literal "/dev/stderr") (subpath "/dev/fd") (regex #"^/dev/ttys[0-9]+$"))
`

// unsandboxedPrograms are setuid, which the kernel refuses to start inside a
// sandbox, and only read.
var unsandboxedPrograms = []string{"/bin/ps"}

// Fence holds the roots of the processes one measurement runs.
type Fence struct {
	base string
	// tools are the directories of the toolchains, on this host.
	tools []string
	mu    sync.Mutex // guards ports
	ports []int
	table reap.Table
	log   reap.Logger
	next  atomic.Int64
}

// New puts a fence up. The caller Closes it.
func New(ctx context.Context, log reap.Logger) (*Fence, error) {
	if runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("fence: faults run only under macOS's seatbelt, and this is %s", runtime.GOOS)
	}
	f := &Fence{table: reap.OSTable{}, log: log}
	for _, name := range toolchains {
		dir, err := toolchain(name)
		if err != nil {
			return nil, err
		}
		if dir != "" {
			f.tools = append(f.tools, dir)
		}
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

// toolchain is the directory a program on PATH really lives in, "" for one
// this host does not have.
func toolchain(name string) (string, error) {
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
	return filepath.Dir(filepath.Dir(path)), nil
}

// Refresh lists again the ports no fenced process may reach. The caller runs
// it only while none runs, or it lists theirs.
func (f *Fence) Refresh(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "/usr/sbin/netstat", "-an", "-p", "tcp").Output()
	if err != nil {
		return fmt.Errorf("fence: list the listening ports: %w", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ports = listening(string(out))
	return nil
}

// Close ends whatever the fenced processes left running and removes their
// roots.
func (f *Fence) Close() error { return errors.Join(f.reap(f.base), remove(f.base)) }

func (f *Fence) reap(dir string) error {
	if _, err := reap.Under(f.table, dir, f.log); err != nil {
		return fmt.Errorf("fence: end what ran beneath %s: %w", dir, err)
	}
	return nil
}

// Wrap is c run inside the fence: the command to start instead of it, and
// what removes its root once it has ended. ran is how: a process that crashed,
// hung or left strays has what it started ended first, and so has one whose
// root will not go. It may write beneath writable too, which the caller reads
// after.
func (f *Fence) Wrap(c proc.Cmd, writable ...string) (fenced proc.Cmd, done func(ran proc.Result) error, err error) {
	root := filepath.Join(f.base, strconv.FormatInt(f.next.Add(1), 36))
	for _, d := range []string{"home", "tmp", "s"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			return c, nil, fmt.Errorf("fence: %w", err)
		}
	}
	profile, err := f.profile(append([]string{root}, writable...))
	if err != nil {
		return c, nil, errors.Join(err, remove(root))
	}
	args := append([]string{"-p", profile, envProgram, "-i"}, f.env(os.Getenv, root, c.Env)...)
	c.Path, c.Args, c.Env = sandboxExec, append(append(args, c.Path), c.Args...), nil
	return c, func(ran proc.Result) error {
		if !ran.TimedOut && !ran.Strays && (ran.Exit == 0 || ran.Exit == testsFailed) && remove(root) == nil {
			return nil
		}
		return errors.Join(f.reap(root), remove(root))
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
// toolchain kept offline, the process's own places, then the command's own.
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
	b.WriteString("(deny mach-lookup (global-name-prefix \"com.apple.pasteboard\") (global-name-prefix \"com.apple.pboard\"))\n")
	b.WriteString(devices + "(allow signal (target same-sandbox))\n")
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
	for _, d := range refusedTrees {
		fmt.Fprintf(&b, "(deny process-exec (subpath \"%s\"))\n", d)
	}
	for _, d := range f.tools {
		fmt.Fprintf(&b, "(allow process-exec (subpath \"%s\"))\n", d)
	}
	for _, p := range refusedPrograms {
		fmt.Fprintf(&b, "(deny process-exec (literal \"%s\"))\n", p)
	}
	for _, p := range unsandboxedPrograms {
		fmt.Fprintf(&b, "(allow process-exec (literal \"%s\") (with no-sandbox))\n", p)
	}
	return b.String(), nil
}

var listenLine = regexp.MustCompile(`(?m)^tcp\S*\s+\d+\s+\d+\s+\S+\.(\d+)\s+\S+\s+LISTEN`)

// listening reads the ports netstat -an lists as listened on.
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

// remove is os.RemoveAll of a tree a faulted process may have left without
// write permission on its directories.
func remove(root string) error {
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

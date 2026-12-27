// Package handovercheck is the merge queue's HANDOVER GATE: it proves the
// build a landing deploys over (the target tip, the incumbent once the
// landing deploys) can still read and write the state file after the
// landing's build (the branch, its successor) joins it, and that the branch
// can read what the tip kept writing.
//
// Every deploy is a handover: the successor applies its additive wsm steps
// while the incumbent still serves (wsm.MigrationKind). No test can prove the
// two builds agree, since a test runs one build's reader on both sides; on
// 2026-12-05 an additive step the previous build could not read was landed,
// and every workspace read of the serving daemon failed until a forced
// bounce. So the gate builds both builds' state probe
// (cmd/zettel-wsm-probe) and runs, against one fresh file:
//
//  1. the tip's incumbent: create the file and seed the tip's corpus, then
//     wait;
//  2. the branch's join: the additive steps from the tip's layout;
//  3. the tip's incumbent again: every read, every write a handover makes,
//     every read again, on the handle it opened before the join;
//  4. the branch's successor: every read of what the tip wrote.
//
// Each build, the tip's probe lookup and its archive find the daemon module
// where THAT TREE's .zettel/layout.json puts it, so a landing may move it.
//
// Any error fails the check, naming the step. A chain with a breaking step is
// EXEMPT: the deploy restarts across it rather than handing over. A tip that
// carries no probe yet is SKIPPED: there is nothing of it to run.
package handovercheck

import (
	"zettel/logging/childgroup"
	"zettel/logging/clock"
	"zettel/shared/childproc"
	"zettel/shared/layout"
	"zettel/shared/procgroup"
	"zettel/shared/shorthash"

	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ProbePackage is the state probe's package, relative to the daemon module's
// directory.
const ProbePackage = "./cmd/zettel-wsm-probe"

// probeExitBreaking is the probe's exit for a join across a breaking step
// (cmd/zettel-wsm-probe's ExitBreaking): part of its contract between
// builds.
const probeExitBreaking = 3

// Bound is how long the whole check may take before it is cut and fails: the
// tip's source read out of git, both probes built, and the four probe runs
// over the whole corpus. It runs beside the merge's own test gate, on a host as
// busy as the gate makes it. MEASURED 2026-12-24 on the owner's host at a load
// average of 75 to 86: 11.7s and 19.5s with the build cache warm, and 45.7s
// with it empty, the worst case (a toolchain change or a pruned cache). About
// 2.6 times the worst case.
const Bound = 2 * time.Minute

// buildCores is how many cores each probe build is held to, pinned through
// both -p and GOMAXPROCS: the check runs beside the host's test runs, outside
// the test runner's CPU governor.
const buildCores = 2

// Request is one check: the branch at Repo, rebased onto Tip.
type Request struct {
	// Repo is the merging worktree's root, the rebased branch checked out.
	Repo string
	// Tip is the commit the branch is rebased onto, whose build serves when
	// the landing deploys.
	Tip string
	// WorkDir is a directory the check owns and may fill, never a temporary
	// one: the probe registers the corpus's worktrees beneath it, and the
	// registry refuses temporary directories.
	WorkDir string
	// Log receives every command the check runs and all of its output.
	Log io.Writer
}

// Verdict is how one check ended. At most one of its fields is set; none is
// a pass.
type Verdict struct {
	// Skipped says why the check did not run.
	Skipped string
	// Exempt says why the branch's steps are exempt from the check.
	Exempt string
	// Failed names the step that failed and why.
	Failed string
}

// Commander makes the commands the check runs, each in an absolute directory;
// production's is childproc.CommandContext, a test's runs its own fakes.
type Commander func(ctx context.Context, dir, name string, args ...string) *exec.Cmd

// Checker runs checks.
type Checker struct {
	command Commander
	bound   time.Duration
	// clock is what bounds a check; a test drives it.
	clock clock.Source
	// killGroup kills a process group whole and waits until it is gone:
	// killGroup, but in a test of its failure.
	killGroup groupKill
}

// New answers a checker that runs its commands through COMMAND, each check
// bounded by BOUND.
func New(command Commander, bound time.Duration) *Checker {
	if command == nil || bound <= 0 {
		panic("handovercheck: a checker needs a commander and a bound")
	}
	return &Checker{command: command, bound: bound, clock: clock.System{}, killGroup: killGroup}
}

// Production is the checker the daemon runs.
func Production() *Checker { return New(childproc.CommandContext, Bound) }

// Check runs the check for REQ, bounded by the checker's bound. A Verdict is
// the branch's; an error is the check's own, such as an unreadable tip, a tip
// whose probe does not build, a tree whose layout does not say where its
// daemon module is, or a check past its bound.
func (c *Checker) Check(ctx context.Context, req Request) (Verdict, error) {
	ctx, cancel := c.clock.WithTimeout(ctx, c.bound)
	defer cancel()
	kills := &failedKills{}
	run := &Checker{command: c.command, bound: c.bound, clock: c.clock, killGroup: kills.keeping(c.killGroup)}
	// THE LOG IS WRITTEN FROM SEVERAL COPIES AT ONCE (the incumbent's output
	// and its error output beside each later step), so its writes are
	// serialized.
	req.Log = &lockedWriter{w: req.Log}
	v, err := run.check(ctx, req)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return Verdict{}, kills.with(fmt.Errorf("handovercheck: the check ran past its %s bound (%v, %+v)", c.bound, err, v))
	}
	// A CHECK ITS CALLER CANCELLED JUDGED NOTHING: the step it was cut in
	// failed because it was killed, which says nothing of the branch.
	if ctx.Err() != nil {
		return Verdict{}, kills.with(fmt.Errorf("handovercheck: the check was cancelled: %w (%v, %+v)", context.Cause(ctx), err, v))
	}
	return v, err
}

// UnkilledError is a check cut short that could not kill a process group it
// started, so some of the group's processes may still run.
type UnkilledError struct {
	Err error
}

func (e *UnkilledError) Error() string {
	return fmt.Sprintf("not every process it started could be killed: %v", e.Err)
}
func (e *UnkilledError) Unwrap() error { return e.Err }

// killedExitBound is how long a group whose every member was SIGKILLed may take
// to be gone. Each exit takes under a millisecond once it has a CPU
// (shimapi.EscalationBound); on a host as busy as a gate makes it a killed
// process waits for one first, so this is the bound the rollout gives the same
// wait (rollout.DefaultSuccessorReapBound).
const killedExitBound = 5 * time.Second

// groupKill kills the process group PID leads whole, KILLLEADER killing its
// leader alone, and answers once no live member of it is left, or why one may
// be.
type groupKill func(pid int, killLeader func() error) error

// killGroup is production's groupKill.
func killGroup(pid int, killLeader func() error) error {
	return killAndAwait(pid, killLeader, childgroup.KillGroup, func(pid int) error {
		ctx, cancel := clock.System{}.WithTimeout(context.Background(), killedExitBound)
		defer cancel()
		return procgroup.AwaitGone(ctx, pid)
	})
}

// killAndAwait is killGroup over its kill and its wait. A KILL THAT FAILED IS
// JUDGED BY WHETHER THE GROUP GOES: childgroup.KillGroup gives up on a group
// it signalled again and again without waiting between, whose members may all
// be killed and only waiting for a CPU to exit on. THE LEADER IS KILLED BEFORE
// THE WAIT, as exec's own cancellation does, since a group whose members could
// not be read was never signalled and the check would wait on it forever.
func killAndAwait(pid int, killLeader func() error, kill, awaitGone func(pid int) error) error {
	err := kill(pid)
	if err == nil || errors.Is(err, os.ErrProcessDone) {
		return err
	}
	leader := killLeader()
	if errors.Is(leader, os.ErrProcessDone) {
		// A leader that had ended says nothing of the rest of its group, and
		// joined below it would read as a group that had.
		leader = nil
	}
	if left := awaitGone(pid); left != nil {
		return errors.Join(err, leader, left)
	}
	return nil
}

// failedKills keeps the kills of one check that failed. THEY ARE KEPT ASIDE
// because exec drops them: Wait answers a killed command's own exit in place
// of its Cancel's error.
type failedKills struct {
	mu   sync.Mutex
	errs []error
}

// keeping answers KILL with each of its failures kept.
func (k *failedKills) keeping(kill groupKill) groupKill {
	return func(pid int, killLeader func() error) error {
		err := kill(pid, killLeader)
		if err != nil && !errors.Is(err, os.ErrProcessDone) {
			k.mu.Lock()
			defer k.mu.Unlock()
			k.errs = append(k.errs, err)
		}
		return err
	}
}

// with answers CUT, how the check was cut short, joined by an *UnkilledError
// when a kill failed.
func (k *failedKills) with(cut error) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.errs) == 0 {
		return cut
	}
	return fmt.Errorf("%w; %w", cut, &UnkilledError{Err: errors.Join(k.errs...)})
}

// start answers the command NAME runs as, leading a process group of its own
// that is killed whole when CTX ends, and awaited: `go build` leaves its
// compilers running when it alone is killed.
func (c *Checker) start(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := c.command(ctx, dir, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return c.killGroup(cmd.Process.Pid, cmd.Process.Kill) }
	return cmd
}

func (c *Checker) check(ctx context.Context, req Request) (Verdict, error) {
	tipModule, branchModule, err := c.modules(ctx, req)
	if err != nil {
		return Verdict{}, err
	}
	say(req.Log, "the daemon module: %s in the tip %s, %s in the branch\n", tipModule, shorthash.Of(req.Tip, 10), branchModule)
	probeMain := path.Join(tipModule, strings.TrimPrefix(ProbePackage, "./"), "main.go")
	if _, err := c.output(ctx, req, req.Repo, "git", "cat-file", "-e", req.Tip+":"+probeMain); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return Verdict{Skipped: fmt.Sprintf("the tip %s carries no state probe (%s)", shorthash.Of(req.Tip, 10), probeMain)}, nil
		}
		return Verdict{}, fmt.Errorf("handovercheck: look for the tip's state probe: %w", err)
	}
	tipTree := filepath.Join(req.WorkDir, "tip")
	if err := c.extractTip(ctx, req, tipModule, tipTree); err != nil {
		return Verdict{}, err
	}
	tipProbe, branchProbe := filepath.Join(req.WorkDir, "tip-probe"), filepath.Join(req.WorkDir, "branch-probe")
	if err := c.build(ctx, req, tipTree, tipModule, tipProbe); err != nil {
		return Verdict{}, fmt.Errorf("handovercheck: build the tip's state probe: %w", err)
	}
	if err := c.build(ctx, req, req.Repo, branchModule, branchProbe); err != nil {
		return Verdict{Failed: fmt.Sprintf("the branch's state probe does not build: %v", err)}, nil
	}
	return c.handover(ctx, req, tipProbe, branchProbe)
}

// modules are the daemon module's directory in the tip and in the branch, each
// relative to the repository root and read from that tree's own layout.
func (c *Checker) modules(ctx context.Context, req Request) (tip, branch string, err error) {
	tipName := "the tip " + shorthash.Of(req.Tip, 10)
	body, err := c.output(ctx, req, req.Repo, "git", "show", req.Tip+":"+layout.File)
	if err != nil {
		return "", "", fmt.Errorf("handovercheck: read %s's %s: %w", tipName, layout.File, err)
	}
	entry, err := layout.ParseArtifactEntry(body, tipName+"'s "+layout.File, layout.Daemon)
	if err != nil {
		return "", "", fmt.Errorf("handovercheck: find %s's daemon module: %w", tipName, err)
	}
	if tip, err = moduleOf(tipName, entry); err != nil {
		return "", "", err
	}
	branchName := "the branch at " + req.Repo
	if entry, err = layout.ArtifactEntry(req.Repo, layout.Daemon); err != nil {
		return "", "", fmt.Errorf("handovercheck: find %s's daemon module: %w", branchName, err)
	}
	if branch, err = moduleOf(branchName, entry); err != nil {
		return "", "", err
	}
	return tip, branch, nil
}

// moduleOf is the daemon module's directory, given where TREE's layout puts the
// daemon's binary: <module>/bin/zettel.
func moduleOf(tree, binary string) (string, error) {
	bin := path.Dir(binary)
	module := path.Dir(bin)
	if path.Base(binary) != "zettel" || path.Base(bin) != "bin" || module == "." {
		return "", fmt.Errorf("handovercheck: %s's %s names the daemon %q, not <module>/bin/zettel", tree, layout.File, binary)
	}
	return module, nil
}

// handover runs the four probe steps against one fresh file.
func (c *Checker) handover(ctx context.Context, req Request, tipProbe, branchProbe string) (Verdict, error) {
	db, corpus := filepath.Join(req.WorkDir, "wsm.db"), filepath.Join(req.WorkDir, "corpus")
	incumbent := c.start(ctx, req.WorkDir, tipProbe, "incumbent", db, corpus)
	release, err := incumbent.StdinPipe()
	if err != nil {
		return Verdict{}, fmt.Errorf("handovercheck: the tip's incumbent's input: %w", err)
	}
	stdout, err := incumbent.StdoutPipe()
	if err != nil {
		return Verdict{}, fmt.Errorf("handovercheck: the tip's incumbent's output: %w", err)
	}
	var incumbentErr bytes.Buffer
	incumbent.Stderr = io.MultiWriter(&incumbentErr, req.Log)
	say(req.Log, "$ %s\n", strings.Join(incumbent.Args, " "))
	if err := incumbent.Start(); err != nil {
		return Verdict{}, fmt.Errorf("handovercheck: start the tip's incumbent: %w", err)
	}
	// THE INCUMBENT IS REAPED ON EVERY PATH: a step that fails before its
	// release closes its input, which ends its wait.
	waited := false
	var drained chan struct{}
	wait := func() error {
		release.Close()
		waited = true
		// The incumbent's output is read to its end before Wait closes it.
		if drained != nil {
			<-drained
		}
		return incumbent.Wait()
	}
	defer func() {
		if !waited {
			wait()
		}
	}()
	lines := bufio.NewReader(stdout)
	ready, readErr := lines.ReadString('\n')
	say(req.Log, "%s", ready)
	if readErr != nil {
		return Verdict{Failed: c.stepFailed("the tip's incumbent could not seed the tip's corpus", wait(), &incumbentErr)}, nil
	}
	drained = make(chan struct{})
	// inflight: joined
	go func() {
		defer close(drained)
		io.Copy(req.Log, lines)
	}()
	layout, ok := strings.CutPrefix(strings.TrimSpace(ready), "ready ")
	if _, err := strconv.Atoi(layout); !ok || err != nil {
		return Verdict{}, fmt.Errorf("handovercheck: the tip's incumbent said %q, not its ready line", ready)
	}

	var joinOut bytes.Buffer
	join := c.start(ctx, req.WorkDir, branchProbe, "join", db, layout)
	switch err := c.runInto(req, join, &joinOut); {
	case exitCode(err) == probeExitBreaking:
		return Verdict{Exempt: fmt.Sprintf("the branch's steps from layout %s include a breaking step, so its deploy restarts rather than hands over: %s", layout, strings.TrimSpace(joinOut.String()))}, nil
	case err != nil:
		return Verdict{Failed: c.stepFailed("the branch could not join the tip's file (its additive steps from layout "+layout+")", err, &joinOut)}, nil
	}

	if _, err := io.WriteString(release, "joined\n"); err != nil {
		return Verdict{Failed: c.stepFailed("the tip's incumbent stopped before the branch joined", wait(), &incumbentErr)}, nil
	}
	if err := wait(); err != nil {
		return Verdict{Failed: c.stepFailed("the tip's incumbent could not read or write the file the branch joined", err, &incumbentErr)}, nil
	}

	var successorOut bytes.Buffer
	if err := c.runInto(req, c.start(ctx, req.WorkDir, branchProbe, "successor", db), &successorOut); err != nil {
		return Verdict{Failed: c.stepFailed("the branch could not read what the tip's incumbent wrote", err, &successorOut)}, nil
	}
	return Verdict{}, nil
}

// stepFailed is the failure line of a step: what failed, its exit, and its
// own error output.
func (c *Checker) stepFailed(step string, err error, output *bytes.Buffer) string {
	return fmt.Sprintf("%s (%v): %s", step, err, strings.TrimSpace(output.String()))
}

// workFile is the Go workspace's file at a checkout's root.
const workFile = "go.work"

// extractTip writes the tip's daemon module, and every module its go.mod
// replaces with a directory, under DEST, with a workspace of exactly those
// modules beside them.
//
// A DEPLOY BUILDS IN THE REPOSITORY'S WORKSPACE, and go caches a package built
// in a workspace apart from the same package built as a replaced dependency, so
// only a build in a workspace reuses what the tip's deploy compiled. Which
// other modules a workspace holds changes neither the packages nor their cache
// entries.
func (c *Checker) extractTip(ctx context.Context, req Request, module, dest string) error {
	goMod, err := c.output(ctx, req, req.Repo, "git", "show", req.Tip+":"+path.Join(module, "go.mod"))
	if err != nil {
		return fmt.Errorf("handovercheck: read the tip's daemon go.mod: %w", err)
	}
	trees := []string{module}
	for _, rel := range localReplacements(goMod) {
		trees = append(trees, path.Clean(path.Join(module, rel)))
	}
	archive := c.start(ctx, req.Repo, "git", append([]string{"archive", "--format=tar", req.Tip, "--"}, trees...)...)
	capture, err := childproc.CaptureStderr(archive)
	if err != nil {
		return fmt.Errorf("handovercheck: the tip's archive: %w", err)
	}
	say(req.Log, "$ %s\n", strings.Join(archive.Args, " "))
	out, err := archive.StdoutPipe()
	if err != nil {
		return errors.Join(fmt.Errorf("handovercheck: the tip's archive: %w", err), capture.Close())
	}
	if err := archive.Start(); err != nil {
		return errors.Join(fmt.Errorf("handovercheck: archive the tip: %w", err), capture.Close())
	}
	untarErr := untar(out, dest)
	if untarErr != nil {
		io.Copy(io.Discard, out)
	}
	waitErr := archive.Wait()
	stderr, finishErr := capture.Finish()
	if finishErr != nil {
		return fmt.Errorf("handovercheck: read the tip's archive errors: %w", finishErr)
	}
	if waitErr != nil {
		return fmt.Errorf("handovercheck: archive the tip: %w: %s", waitErr, strings.TrimSpace(stderr))
	}
	if untarErr != nil {
		return fmt.Errorf("handovercheck: extract the tip: %w", untarErr)
	}
	version := goVersion(goMod)
	if version == "" {
		return fmt.Errorf("handovercheck: the tip's daemon go.mod names no Go version")
	}
	work := "go " + version + "\n"
	for _, tree := range trees {
		work += "use ./" + tree + "\n"
	}
	if err := os.WriteFile(filepath.Join(dest, workFile), []byte(work), 0o644); err != nil {
		return fmt.Errorf("handovercheck: write the tip's workspace: %w", err)
	}
	return nil
}

// goVersion is the Go version GOMOD's go directive names, "" when it has none.
func goVersion(goMod []byte) string {
	for line := range strings.Lines(string(goMod)) {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "go" {
			return fields[1]
		}
	}
	return ""
}

// localReplacements are the directories GOMOD's replace directives name,
// relative to its own directory.
func localReplacements(goMod []byte) []string {
	var dirs []string
	for line := range strings.SplitSeq(string(goMod), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "replace"))
		_, target, ok := strings.Cut(line, "=>")
		if !ok {
			continue
		}
		target = strings.TrimSpace(target)
		if strings.HasPrefix(target, "./") || strings.HasPrefix(target, "../") {
			dirs = append(dirs, target)
		}
	}
	return dirs
}

// untar writes the tar stream R under DEST, refusing any entry that would
// land outside it.
func untar(r io.Reader, dest string) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dest, filepath.FromSlash(hdr.Name))
		if !strings.HasPrefix(target, filepath.Clean(dest)+string(filepath.Separator)) {
			return fmt.Errorf("the archive's entry %q lands outside %s", hdr.Name, dest)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0o777)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(f, tr)
			if err := errors.Join(copyErr, f.Close()); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		}
	}
}

// build builds the probe of the daemon module at MODULE of the checkout at TREE into OUT,
// in TREE's workspace, held to buildCores. -trimpath keeps the build cache's
// keys free of TREE, and -dwarf=false is how a deploy compiles
// (tools/build/build-frontend.sh), so the tip's extracted tree reuses what its deploy
// already compiled.
func (c *Checker) build(ctx context.Context, req Request, tree, module, out string) error {
	cmd := c.start(ctx, filepath.Join(tree, filepath.FromSlash(module)), "go", "build", "-trimpath", "-gcflags=all=-dwarf=false", "-buildvcs=false", "-p", strconv.Itoa(buildCores), "-o", out, ProbePackage)
	// THE BUILD'S TEMPORARY FILES LIE IN THE CHECK'S OWN DIRECTORY, which its
	// caller removes: a build killed by a cancelled check removes none itself.
	temp := filepath.Join(req.WorkDir, "gotmp")
	if err := os.MkdirAll(temp, 0o755); err != nil {
		return fmt.Errorf("make the build's temporary directory: %w", err)
	}
	// THE ENVIRONMENT IS ADDED TO, NEVER REPLACED: the commander's own
	// environment stands under it. goindex=0 keeps a failed read of a package's
	// directory out of the build cache, where the module index would keep it.
	cmd.Env = append(cmd.Environ(), "GOMAXPROCS="+strconv.Itoa(buildCores), "GODEBUG=goindex=0", "GOWORK="+filepath.Join(tree, workFile), "GOFLAGS=", "GOTMPDIR="+temp)
	var output bytes.Buffer
	if err := c.runInto(req, cmd, &output); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(output.String()))
	}
	return nil
}

// output runs NAME in DIR and answers its standard output, its error output
// going to the log.
func (c *Checker) output(ctx context.Context, req Request, dir, name string, args ...string) ([]byte, error) {
	cmd := c.start(ctx, dir, name, args...)
	cmd.Stderr = req.Log
	say(req.Log, "$ %s\n", strings.Join(cmd.Args, " "))
	return cmd.Output()
}

// runInto runs CMD to its end, its whole output into OUTPUT and the log.
func (c *Checker) runInto(req Request, cmd *exec.Cmd, output *bytes.Buffer) error {
	say(req.Log, "$ %s\n", strings.Join(cmd.Args, " "))
	w := io.MultiWriter(output, req.Log)
	cmd.Stdout, cmd.Stderr = w, w
	return cmd.Run()
}

// say writes one line of the check's log, which is the check's product and
// no diagnostic of the daemon's own.
func say(w io.Writer, format string, args ...any) {
	fmt.Fprintf(w, format, args...)
}

// lockedWriter serializes the writes to w.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// exitCode is ERR's exit status, or -1 when ERR is no exit.
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

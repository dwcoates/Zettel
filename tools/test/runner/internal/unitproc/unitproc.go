// Package unitproc makes the process a unit runs in (its environment, its temp
// root, its output and its process group) and says how that process ended.
//
// ITS CODE IS PART OF EVERY UNIT'S REUSE KEY (reuse.runnerCode), so a unit
// started another way, or whose end is read another way, runs again. What of a
// unit's surroundings differs from run to run already is no part of any key:
// whether the run's root lies on a RAM disk, and the I/O tier its units then
// start under (Unit.Prefix).
package unitproc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
)

// DefaultTmpParent is the parent of every unit's temp root on a run whose
// root is no RAM disk.
const DefaultTmpParent = "/tmp"

// NewRoot makes a unit's temp root under PARENT. Its name is short: a unix
// socket path is capped at 104 bytes on macOS.
func NewRoot(parent string) (string, error) { return os.MkdirTemp(parent, "tu-") }

// Unit is one unit's command.
type Unit struct {
	// Prefix is prepended to Argv.
	Prefix, Argv []string
	Dir          string
	// Env is the unit's own environment, which wins over the run's.
	Env []string
	// Root is the unit's temp root (NewRoot).
	Root string
}

// installEnv names the running install, which the daemon sets for every session
// it starts. A unit that inherited them would test against the user's own
// files, and as a second install wherever it sets a HOME of its own.
var installEnv = map[string]bool{"ZETTEL_HOME": true, "ZETTEL_STATE_DIR": true}

// withoutInstall is environ without installEnv.
func withoutInstall(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return installEnv[name]
	})
}

// BashCompatName, set to BashCompatLevel, makes every bash that a unit starts
// write a here-document or here-string to a regular file, as bash did before
// 5.1.
//
// A UNIT'S BASH NEVER WAITS TO WRITE ITS OWN HERE-DOCUMENT. Later versions
// write a short one into a pipe before its reader starts, and that write never
// returns when macOS, short of pipe memory, hands out a pipe smaller than the
// text. On 2026-12-24 tools/build/test-build-frontend.sh stood 29 minutes in a merge
// gate so, on 0.1s of CPU, and the whole queue behind it.
//
// Command sets it for every unit, and confine's canonicalEnv again for a
// confined one, whose environment is scrubbed after Command started it.
//
// Scripts run outside a unit at bash's own level, so level 50 must change
// nothing else they rely on. Read on 2026-12-24 over every bash script of the
// repository: none uses `hash -l`, `test -v`, an unset array element, an
// extended glob in a command substitution or `${v:=x}` on a variable whose
// case is folded, and none depends on the sequence RANDOM gives.
const (
	BashCompatName  = "BASH_COMPAT"
	BashCompatLevel = "50"
)

// BashCompat is the setting as an environment entry.
const BashCompat = BashCompatName + "=" + BashCompatLevel

// Command is u's process, not started: the leader of its own process group, in
// ENVIRON without the running install, with TMPDIR at its root and BashCompat,
// both its streams going to out.
func Command(u Unit, environ []string, out *os.File) *exec.Cmd {
	argv := append(slices.Clone(u.Prefix), u.Argv...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = u.Dir
	// The unit's own Env comes last, so a unit that names its TMPDIR keeps it.
	cmd.Env = append(append(withoutInstall(environ), "TMPDIR="+u.Root, BashCompat), u.Env...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

// Status is the exit status of a process whose Wait answered WAITERR: its own,
// or 128 and the signal that ended it. A process that could not be waited for
// is -1 and the error.
func Status(waitErr error) (int, error) {
	if waitErr == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) {
		return -1, waitErr
	}
	if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), nil
	}
	return exitErr.ExitCode(), nil
}

// Ended removes the temp root of the unit id, whose process ended with EXIT
// and ERR. A root that cannot be removed fails the unit, whatever its status:
// it holds a file the unit made unremovable, or one a process it left behind
// is still writing.
func Ended(id, root string, exit int, err error) (int, error) {
	rmErr := os.RemoveAll(root)
	if rmErr == nil {
		return exit, err
	}
	rmErr = fmt.Errorf("unitproc: remove the temp root %s of %s: %w", root, id, rmErr)
	if err != nil {
		return exit, fmt.Errorf("%w; %w", err, rmErr)
	}
	return -1, rmErr
}

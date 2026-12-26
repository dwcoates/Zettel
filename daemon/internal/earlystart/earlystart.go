// Package earlystart starts the resident daemon when the Zettel Emacs app
// opens, before Emacs has loaded anything.
//
// WITHOUT IT A START WITH NO DAEMON WAITS TWICE: Emacs loads its whole
// configuration, and only then spawns a daemon and waits for that to boot.
// bin/zettel-emacs runs `zettel -start-as-recorded` beside the Emacs it starts,
// and that process becomes the daemon, so the two boots overlap.
//
// IT DECIDES NOTHING EMACS DECIDES. Emacs records, at every link, the command
// it spawns a daemon with, the variables it states itself, and the check that
// says no build is owed (lisp/daemon.el
// `zettel-workspace-daemon-record-launch`). This package runs that record or
// stands aside, and an Emacs whose early start stood aside starts its daemon
// itself, as it always did.
//
// ONE PROCESS FROM FIRST TO LAST. The recorded command replaces this process,
// so the pid bin/zettel-emacs hands Emacs is the daemon's own, and Emacs waits
// on it as on a daemon it spawned. Two daemons can never serve one state root
// whatever starts them: the kernel's lock on the boot claim holds that
// (internal/daemonaddr).
package earlystart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"zettel/daemon/internal/childproc"
	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/scriptrunner"
	"zettel/daemon/internal/userenv"
)

// CheckBound is how long the recorded build check may take: three times its
// slowest of eight runs on 2026-12-24, 1.36s under a load of 129. It takes
// 0.12s of processor time.
const CheckBound = 4 * time.Second

// opStart records what became of one early start.
const opStart = "daemon.earlystart"

// checkOwed is the status the recorded check exits with when a build is worth
// starting (bin/build-frontend.sh --looks-fresh).
const checkOwed = 1

// Record is how Emacs last started, or would have started, its daemon.
type Record struct {
	// Program is the daemon's program file, which Command runs.
	Program string `json:"program"`
	// Command is the whole command Emacs spawns: the shell that detaches the
	// daemon and points its output at its file, then the daemon's own command
	// line.
	Command []string `json:"command"`
	// Stated are the variables Emacs states on the spawn, each NAME=VALUE.
	Stated []string `json:"stated"`
	// LooksFresh is the command that exits 0 when no build is owed before a
	// start. Its program may be a bare name, looked up on PATH.
	LooksFresh []string `json:"looksFresh"`
}

// Read answers the record at path, and false where there is none: no Emacs
// has linked to a daemon of this state root yet.
func Read(path string) (Record, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("earlystart: read the launch record: %w", err)
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return Record{}, false, fmt.Errorf("earlystart: the launch record %s: %w", path, err)
	}
	if len(r.Command) == 0 || !filepath.IsAbs(r.Command[0]) {
		return Record{}, false, fmt.Errorf("earlystart: the launch record %s: command %q does not begin with an absolute path", path, r.Command)
	}
	if !filepath.IsAbs(r.Program) {
		return Record{}, false, fmt.Errorf("earlystart: the launch record %s: program %q is not an absolute path", path, r.Program)
	}
	if len(r.LooksFresh) == 0 {
		return Record{}, false, fmt.Errorf("earlystart: the launch record %s names no looksFresh command", path)
	}
	for _, kv := range r.Stated {
		if name, _, ok := strings.Cut(kv, "="); !ok || name == "" {
			return Record{}, false, fmt.Errorf("earlystart: the launch record %s: the stated entry %q is not NAME=VALUE", path, kv)
		}
	}
	return r, true, nil
}

// Environ is the environment the early daemon starts with: base, over it every
// variable of the user's env file, and over that what Emacs states. It is what
// Emacs, which loads the same file, hands the daemon it spawns itself. What
// names an Emacs's own configuration is left out (userenv.EditorNames).
//
// ONE VARIABLE CAN DIFFER: one a person's configuration sets with setenv is in
// Emacs's environment and in neither of these. The env file is where a daemon's
// settings belong, since every deploy's successor reads them there too.
func Environ(base []string, file map[string]string, stated []string) []string {
	vars := map[string]string{}
	set := func(kv string) {
		if name, value, ok := strings.Cut(kv, "="); ok {
			vars[name] = value
		}
	}
	for _, kv := range base {
		set(kv)
	}
	for name, value := range file {
		vars[name] = value
	}
	for _, name := range userenv.EditorNames {
		delete(vars, name)
	}
	for _, kv := range stated {
		set(kv)
	}
	out := make([]string, 0, len(vars))
	for name, value := range vars {
		out = append(out, name+"="+value)
	}
	slices.Sort(out)
	return out
}

// Deps are one early start's collaborators.
type Deps struct {
	// Program is this process's own program file (os.Executable).
	Program func() (string, error)
	// ProbeClaim answers whether the state root's boot claim is held
	// (daemonaddr.ProbeBootClaim).
	ProbeClaim func() error
	// EnvFile answers the path of the user's env file, or "" where Emacs
	// recorded none (userenv.Named).
	EnvFile func() (string, error)
	// Environ is this process's own environment.
	Environ []string
	// Check runs a command to its end (scriptrunner.Runner.RunLinesWith).
	Check func(ctx context.Context, dir string, argv []string, opts scriptrunner.Options, onLine func(string)) (scriptrunner.Run, error)
	// Become replaces this process with command under env, and returns only
	// when it could not (syscall.Exec).
	Become func(path string, command, env []string) error
	Log    dlog.Logger
}

// Start becomes the daemon r names, or answers nil having stood aside: the
// record names another checkout's daemon, a daemon already holds the claim, the
// user's environment is not recorded, or a build is owed first. Each outcome is
// recorded here, a failure too.
func Start(ctx context.Context, r Record, d Deps) error {
	// THE LAST EMACS TO LINK MAY HAVE RUN FROM ANOTHER CHECKOUT, and the one
	// starting now would adopt that checkout's daemon instead of its own.
	own, err := d.Program()
	if err != nil {
		return failed(d.Log, "find this program's own file", err)
	}
	same, err := sameFile(own, r.Program)
	if err != nil {
		return failed(d.Log, "compare the recorded daemon with this program", err)
	}
	if !same {
		d.Log.Info(opStart, "the recorded daemon is another checkout's; none is started early", dlog.Context{"recorded": r.Program, "own": own})
		return nil
	}
	switch err := d.ProbeClaim(); {
	case errors.Is(err, daemonaddr.ErrClaimed):
		d.Log.Info(opStart, "a daemon already holds the boot claim; none is started early", dlog.Context{})
		return nil
	case err != nil:
		return failed(d.Log, "ask whether a daemon holds the boot claim", err)
	}
	path, err := d.EnvFile()
	if err != nil {
		return failed(d.Log, "find the user's env file", err)
	}
	if path == "" {
		d.Log.Info(opStart, "Emacs recorded no env file, so only Emacs knows the daemon's environment; none is started early", dlog.Context{})
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return failed(d.Log, "read the user's env file", err)
	}
	file, err := userenv.ParseEnvFile(data)
	if err != nil {
		return failed(d.Log, "read the user's env file", fmt.Errorf("%s: %w", path, err))
	}
	env := Environ(d.Environ, file, r.Stated)
	check := strings.Join(r.LooksFresh, " ")
	run, err := d.Check(ctx, childproc.Stable, r.LooksFresh, scriptrunner.Options{Env: env, Timeout: CheckBound}, nil)
	switch {
	case err != nil:
		return failed(d.Log, "check whether a build is owed", err)
	case run.TimedOut:
		return failed(d.Log, "check whether a build is owed", fmt.Errorf("%s took more than %s", check, CheckBound))
	case run.ExitCode == checkOwed:
		d.Log.Info(opStart, "a build is owed before a daemon starts, which is Emacs's to run; none is started early", dlog.Context{"check": check, "output": run.Output})
		return nil
	case run.ExitCode != 0:
		return failed(d.Log, "check whether a build is owed", fmt.Errorf("%s exited %d: %s", check, run.ExitCode, run.Output))
	}
	d.Log.Info(opStart, "starting the daemon as Emacs last started it", dlog.Context{"command": strings.Join(r.Command, " ")})
	if err := d.Become(r.Command[0], r.Command, env); err != nil {
		return failed(d.Log, "become the recorded daemon", err)
	}
	return nil
}

// sameFile reports whether a and b name one file. A file that is not there is
// not the other: the recorded checkout may have been deleted.
func sameFile(a, b string) (bool, error) {
	first, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	second, err := os.Stat(b)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(first, second), nil
}

// failed records that step of an early start failed with err and answers it,
// wrapped.
func failed(log dlog.Logger, step string, err error) error {
	log.Error(opStart, "the daemon could not be started early; Emacs starts it instead", dlog.Context{"step": step, "error": err.Error()})
	return fmt.Errorf("earlystart: %s: %w", step, err)
}

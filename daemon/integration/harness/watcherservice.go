package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/internal/features"
	"zettel/daemon/internal/shellword"
)

// A TEST'S WATCHER IS ITS OWN (cmd/zettel-watcher), never the owner's
// ($ZETTEL_HOME/sock/watcher.sock), and only a test that scripts GitHub
// (Opts.GitHub) starts one. Every other daemon's Watcher socket is a path no
// service serves, so a passed-through call is answered Unavailable, as a
// Watcher that is down is.
//
// IT REACHES NOTHING OUTSIDE THE TEST: its `gh` is the script ScriptedGitHub
// writes, its `gns` a path no file can hold, and its Slack features are off.
//
// IT NEEDS THE DAEMON'S STATE IN A FILE (Opts.DurableState), which it attaches
// to its own. It is started before the daemon, as the other services are, and
// waits itself for that file and for daemon.addr.

// watcherServiceStopBound bounds the service's exit on SIGTERM. With its Slack
// features off no loop holds a call open, so its stop is the persistent-wifi
// service's, and it takes that service's bound.
const watcherServiceStopBound = wifiServiceStopBound

// WatcherSocketFor is the Watcher service socket a daemon over STATEDIR
// dials: a sibling of the state root's.
func WatcherSocketFor(stateDir string) string {
	return filepath.Join(filepath.Dir(stateDir), "watcher-"+filepath.Base(stateDir), "watcher.sock")
}

// GitHubAnswers is what a scripted GitHub answers a read, by the REST path
// asked ("repos/acme/site/actions/runs/7"): the whole of what `gh api
// --include` prints, status line and headers first (GitHubJSON).
type GitHubAnswers map[string]string

// GitHubJSON is GitHub's 200 with BODY.
func GitHubJSON(body string) string {
	return "HTTP/2.0 200 OK\r\nContent-Type: application/json; charset=utf-8\r\n\r\n" + body
}

// ScriptedGitHub writes the `gh` the test build of the Watcher runs into DIR:
// it prints the ANSWERS entry of the path a `gh api --include --method GET
// PATH` asks for. Any other call fails as a `gh` that reached nothing, which
// the Watcher records at WARN and the test's sweep then reports.
func ScriptedGitHub(t testing.TB, dir string, answers GitHubAnswers) {
	t.Helper()
	var arms strings.Builder
	for path, answer := range answers {
		arms.WriteString("  " + shellword.Quote("api --include --method GET "+path) + ") printf %s " + shellword.Quote(answer) + " ;;\n")
	}
	writeExecutable(t, filepath.Join(dir, scriptedGitHubName), "#!/bin/bash\n"+
		"case \"$*\" in\n"+arms.String()+
		"  *) echo \"the scripted GitHub holds no answer for: gh $*\" >&2; exit 1 ;;\n"+
		"esac\n")
}

// watcherEnv is the Watcher's own environment beyond the host's
// (serviceOnSocketEnv): the state root, the lock directory its build report
// goes to, the debug level, a HOME of the test's, the scripted `gh` first on
// its PATH, and its Slack features off whatever the host says.
func watcherEnv(d *Daemon, home, ghDir string) []string {
	env := []string{"ZETTEL_STATE_DIR=" + d.StateDir, "ZETTEL_LOCK_DIR=" + d.LockDir}
	env = append(env, debugLogEnv()...)
	return append(env,
		"HOME="+home,
		"PATH="+ghDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		features.EnvSlack+"=off",
	)
}

// startWatcherService starts the Watcher of the daemons over d's state root,
// its GitHub answering ANSWERS. A daemon started over the same root later
// dials the same socket, and its sweep reads the Watcher's log, but only D's
// waits end at the Watcher's fault. The service ends with the test that started it.
func startWatcherService(t testing.TB, d *Daemon, home string, answers GitHubAnswers) {
	t.Helper()
	if d.inMemoryState {
		t.Fatal("harness: a Watcher reads the daemon's state file; set Opts.DurableState beside Opts.GitHub")
	}
	ghDir := filepath.Join(home, "watcher-bin")
	ScriptedGitHub(t, ghDir, answers)
	running := startServiceOnSocket(t, serviceOnSocket{
		label:     "the Watcher",
		binary:    WatcherServiceBinary(t),
		socket:    WatcherSocketFor(d.StateDir),
		args:      []string{"--state-dir", d.StateDir, "--prompts-dir", d.PromptsDir},
		env:       watcherEnv(d, home, ghDir),
		stopBound: watcherServiceStopBound,
	}, func() {})
	// A WAIT ON THE DAEMON ENDS AT THE WATCHER'S OWN FAULT, a record its test
	// did not declare or its exit, rather than at the wait's bound (fault.go).
	// The test's cleanup unlatches both before it stops the Watcher.
	d.records.followService(t, latchedService{label: "the Watcher", pid: running.pid, runLog: d.WatcherRunLogPath()})
	d.FailOnUnaskedExit("the Watcher", running.exited, func() bool { return false }, running.end)
}

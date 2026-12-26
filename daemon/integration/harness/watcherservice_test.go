package harness

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/features"
)

func TestTheWatcherSocketIsASiblingOfTheStateRoot(t *testing.T) {
	// Act
	got := WatcherSocketFor("/tmp/w/state")

	// Assert
	if want := "/tmp/w/watcher-state/watcher.sock"; got != want {
		t.Fatalf("WatcherSocketFor = %q, want %q", got, want)
	}
}

func TestTheWatchersEnvironment(t *testing.T) {
	// Arrange
	d := &Daemon{StateDir: "/tmp/w/state", LockDir: "/tmp/w/locks"}
	tests := []struct{ name, want string }{
		{"it runs over the daemon's state root", "ZETTEL_STATE_DIR=/tmp/w/state"},
		{"its build report goes to the daemons' lock directory", "ZETTEL_LOCK_DIR=/tmp/w/locks"},
		{"its home is the test's", "HOME=/tmp/w/home"},
		{"the scripted gh is first on its PATH", "PATH=/tmp/w/gh" + string(os.PathListSeparator) + os.Getenv("PATH")},
		{"its Slack features are off", features.EnvSlack + "=off"},
	}

	// Act
	env := watcherEnv(d, "/tmp/w/home", "/tmp/w/gh")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Assert
			if !slices.Contains(env, tt.want) {
				t.Fatalf("env %v lacks %s", env, tt.want)
			}
		})
	}
}

func TestTheScriptedGitHub(t *testing.T) {
	const path = "repos/acme/it's/actions/runs/7"
	answer := GitHubJSON(`{"name": "Build \"all\" $HOME", "status": "completed"}`)
	tests := []struct {
		name       string
		args       []string
		wantOut    string
		wantExit   int
		wantStderr string
	}{
		{"a scripted read is answered byte for byte", []string{"api", "--include", "--method", "GET", path}, answer, 0, ""},
		{"a read of another path fails, naming itself", []string{"api", "--include", "--method", "GET", "repos/acme/other"}, "", 1,
			"the scripted GitHub holds no answer for: gh api --include --method GET repos/acme/other"},
		{"a write of a scripted path fails", []string{"api", "--include", "--method", "POST", path}, "", 1, "--method POST"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			ScriptedGitHub(t, dir, GitHubAnswers{path: answer})
			cmd := exec.Command(filepath.Join(dir, scriptedGitHubName), tt.args...)
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr

			// Act
			err := cmd.Run()

			// Assert
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatalf("run the scripted gh: %v", err)
			}
			if got := cmd.ProcessState.ExitCode(); got != tt.wantExit || stdout.String() != tt.wantOut || !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Fatalf("exit %d, stdout %q, stderr %q; want %d, %q, %q", got, stdout.String(), stderr.String(), tt.wantExit, tt.wantOut, tt.wantStderr)
			}
		})
	}
}

func TestAWatcherOverInMemoryStateIsRefused(t *testing.T) {
	// Arrange
	d := newOwnerForViews(t, t)
	d.inMemoryState = true
	tb := NewRecordingTB(t, "TestX")

	// Act
	completed := Within(func() { startWatcherService(tb, d, t.TempDir(), GitHubAnswers{}) })

	// Assert
	if completed || !strings.Contains(tb.Failures(), "DurableState") {
		t.Fatalf("completed=%v failures=%q, want a refusal naming DurableState", completed, tb.Failures())
	}
}

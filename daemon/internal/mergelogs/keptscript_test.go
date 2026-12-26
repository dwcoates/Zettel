package mergelogs

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/lifecycleconfig"
	"zettel/daemon/internal/scriptrunner"
)

func TestKeptRunFailureNamesHowTheScriptEnded(t *testing.T) {
	script := lifecycleconfig.ScriptHook("bin/x.sh", 7).GetScript()
	tests := []struct {
		name string
		ran  KeptRun
		want string
	}{
		{name: "an exit of zero", ran: KeptRun{Run: scriptrunner.Run{ExitCode: 0}}, want: ""},
		{name: "a script that could not be run", ran: KeptRun{Err: errors.New("no bash")}, want: "no bash"},
		{name: "a script killed at its timeout", ran: KeptRun{Run: scriptrunner.Run{ExitCode: -1, TimedOut: true}}, want: "it ran past its 7s timeout"},
		{name: "a non-zero exit", ran: KeptRun{Run: scriptrunner.Run{ExitCode: 3}}, want: "it exited 3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.ran.Failure(script)

			// Assert
			if got != tt.want {
				t.Fatalf("failure = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLifecycleLogPathIsAQueueLog(t *testing.T) {
	for _, stage := range []lifecycleconfig.Stage{lifecycleconfig.StageCreation, lifecycleconfig.StageFinish} {
		t.Run(stage.Key(), func(t *testing.T) {
			// Act
			path := LifecycleLogPath("/state", stage, time.Unix(0, 42), 3)

			// Assert
			if filepath.Dir(path) != LogsDir("/state") || !IsLog(filepath.Base(path)) || !strings.HasPrefix(filepath.Base(path), stage.Key()+"-") {
				t.Fatalf("LifecycleLogPath = %s, want a %s log among the queue's", path, stage.Key())
			}
		})
	}
}

func TestLifecycleLogPathPanicsForADeployStage(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a deploy stage's lifecycle log path did not panic")
		}
	}()
	LifecycleLogPath("/state", lifecycleconfig.StagePreDeploy, time.Unix(0, 1), 0)
}

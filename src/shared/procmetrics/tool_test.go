package procmetrics

import (
	"errors"
	"testing"
)

func TestToolOf(t *testing.T) {
	tests := []struct {
		name string
		proc string
		argv []string
		want Tool
	}{
		{"the test script under bash", "bash", []string{"bash", "/w/tools/test/test-all.sh", "--selection", "x.pb"}, ToolTests},
		{"the test script still under env", "env", []string{"env", "A=1", "bash", "/w/tools/test/test-all.sh"}, ToolTests},
		{"the test script being reniced", "nice", []string{"nice", "-n", "5", "bash", "/w/tools/test/test-all.sh"}, ToolTests},
		{"the test runner", "testrun", nil, ToolTests},
		{"a deploy's build step", "bash", []string{"bash", "/m/tools/build/build-frontend.sh", "--out", "/s", "daemon"}, ToolBuilds},
		{"the Wi-Fi helper's build", "bash", []string{"bash", "/m/src/services/wifi/helper/build.sh"}, ToolBuilds},
		{"the go command", "go", nil, ToolBuilds},
		{"npm by its process title", "node", []string{"npm ci"}, ToolBuilds},
		{"vite under node", "node", []string{"node", "/m/node_modules/.bin/vite", "build"}, ToolBuilds},
		{"git", "git", nil, ToolGit},
		{"a git helper", "git-remote-https", nil, ToolGit},
		{"another script", "bash", []string{"bash", "/m/bin/logs.sh"}, ToolOther},
		{"a node process that builds nothing", "node", []string{"node", "server.js", "vite"}, ToolOther},
		{"a script whose argv is gone", "bash", nil, ToolOther},
		{"any other program", "gh", nil, ToolOther},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := toolOf(Identity{PID: 1, Name: tt.proc}, func(int) []string { return tt.argv })

			// Assert
			if got != tt.want {
				t.Fatalf("toolOf(%s %v) = %s, want %s", tt.proc, tt.argv, got, tt.want)
			}
		})
	}
}

func TestToolOfAnExitedProcess(t *testing.T) {
	tests := []struct {
		proc string
		want Tool
	}{
		{"git", ToolGit}, {"testrun", ToolTests}, {"gh", ToolOther},
		{"bash", ToolUnsampled}, {"node", ToolUnsampled},
	}
	for _, tt := range tests {
		t.Run(tt.proc, func(t *testing.T) {
			// Act: no argv is left to read.
			got := toolOf(Identity{PID: 1, Name: tt.proc, Exited: true}, func(int) []string {
				t.Fatalf("read the argv of an exited process")
				return nil
			})

			// Assert
			if got != tt.want {
				t.Fatalf("toolOf(exited %s) = %s, want %s", tt.proc, got, tt.want)
			}
		})
	}
}

func TestReapedAs(t *testing.T) {
	tests := []struct {
		name        string
		group, want Group
	}{
		{"a tool is reaped as itself", Group{Process: ProcessDaemonTools, Tool: ToolGit}, Group{Process: ProcessDaemonTools, Tool: ToolGit}},
		{"a shim's tool is reaped as itself", Group{Process: ProcessShimTools, Workspace: "ws1"}, Group{Process: ProcessShimTools, Workspace: "ws1"}},
		{"a shim is reaped as its tools", Group{Process: ProcessShim, Workspace: "ws1"}, Group{Process: ProcessShimTools, Workspace: "ws1"}},
		{"a daemon is reaped as its unsampled tools", Group{Process: ProcessDaemon}, Group{Process: ProcessDaemonTools, Tool: ToolUnsampled}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act and assert
			if got := reapedAs(tt.group); got != tt.want {
				t.Fatalf("reapedAs(%+v) = %+v, want %+v", tt.group, got, tt.want)
			}
		})
	}
}

func TestToolOfReadsNoArgvOfAProgramItsNameTells(t *testing.T) {
	for _, name := range []string{"git", "go", "testrun", "gh"} {
		t.Run(name, func(t *testing.T) {
			// Act and assert
			toolOf(Identity{PID: 1, Name: name}, func(int) []string {
				t.Fatalf("read the argv of %s", name)
				return nil
			})
		})
	}
}

func TestToolOfChild(t *testing.T) {
	tests := []struct {
		name   string
		parent Group
		want   Tool
	}{
		{"the daemon's child is what it is", Group{Process: ProcessDaemon}, ToolGit},
		{"a test run's is the run's", Group{Process: ProcessDaemonTools, Tool: ToolTests}, ToolTests},
		{"a build's is the build's", Group{Process: ProcessDaemonTools, Tool: ToolBuilds}, ToolBuilds},
		{"git's is git's", Group{Process: ProcessDaemonTools, Tool: ToolGit}, ToolGit},
		{"any other tool's is what it is", Group{Process: ProcessDaemonTools, Tool: ToolOther}, ToolGit},
		{"the test service's is a test run", Group{Process: ProcessTests}, ToolTests},
		{"a shim's is not split", Group{Process: ProcessShim, Workspace: "ws1"}, ""},
		{"a shim's tool's is not split", Group{Process: ProcessShimTools, Workspace: "ws1"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := toolOfChild(tt.parent, func() Tool { return ToolGit })

			// Assert
			if got != tt.want {
				t.Fatalf("toolOfChild(%+v) = %q, want %q", tt.parent, got, tt.want)
			}
		})
	}
}

func TestClassifyGivesATestRunItsWholeTree(t *testing.T) {
	// Arrange: a run builds, runs git and starts a store of its own.
	ids := baseHost(
		Identity{PID: 60, PPID: testSelf, Name: "bash"},
		Identity{PID: 61, PPID: 60, Name: "testrun"},
		Identity{PID: 62, PPID: 61, Name: "go"},
		Identity{PID: 63, PPID: 61, Name: "shim-store"},
		Identity{PID: 64, PPID: 63, Name: "git"},
	)
	argv := argvOf(map[int][]string{60: {"bash", "/w/tools/test/test-all.sh"}})

	// Act
	got := classify(Darwin, ids, testRoots(), argv)

	// Assert
	for pid := 60; pid <= 64; pid++ {
		if got.groups[pid] != (Group{Process: ProcessDaemonTools, Tool: ToolTests}) {
			t.Fatalf("pid %d is %+v, want the test run's", pid, got.groups[pid])
		}
	}
}

func TestClassifyReportsAToolsArgvReadThatFailed(t *testing.T) {
	// Arrange
	ids := baseHost(Identity{PID: 60, PPID: testSelf, Name: "bash"})
	denied := errors.New("procmetrics: read the argv of pid 60: operation not permitted")

	// Act
	got := classify(Darwin, ids, testRoots(), func(int) ([]string, error) { return nil, denied })

	// Assert: the process is still measured, as a tool of no known kind.
	if len(got.errs) != 1 || !errors.Is(got.errs[0], denied) {
		t.Fatalf("errs = %v, want the denied read", got.errs)
	}
	if got.groups[60] != (Group{Process: ProcessDaemonTools, Tool: ToolOther}) {
		t.Fatalf("group = %+v, want the daemon's other tools", got.groups[60])
	}
}

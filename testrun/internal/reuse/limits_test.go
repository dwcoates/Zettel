package reuse

import (
	"os"
	"path/filepath"
	"testing"

	"zettel/testrun/internal/command"
	"zettel/testrun/internal/command/commandtest"
)

func TestEveryHangingPlanningCommandFailsAtItsBound(t *testing.T) {
	tests := []struct {
		name  string
		limit *command.Limit
		run   func(t *testing.T) (answered bool, err error)
		want  string
	}{
		{name: "go list", limit: &goListLimit, want: "list the dependencies of ./...", run: func(t *testing.T) (bool, error) {
			commandtest.OnPath(t, "go", commandtest.Hang)
			pkgs, err := ExecGoList(t.TempDir(), "", true, "./...")
			return pkgs != nil, err
		}},
		{name: "protoc", limit: &protocLimit, want: "compile the descriptor set of", run: func(t *testing.T) (bool, error) {
			commandtest.OnPath(t, "protoc", commandtest.Hang)
			module := t.TempDir()
			src := filepath.Join(module, "proto", "src")
			if err := os.MkdirAll(src, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(src, "a.proto"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			bindings, err := ExecBindings(module)
			return bindings != nil, err
		}},
		{name: "the sandbox probe", limit: &sandboxProbeLimit, want: "probe the sandbox", run: func(t *testing.T) (bool, error) {
			return false, execProbe(commandtest.OnPath(t, "sandbox-exec", commandtest.Hang))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			commandtest.Expire(t, tt.limit)

			// Act
			answered, err := tt.run(t)

			// Assert
			commandtest.AssertTimedOut(t, err, tt.want)
			if answered {
				t.Fatal("answered a result beside the timeout")
			}
		})
	}
}

func TestExecGoListListsTheModuleAlone(t *testing.T) {
	// Arrange: a go that answers only outside a workspace.
	commandtest.OnPath(t, "go", "#!/bin/sh\n[ \"$GOWORK\" = off ] || { echo \"GOWORK is '$GOWORK'\" >&2; exit 1; }\necho '{\"ImportPath\": \"x\"}'\n")

	// Act
	pkgs, err := ExecGoList(t.TempDir(), "", true, "./...")

	// Assert
	if err != nil || len(pkgs) != 1 || pkgs[0].ImportPath != "x" {
		t.Fatalf("ExecGoList = %v, %v; want the one package", pkgs, err)
	}
}

func TestExecProbeAnswersTheCommandsOutcome(t *testing.T) {
	tests := []struct {
		name    string
		program string
		fails   bool
	}{
		{name: "a command that succeeds", program: "/usr/bin/true"},
		{name: "a command that fails", program: "/usr/bin/false", fails: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := execProbe(tt.program)

			// Assert
			if (err != nil) != tt.fails {
				t.Fatalf("execProbe = %v, want failure %v", err, tt.fails)
			}
		})
	}
}

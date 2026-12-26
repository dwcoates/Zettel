package reuse

import (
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
		{name: "the one listing", limit: &workspaceListLimit, want: "list the packages of every Go module", run: func(t *testing.T) (bool, error) {
			commandtest.OnPath(t, "go", commandtest.Hang)
			pkgs, err := ExecWorkspaceList(newOneListing(t).repo, "", true, "./...")
			return pkgs != nil, err
		}},
		{name: "the sandbox probe", limit: &sandboxProbeLimit, want: "probe the sandbox", run: func(t *testing.T) (bool, error) {
			return false, execProbe(commandtest.OnPath(t, "sandbox-exec", commandtest.Hang))
		}},
		{name: "a host fact", limit: &hostFactLimit, want: "read the host fact clamp", run: func(t *testing.T) (bool, error) {
			commandtest.OnPath(t, "ask-clamp", commandtest.Hang)
			got, err := execHostFact(t.TempDir())(factSuite.Reuse.HostFacts[""][0])
			return got != "", err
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

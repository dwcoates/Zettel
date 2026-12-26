package main

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/shimclient"
	"zettel/daemon/internal/workspace"
)

// recordingConnection is a shim connection told apart from another by its
// address; any call panics on the nil embedded client.
type recordingConnection struct{ shimclient.Client }

func TestAConnectionIsTheSameOneUnderAnotherComponentsInterface(t *testing.T) {
	// Arrange.
	made := &recordingConnection{}

	// Act.
	read := connectionAs[rollout.ShimClient](workspace.ShimClient(made))

	// Assert.
	if read != rollout.ShimClient(made) {
		t.Fatalf("connectionAs = %v, want the connection it was handed", read)
	}
}

func TestNoConnectionStaysNoneUnderAnotherComponentsInterface(t *testing.T) {
	// Arrange.
	var none workspace.ShimClient

	// Act.
	read := connectionAs[rollout.ShimClient](none)

	// Assert.
	if read != nil {
		t.Fatalf("connectionAs = %v, want no connection", read)
	}
}

// recordingSupervisor answers every spawn and dial with one client and error,
// recording what it was asked.
type recordingSupervisor struct {
	shimclient.Supervisor
	client shimclient.Client
	err    error
	spec   shimclient.Spec
	dialed []string
}

func (s *recordingSupervisor) Spawn(_ context.Context, spec shimclient.Spec) (shimclient.Client, error) {
	s.spec = spec
	return s.client, s.err
}

func (s *recordingSupervisor) Adopt(_ context.Context, ws ids.WorkspaceID, workspaceDir, udsPath string) (shimclient.Client, error) {
	s.dialed = []string{string(ws), workspaceDir, udsPath}
	return s.client, s.err
}

func TestEachComponentsSupervisorAnswersWhatTheRealOneDoes(t *testing.T) {
	made := &recordingConnection{}
	refused := errors.New("refused")
	calls := []struct {
		name string
		call func(real shimclient.Supervisor) (any, error)
	}{
		{name: "the fleet spawns", call: func(real shimclient.Supervisor) (any, error) {
			return fleetSupervisor{real}.Spawn(context.Background(), workspace.ShimSpec{WorkspaceID: "w1", UDSPath: "/run/w1.sock"})
		}},
		{name: "the fleet adopts", call: func(real shimclient.Supervisor) (any, error) {
			return fleetSupervisor{real}.Adopt(context.Background(), "w1", "/wt/w1", "/run/w1.sock")
		}},
		{name: "the boot adopts", call: func(real shimclient.Supervisor) (any, error) {
			return bootSupervisor{real}.Adopt(context.Background(), "w1", "/wt/w1", "/run/w1.sock")
		}},
	}
	outcomes := []struct {
		name   string
		client shimclient.Client
		err    error
		want   any
	}{
		{name: "a connection", client: made, want: made},
		{name: "a refusal", err: refused},
	}
	for _, c := range calls {
		for _, o := range outcomes {
			t.Run(c.name+" and gets "+o.name, func(t *testing.T) {
				// Arrange.
				real := &recordingSupervisor{client: o.client, err: o.err}

				// Act.
				got, err := c.call(real)

				// Assert.
				if got != o.want || !errors.Is(err, o.err) {
					t.Fatalf("answered %v, %v, want %v, %v", got, err, o.want, o.err)
				}
				asked := real.spec.WorkspaceID == "w1" && real.spec.UDSPath == "/run/w1.sock"
				dialed := len(real.dialed) == 3 && real.dialed[0] == "w1" && real.dialed[1] == "/wt/w1" && real.dialed[2] == "/run/w1.sock"
				if !asked && !dialed {
					t.Fatalf("the supervisor was asked %+v and dialed %v, want the workspace it was handed", real.spec, real.dialed)
				}
			})
		}
	}
}

func TestAWorkspaceWithNoShimHasNoneForTheRolloutNorARevision(t *testing.T) {
	// Arrange.
	fleet := &workspace.Fleet{}

	// Act.
	forRollout, rolloutLive := rolloutFleet{fleet}.Client("w1")
	forRevision, revisionLive := revisionShims{fleet}.Client("w1")

	// Assert.
	if forRollout != nil || rolloutLive {
		t.Fatalf("the rollout got %v, %v, want no shim", forRollout, rolloutLive)
	}
	if forRevision != nil || revisionLive {
		t.Fatalf("the revision got %v, %v, want no shim", forRevision, revisionLive)
	}
}

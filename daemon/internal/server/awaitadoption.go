package server

import (
	"context"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/workspaceapi"
)

const opAwaitAdoption = "daemon.server.await_adoption"

// awaitAdoptionUnderWay waits out the adoption of WS when this daemon has not
// adopted it yet, for a call RPC that is served here: the older daemon hands a
// workspace on before this one has finished adopting it, and in between no
// daemon would take the call.
//
// IT DECIDES NOTHING. The caller resolves the workspace's standing after it,
// so an adoption that did not land within its bound (which its owner records),
// or a caller that left, is refused or ended there as any other is. A standing
// that cannot be read is likewise the resolution's to report.
func (s *server) awaitAdoptionUnderWay(ctx context.Context, rpc string, ws ids.WorkspaceID) {
	standing, err := s.deps.Ownership.Standing(ctx, ws)
	if err != nil || standing != workspaceapi.StandingNotYetAdopted {
		return
	}
	if _, err := s.deps.Ownership.AwaitAdopted(ctx, ws); err != nil {
		s.log.Info(opAwaitAdoption, "a call waited on its workspace's adoption, which did not land; its workspace's standing answers it",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "rpc": rpc, "cause": err.Error()})
		return
	}
	s.log.Info(opAwaitAdoption, "a call that arrived while its workspace was being adopted waited for the adoption",
		dlog.Context{dlog.KeyWorkspaceID: string(ws), "rpc": rpc})
}

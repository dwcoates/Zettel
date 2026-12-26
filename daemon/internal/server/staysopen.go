package server

import (
	"strings"

	"connectrpc.com/connect"

	"zettel/daemon/internal/workspaceapi"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
)

// staysOpenUnstatedDetail is the stays_open_unstated refusal's sentence for
// the requester's agent.
const staysOpenUnstatedDetail = "a task that lands as one branch is a one-shot, which does the work and lands it by finishing: create it with -one-shot. " +
	"-stays-open REASON is only for work with no single branch to land, open-ended work with the user or coordinating several pieces, and REASON says which. Name exactly one of the two"

// refuseUnstatedStaysOpen refuses a create a workspace asks for that is no
// one-shot and gives no reason to stay open
// (zettel.v1.CreateWorkspaceStandard.stays_open), whatever it lands into and
// with a prompt or without one, so that an empty workspace prompted later is
// no way past the choice. The user's own creates and the Slack emoji-ack
// system's owe no reason, and the daemon's own creates never pass here.
func (s *server) refuseUnstatedStaysOpen(rpc string, resp *zettelv1.CreateWorkspaceResponse, req *zettelv1.CreateWorkspaceRequest) (*connect.Error, bool) {
	id := requesterID(req.GetRequester())
	standard := req.GetStandard()
	if id == nil || standard == nil || req.GetOriginator().GetEmojiAck() != nil || strings.TrimSpace(standard.GetStaysOpen().GetReason()) != "" {
		return nil, false
	}
	return s.refuse(s.log.With(dlog.Context{"requester": string(*id)}), rpc, resp, s.fill(refusal{Arm: workspaceapi.ArmStaysOpenUnstated, Info: true, Reason: staysOpenUnstatedDetail,
		Fields: map[string]any{"workspace": &workspacev1.WorkspaceRef{Id: string(*id)}}})), true
}

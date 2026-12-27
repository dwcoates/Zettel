package workspace

import (
	"zettel/daemon/internal/account"
	"zettel/daemon/internal/workspacesteps"
)

// createRun is a create as the verbs run it: the request (CreateSpec), and
// what this package alone states or learns about it. A request off the wire is
// a CreateSpec, so it can state none of these.
type createRun struct {
	CreateSpec
	// transcript is ForkTranscript as the create read it, nil until then.
	transcript *account.TranscriptSource
	// ready is the process the create took for CreatePrompt, nil until then
	// and for a create that has none.
	ready *readyNaming
	// steps times the create (pendingCreate.steps), set by the pending-create
	// set as it runs the request; no part of the request itself.
	steps *workspacesteps.Timer
	// standing is whether the create is one of the daemon's own standing
	// workspaces (leadSpec), whose Name is a standing name (IsStandingName).
	// The naming rule refuses every other create that name (NameRuleReserved).
	standing bool
	// batchMediator is whether the create is the merge queue's own, of a
	// batch's mediator (batchMediatorSpec): the one create that makes a child
	// of the merge queue's lead.
	batchMediator bool
}

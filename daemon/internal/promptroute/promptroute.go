// Package promptroute sends what the daemon submits to a workspace on its own
// behalf (its notices, a merge's handback, a requester's compaction) to the
// daemon that SERVES the workspace.
//
// SEVERAL DAEMONS RUN AT ONCE while a handover is open: an older one keeps
// each workspace busy on it until that workspace is free, for minutes to hours
// (docs/investigations/2026-11-16-several-daemons-plan.md). A client's prompt
// is forwarded to the serving daemon at the rpc boundary (server/forward.go),
// which the daemon's own prompts never cross. Submitted to this daemon's queue,
// one for a workspace an older daemon served waited on a session this daemon
// may not bring up, and one for a workspace already handed on was refused and
// never told (2026-12-23 22:18, both daemons of one handover).
//
// The serving daemon is asked through the public SubmitPrompt, marked as
// forwarded and as the daemon's own (DaemonPromptHeader).
package promptroute

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"syscall"
	"time"

	"connectrpc.com/connect"

	conversationv1 "zettel/proto/conversation/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/daemonpeers"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/followserving"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/protoarm"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/wsm"
	"zettel/logging/clock"
)

const op = "daemon.promptroute"

// DaemonPromptHeader marks a forwarded SubmitPrompt as another daemon's OWN
// prompt. It is nobody's composer send, so the serving daemon takes no
// selection, highlight or question of the user's with it, and waits out an
// adoption under way rather than refusing it.
const DaemonPromptHeader = "Zettel-Daemon-Prompt"

// DefaultForwardBound bounds one forwarded submission: the serving daemon may
// first wait out its adoption of the workspace, and then submits the prompt
// within the bound every client gives SubmitPrompt
// (zettel-workspace-connect-unary-timeout-seconds, 10s).
const DefaultForwardBound = rollout.DefaultAdoptionWaitBound + 10*time.Second

// ErrServedElsewhere is a prompt no daemon took: each one asked answered that
// another serves the workspace, or no longer runs.
var ErrServedElsewhere = errors.New("promptroute: no daemon asked serves the workspace")

// Serving is this daemon's standing toward each workspace (rollout.Controller).
type Serving interface {
	Standing(ws ids.WorkspaceID) rollout.Standing
	AwaitAdopted(ctx context.Context, ws ids.WorkspaceID) (rollout.Standing, error)
	SuccessorAddress() string
}

// Deps are the router's collaborators. All are required but ForwardBound.
type Deps struct {
	// Local takes the prompts of the workspaces this daemon serves.
	Local prompthandler.Submitter
	// Serving answers which those are.
	Serving Serving
	// ServingElsewhere answers the private address of the other live daemon a
	// workspace's serving row names, false when it names none.
	ServingElsewhere func(ctx context.Context, ws ids.WorkspaceID) (address string, ok bool, err error)
	// Client dials another daemon's private address.
	Client *http.Client
	Log    dlog.Logger
	// ForwardBound bounds one forwarded submission; zero means
	// DefaultForwardBound.
	ForwardBound time.Duration
}

// Router is the prompthandler.Submitter the daemon's own prompts go through.
type Router struct{ deps Deps }

var _ prompthandler.Submitter = (*Router)(nil)

// New builds the router.
func New(deps Deps) (*Router, error) {
	switch {
	case deps.Local == nil:
		return nil, errors.New("promptroute: the local submitter is required")
	case deps.Serving == nil:
		return nil, errors.New("promptroute: the serving standing is required")
	case deps.ServingElsewhere == nil:
		return nil, errors.New("promptroute: the serving row's read is required")
	case deps.Client == nil:
		return nil, errors.New("promptroute: the forwarding client is required")
	case deps.Log == nil:
		return nil, errors.New("promptroute: a logger is required")
	}
	if deps.ForwardBound <= 0 {
		deps.ForwardBound = DefaultForwardBound
	}
	return &Router{deps: deps}, nil
}

// Submit implements prompthandler.Submitter: here when this daemon serves WS,
// and at the daemon that does otherwise.
//
// A WORKSPACE MAY MOVE WHILE ITS PROMPT IS ON THE WAY. A daemon that answers it
// no longer serves the workspace, or that is gone, took nothing, so where it
// went is read again and the prompt sent there under the same idempotency key.
// Each daemon is asked at most once.
func (r *Router) Submit(ctx context.Context, ws ids.WorkspaceID, said *conversationv1.UserSaid, key string, origin conversationv1.PromptOrigin, sentBy *ids.WorkspaceID, delivery wsm.Delivery, target *feedid.Ref) (prompthandler.Outcome, error) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "origin": origin.String(), "idempotency_key": key}
	if sentBy != nil || target != nil {
		err := fmt.Errorf("promptroute: the prompt to %q names a sender or a sub-feed; the daemon's own prompts name neither", ws)
		r.deps.Log.Error(op, "refused a prompt that is not the daemon's own", dlog.WithCause(fields, err))
		return prompthandler.Outcome{}, err
	}
	var trail followserving.Trail
	for {
		address, err := Route(ctx, r.deps.Serving, r.deps.ServingElsewhere, ws)
		if err != nil {
			r.deps.Log.Error(op, "could not resolve the daemon that serves the prompt's workspace; the prompt is not submitted", dlog.WithCause(fields, err))
			return prompthandler.Outcome{}, fmt.Errorf("route the prompt to %q: %w", ws, err)
		}
		if first, last := trail.Ask(address); !first {
			// The caller records the failure with what the prompt was.
			return prompthandler.Outcome{}, fmt.Errorf("submit to %q: %w: %w", ws, ErrServedElsewhere, last)
		}
		var outcome prompthandler.Outcome
		if address == "" {
			outcome, err = r.deps.Local.Submit(ctx, ws, said, key, origin, nil, delivery, nil)
		} else {
			outcome, err = r.forward(ctx, address, ws, said, key, origin, delivery)
		}
		fields["target"] = address
		if err == nil {
			if address != "" {
				r.deps.Log.Info(op, "submitted the daemon's prompt to the daemon that serves its workspace", dlog.Merge(fields, dlog.Context{"turn": string(outcome.Turn)}))
			}
			return outcome, nil
		}
		if !tookNothing(err) {
			return prompthandler.Outcome{}, err
		}
		r.deps.Log.Info(op, "the daemon asked no longer serves the prompt's workspace; where it went is read again", dlog.WithCause(fields, err))
		trail.Moved(err)
	}
}

// Route answers the private address of the daemon that serves WS, empty for
// this one, from this daemon's standing toward it and ELSEWHERE, its serving
// row's read (Deps.ServingElsewhere).
//
// THE SERVING ROW IS READ BEFORE THE SUCCESSOR IS NAMED: a workspace this
// daemon handed on may have moved again since, to a daemon newer than its
// successor. A row standing released is a move under way: to the successor, for
// a workspace handed on, and to this daemon, whose adoption is waited out, for
// one it has not adopted.
func Route(ctx context.Context, serving Serving, elsewhere func(ctx context.Context, ws ids.WorkspaceID) (string, bool, error), ws ids.WorkspaceID) (string, error) {
	standing := serving.Standing(ws)
	if standing == rollout.StandingNotYetAdopted {
		if address, ok, err := elsewhere(ctx, ws); err != nil || ok {
			return address, err
		}
		var err error
		if standing, err = serving.AwaitAdopted(ctx, ws); err != nil {
			return "", err
		}
	}
	if standing == rollout.StandingOwned {
		return "", nil
	}
	if address, ok, err := elsewhere(ctx, ws); err != nil || ok {
		return address, err
	}
	if address := serving.SuccessorAddress(); address != "" {
		return address, nil
	}
	return "", fmt.Errorf("promptroute: workspace %q was handed on and no successor is named", ws)
}

// movedError is another daemon's answer that it does not serve the workspace.
type movedError struct{ arm string }

func (e *movedError) Error() string { return "the daemon asked refused the prompt: " + e.arm }

// tookNothing reports whether ERR says the daemon asked never took the prompt
// because it does not serve the workspace, or no longer accepts connections.
func tookNothing(err error) bool {
	var moved *movedError
	return errors.As(err, &moved) || errors.Is(err, bounce.ErrMovedAway) || TargetGone(err)
}

// TargetGone reports whether ERR is the kernel refusing a connection to
// another daemon's private address.
//
// A REFUSED CONNECTION IS THE DAEMON'S END, READ WHERE IT CANNOT BE STALE. A
// daemon's private listener never reopens, so a refusal says for good that
// the daemon accepts nothing more. Its life lock says less: an exiting daemon
// closes its listener first and holds the lock until its process is gone, so
// for that span the lock reads "runs" of a daemon no call can reach
// (2026-11-19: a page's five subscriptions were forwarded to an incumbent 36
// ms after it logged its exit, were refused, and the page filed
// daemonUnreachable). No request byte left this daemon on a refused dial, so
// answering the call here repeats nothing.
func TargetGone(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}

// forward submits the prompt to the daemon at ADDRESS.
func (r *Router) forward(ctx context.Context, address string, ws ids.WorkspaceID, said *conversationv1.UserSaid, key string, origin conversationv1.PromptOrigin, delivery wsm.Delivery) (prompthandler.Outcome, error) {
	wire, err := prompthandler.DeliveryToWire(delivery)
	if err != nil {
		return prompthandler.Outcome{}, err
	}
	req := connect.NewRequest(&zettelv1.SubmitPromptRequest{
		Workspace: &workspacev1.WorkspaceRef{Id: string(ws)}, Said: said, IdempotencyKey: key, Origin: origin, Delivery: wire,
	})
	req.Header().Set(daemonpeers.ForwardedHeader, "1")
	req.Header().Set(DaemonPromptHeader, "1")
	ctx, cancel := clock.System{}.WithTimeout(ctx, r.deps.ForwardBound)
	defer cancel()
	client := connect.NewClient[zettelv1.SubmitPromptRequest, zettelv1.SubmitPromptResponse](
		r.deps.Client, "http://"+address+zettelv1connect.ZettelSubmitPromptProcedure)
	resp, err := client.CallUnary(ctx, req)
	if err != nil {
		return prompthandler.Outcome{}, fmt.Errorf("submit to %q at %s (bound %s): %w", ws, address, r.deps.ForwardBound, err)
	}
	if refused := resp.Msg.GetError(); refused != nil {
		switch refused.GetReason().(type) {
		case *zettelv1.SubmitPromptError_TransferringAway, *zettelv1.SubmitPromptError_NotYetAdopted:
			return prompthandler.Outcome{}, &movedError{arm: string(protoarm.Must(refused.ProtoReflect(), "reason", op))}
		case *zettelv1.SubmitPromptError_WorkspaceDisabled:
			// THE REFUSAL IS THE ONE THIS DAEMON'S OWN HANDLER ANSWERS, so a
			// caller reads it alike wherever the workspace is served
			// (prompthandler.FailureLevel).
			return prompthandler.Outcome{}, fmt.Errorf("submit to %q at %s: refused: %w", ws, address, promptqueue.ErrWorkspaceDisabled)
		}
		arm, _ := protoarm.Name(refused.ProtoReflect(), "reason")
		return prompthandler.Outcome{}, fmt.Errorf("submit to %q at %s: refused: %s", ws, address, arm)
	}
	turn := resp.Msg.GetSuccess().GetTurn().GetTurn().GetValue()
	if turn == "" {
		return prompthandler.Outcome{}, fmt.Errorf("submit to %q at %s: the answer names no turn", ws, address)
	}
	return prompthandler.Outcome{Turn: ids.TurnID(turn)}, nil
}

// Queue retires a workspace's untold notice (promptqueue.Queue).
type Queue interface {
	Supersede(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (bool, error)
}

// Holds is the queue's Supersede for the workspaces this daemon serves.
//
// ANOTHER DAEMON'S NOTICE IS LEFT TO BE TOLD. Its wait is delivered under that
// daemon's delivery lock, which this one does not hold: retired from here while
// it was being delivered, it would be told and then said again by the next.
type Holds struct {
	queue   Queue
	serving Serving
	log     dlog.Logger
}

// NewHolds builds the served workspaces' Supersede.
func NewHolds(queue Queue, serving Serving, log dlog.Logger) *Holds {
	return &Holds{queue: queue, serving: serving, log: log}
}

// Supersede implements untoldnotice.Holds.
func (h *Holds) Supersede(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (bool, error) {
	if standing := h.serving.Standing(ws); standing != rollout.StandingOwned {
		h.log.Info(op, "another daemon serves the notice's workspace, so the notice stands and is told there",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "turn": string(turn), "standing": standing.String()})
		return false, nil
	}
	return h.queue.Supersede(ctx, ws, turn)
}

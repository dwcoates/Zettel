package watcherpass

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"connectrpc.com/connect"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	watcherv1 "zettel/proto/watcher/v1"
	"zettel/proto/watcher/v1/watcherv1connect"

	"zettel/daemon/internal/briefprompt"
	"zettel/daemon/internal/creategate"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lifecycleconfig"
	"zettel/daemon/internal/untoldnotice"
	"zettel/daemon/internal/watcherrpc"
	"zettel/logging/logsite"
)

// opHost is the operation every host call's record carries.
const opHost = "daemon.watcherpass.host"

// HostVerbs is the part of the workspace verbs the host service drives.
type HostVerbs interface {
	PullRequestEnded(ctx context.Context, ws ids.WorkspaceID, merged bool) error
	RepublishLinks(ctx context.Context, ws ids.WorkspaceID) error
	CreateIntake(ctx context.Context, spec workspaceapi.IntakeSpec) (workspacestate.Workspace, error)
}

// HostDB is the part of the state client the host service reads and writes.
type HostDB interface {
	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	ListRepositories(ctx context.Context) ([]workspacestate.Repository, error)
	ClaimServiceRequest(ctx context.Context, service, request string, ws ids.WorkspaceID) (bool, error)
}

// DeploymentSink is told every owned pull request standing in a GitHub merge
// queue, whole (merge.Orchestrator.SetGithubDeployments).
type DeploymentSink interface {
	SetGithubDeployments(ctx context.Context, deployments []mergeapi.GithubDeployment)
}

// CommentSink raises a comment's desktop banner (desktopnotify.CommentBanners).
type CommentSink interface {
	Commented(ws ids.WorkspaceID, author, comment string)
}

// HostDeps are the host service's collaborators, all required.
type HostDeps struct {
	DB          HostDB
	Prompts     promptapi.Submitter
	Holds       untoldnotice.Holds
	Notices     briefprompt.Meter
	Verbs       HostVerbs
	Deployments DeploymentSink
	Comments    CommentSink
	Hotspot     HotspotPace
	// Creates is the daemon's create gate: an intake is made under a ticket of
	// it, or not begun.
	Creates *creategate.Gate
	// Lifetime ends with the daemon. An intake admitted runs under it rather
	// than under its request.
	Lifetime context.Context
	Log      dlog.Logger
}

// Host serves watcher.v1.WatcherHost: every way the Watcher reaches a
// workspace or the daemon's views.
//
// LOGGING OWNERSHIP. Each call records what it did at INFO or DEBUG and a
// failure once at ERROR here; a verb it drives records its own steps.
type Host struct {
	deps HostDeps

	mu sync.Mutex
	// failing are the intake requests whose latest asking failed, by id: the
	// Watcher asks again until one is answered, so only a stretch's first
	// failure is recorded at ERROR.
	failing map[string]bool
}

var _ watcherv1connect.WatcherHostHandler = (*Host)(nil)

// NewHost builds the host service, refusing a missing collaborator.
func NewHost(deps HostDeps) (*Host, error) {
	if deps.DB == nil || deps.Prompts == nil || deps.Holds == nil || deps.Notices == nil || deps.Verbs == nil || deps.Deployments == nil || deps.Comments == nil || deps.Hotspot == nil || deps.Creates == nil || deps.Lifetime == nil || deps.Log == nil {
		return nil, errors.New("watcherpass: every host collaborator is required")
	}
	return &Host{deps: deps, failing: map[string]bool{}}, nil
}

// fail records a host call's failure once and answers it as an internal
// Connect error, which the Watcher records and acts on as each call says.
func (h *Host) fail(rpc string, fields dlog.Context, err error) error {
	h.deps.Log.Log(promptapi.FailureLevel(err), opHost, logsite.Msg("a host call failed; the Watcher is answered the failure"), dlog.Merge(fields, dlog.Context{"rpc": rpc, "cause": err.Error()}))
	return connect.NewError(connect.CodeInternal, err)
}

// requestID reads a state-changing request's id, refusing an unset one: the
// Watcher mints one for every such request.
func requestID(req *watcherv1.WatcherRequestId) (string, error) {
	if req.GetValue() == "" {
		return "", connect.NewError(connect.CodeInvalidArgument, errors.New("request: a state-changing host call carries the Watcher's request id"))
	}
	return req.GetValue(), nil
}

// NoticeOrigin is the prompt origin a notice of KIND is submitted under; a
// kind no arm names is a malformed request.
func NoticeOrigin(kind *watcherv1.SubmitNoticeKind) (conversationv1.PromptOrigin, bool) {
	switch kind.GetKind().(type) {
	case *watcherv1.SubmitNoticeKind_PullRequest:
		return conversationv1.PromptOrigin_PROMPT_ORIGIN_PULL_REQUEST_NOTICE, true
	case *watcherv1.SubmitNoticeKind_GithubMergeQueue:
		return conversationv1.PromptOrigin_PROMPT_ORIGIN_GITHUB_MERGE_QUEUE_NOTICE, true
	case *watcherv1.SubmitNoticeKind_GithubWorkflowRun:
		return conversationv1.PromptOrigin_PROMPT_ORIGIN_GITHUB_WORKFLOW_RUN_NOTICE, true
	case *watcherv1.SubmitNoticeKind_SlackThread:
		return conversationv1.PromptOrigin_PROMPT_ORIGIN_SLACK_THREAD_NOTICE, true
	}
	return conversationv1.PromptOrigin_PROMPT_ORIGIN_UNSPECIFIED, false
}

// NoticeDelivery is how a notice asked to be delivered; an unset arm is a
// malformed request.
func NoticeDelivery(d *watcherv1.SubmitNoticeDelivery) (promptstate.Delivery, bool) {
	switch d.GetDelivery().(type) {
	case *watcherv1.SubmitNoticeDelivery_Ordinary:
		return promptstate.DeliveryOrdinary, true
	case *watcherv1.SubmitNoticeDelivery_Deferred:
		return promptstate.DeliveryDeferred, true
	}
	return 0, false
}

// SubmitNotice submits a Watcher's notice to its workspace, under the
// Watcher's request id as the submission's idempotency key.
func (h *Host) SubmitNotice(ctx context.Context, req *connect.Request[watcherv1.SubmitNoticeRequest]) (*connect.Response[watcherv1.SubmitNoticeResponse], error) {
	const rpc = "SubmitNotice"
	key, err := requestID(req.Msg.GetRequest())
	if err != nil {
		return nil, err
	}
	origin, ok := NoticeOrigin(req.Msg.GetKind())
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("kind: a notice names which follow it is about"))
	}
	delivery, ok := NoticeDelivery(req.Msg.GetDelivery())
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("delivery: a notice names how it is delivered"))
	}
	if req.Msg.GetText() == "" || req.Msg.GetBrief() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("text: a notice says something, composed from a brief"))
	}
	ws := ids.WorkspaceID(req.Msg.GetWorkspace().GetId())
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "request": key, "brief": req.Msg.GetBrief(), "origin": origin.String()}
	resp := &watcherv1.SubmitNoticeResponse{}
	record, err := h.deps.DB.Workspace(ctx, ws)
	switch {
	case errors.Is(err, state.ErrNotFound):
		h.deps.Log.Info(opHost, "a Watcher notice names a workspace the registry does not hold; it is dropped", fields)
		resp.Result = &watcherv1.SubmitNoticeResponse_Error{Error: &watcherv1.SubmitNoticeError{Cause: &watcherv1.SubmitNoticeError_UnknownWorkspace{UnknownWorkspace: &watcherv1.SubmitNoticeUnknownWorkspace{}}}}
		return connect.NewResponse(resp), nil
	case err != nil:
		return nil, h.fail(rpc, fields, err)
	case record.Finished:
		h.deps.Log.Info(opHost, "a Watcher notice names a closed workspace; it is dropped", fields)
		resp.Result = &watcherv1.SubmitNoticeResponse_Error{Error: &watcherv1.SubmitNoticeError{Cause: &watcherv1.SubmitNoticeError_WorkspaceFinished{WorkspaceFinished: &watcherv1.SubmitNoticeWorkspaceFinished{}}}}
		return connect.NewResponse(resp), nil
	}
	outcome, err := h.deps.Prompts.Submit(ctx, ws, workspaceapi.SaidText(req.Msg.GetText()), key, origin, nil, delivery, nil)
	if err != nil {
		return nil, h.fail(rpc, fields, fmt.Errorf("submit the notice: %w", err))
	}
	h.deps.Notices.ObserveNotice(req.Msg.GetBrief(), len(req.Msg.GetText()))
	h.deps.Log.Debug(opHost, "submitted a Watcher notice", dlog.Merge(fields, dlog.Context{"turn": string(outcome.Turn)}))
	resp.Result = &watcherv1.SubmitNoticeResponse_Success{Success: &watcherv1.SubmitNoticeSuccess{Turn: string(outcome.Turn)}}
	return connect.NewResponse(resp), nil
}

// SupersedeNotice retires a workspace's still-untold notice.
func (h *Host) SupersedeNotice(ctx context.Context, req *connect.Request[watcherv1.SupersedeNoticeRequest]) (*connect.Response[watcherv1.SupersedeNoticeResponse], error) {
	const rpc = "SupersedeNotice"
	key, err := requestID(req.Msg.GetRequest())
	if err != nil {
		return nil, err
	}
	if req.Msg.GetTurn() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("turn: a supersede names the notice's turn"))
	}
	ws, turn := ids.WorkspaceID(req.Msg.GetWorkspace().GetId()), ids.TurnID(req.Msg.GetTurn())
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "turn": string(turn), "request": key}
	// A RETIREMENT IS ITS OWN ID: retiring a turn already retired answers
	// that it is no longer held, so a repeated request changes nothing.
	retired, err := h.deps.Holds.Supersede(ctx, ws, turn)
	if err != nil {
		return nil, h.fail(rpc, fields, err)
	}
	success := &watcherv1.SupersedeNoticeSuccess{Superseded: &watcherv1.SupersedeNoticeSuccess_AlreadyTold{AlreadyTold: &watcherv1.SupersedeNoticeAlreadyTold{}}}
	if retired {
		success.Superseded = &watcherv1.SupersedeNoticeSuccess_Retired{Retired: &watcherv1.SupersedeNoticeRetired{}}
	}
	h.deps.Log.Debug(opHost, "answered a Watcher's supersede", dlog.Merge(fields, dlog.Context{"retired": retired}))
	return connect.NewResponse(&watcherv1.SupersedeNoticeResponse{Result: &watcherv1.SupersedeNoticeResponse_Success{Success: success}}), nil
}

// ReportPullRequestEnded acts on a followed pull request's end, once per
// request id.
func (h *Host) ReportPullRequestEnded(ctx context.Context, req *connect.Request[watcherv1.ReportPullRequestEndedRequest]) (*connect.Response[watcherv1.ReportPullRequestEndedResponse], error) {
	const rpc = "ReportPullRequestEnded"
	key, err := requestID(req.Msg.GetRequest())
	if err != nil {
		return nil, err
	}
	var merged bool
	switch req.Msg.GetEnd().(type) {
	case *watcherv1.ReportPullRequestEndedRequest_Merged:
		merged = true
	case *watcherv1.ReportPullRequestEndedRequest_Closed:
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("end: a report names how the pull request ended"))
	}
	ws := ids.WorkspaceID(req.Msg.GetWorkspace().GetId())
	pr := req.Msg.GetPullRequest()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "request": key, "merged": merged, "pull_request": fmt.Sprintf("%s/%s#%d", pr.GetOwner(), pr.GetRepo(), pr.GetNumber())}
	ok := connect.NewResponse(&watcherv1.ReportPullRequestEndedResponse{Result: &watcherv1.ReportPullRequestEndedResponse_Success{Success: &watcherv1.ReportPullRequestEndedSuccess{}}})
	fresh, err := h.deps.DB.ClaimServiceRequest(ctx, linkstate.ServiceWatcher, key, ws)
	switch {
	case errors.Is(err, state.ErrNotFound):
		h.deps.Log.Info(opHost, "an ended pull request names a workspace the registry does not hold; nothing is told", fields)
		return ok, nil
	case err != nil:
		return nil, h.fail(rpc, fields, err)
	case !fresh:
		h.deps.Log.Debug(opHost, "an ended pull request was already acted on for this request", fields)
		return ok, nil
	}
	if err := h.deps.Verbs.PullRequestEnded(ctx, ws, merged); err != nil {
		return nil, h.fail(rpc, fields, err)
	}
	h.deps.Log.Info(opHost, "acted on the end of a followed pull request", fields)
	return ok, nil
}

// CreateIntake creates a fired reaction's intake workspace, once per request
// id: the verbs answer a repeated request with the intake the first one made,
// once that has its brief.
func (h *Host) CreateIntake(ctx context.Context, req *connect.Request[watcherv1.CreateIntakeRequest]) (*connect.Response[watcherv1.CreateIntakeResponse], error) {
	const rpc = "CreateIntake"
	key, err := requestID(req.Msg.GetRequest())
	if err != nil {
		return nil, err
	}
	if req.Msg.GetName() == "" || req.Msg.GetBrief() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("name: an intake names itself and its brief"))
	}
	fields := dlog.Context{"request": key, "name": req.Msg.GetName(), "repository": req.Msg.GetRepository().GetId()}
	repositories, err := h.deps.DB.ListRepositories(ctx)
	if err != nil {
		return nil, h.fail(rpc, fields, err)
	}
	repository, found := workspacestate.RepositoryWithID(repositories, ids.RepoID(req.Msg.GetRepository().GetId()))
	if !found {
		h.deps.Log.Info(opHost, "a fired reaction's repository is not in the registry; no intake is made", fields)
		return connect.NewResponse(&watcherv1.CreateIntakeResponse{Result: &watcherv1.CreateIntakeResponse_Error{Error: &watcherv1.CreateIntakeError{
			Cause: &watcherv1.CreateIntakeError_UnknownRepository{UnknownRepository: &watcherv1.CreateIntakeUnknownRepository{}}}}}), nil
	}
	// A CREATE THE GATE WILL NOT ADMIT IS ANSWERED AT ONCE, never held: a call
	// still waiting when this daemon exits is cut off, which reads as a fault
	// on both sides. The Watcher asks again and reaches the next daemon. ONE
	// ADMITTED OUTLIVES ITS REQUEST: a stand-down waits for its ticket, and an
	// asking repeated after the Watcher stopped finds what it made.
	admitted, release, err := h.deps.Creates.Admit(ctx)
	if err != nil {
		h.deps.Log.Info(opHost, "this daemon is standing down and admits no fired reaction's intake; the Watcher asks again", dlog.WithCause(fields, err))
		return nil, watcherrpc.StandingDown(err)
	}
	defer release()
	life, end := context.WithCancel(context.WithoutCancel(admitted))
	defer end()
	defer context.AfterFunc(h.deps.Lifetime, end)()
	record, err := h.deps.Verbs.CreateIntake(life, workspaceapi.IntakeSpec{RepoDir: repository.Dir, Name: req.Msg.GetName(), Brief: req.Msg.GetBrief(),
		Values: req.Msg.GetValues(), Request: &linkstate.ServiceRequest{Service: linkstate.ServiceWatcher, ID: key}})
	switch {
	case workspaceapi.IsInvalidName(err):
		h.intakeAnswered(key)
		h.deps.Log.Info(opHost, "a fired reaction's intake asks for a name no workspace can have; no intake is made", dlog.WithCause(fields, err))
		return connect.NewResponse(&watcherv1.CreateIntakeResponse{Result: &watcherv1.CreateIntakeResponse_Error{Error: &watcherv1.CreateIntakeError{
			Cause: &watcherv1.CreateIntakeError_InvalidName{InvalidName: &watcherv1.CreateIntakeInvalidName{Detail: err.Error()}}}}}), nil
	case err != nil && workspaceapi.HandedOver(err):
		h.deps.Log.Info(opHost, "this daemon stood down before a fired reaction's intake was made; the Watcher asks again", dlog.WithCause(fields, err))
		return nil, watcherrpc.StandingDown(err)
	case err != nil && h.stillFailing(key):
		h.deps.Log.Debug(opHost, "a fired reaction's intake still cannot be made; the Watcher asks again", dlog.WithCause(fields, err))
		return nil, connect.NewError(connect.CodeInternal, err)
	case err != nil:
		return nil, h.fail(rpc, fields, err)
	}
	h.intakeAnswered(key)
	h.deps.Log.Info(opHost, "a fired reaction's intake stands and has its brief", dlog.Merge(fields, dlog.Context{dlog.KeyWorkspaceID: string(record.ID)}))
	return connect.NewResponse(&watcherv1.CreateIntakeResponse{Result: &watcherv1.CreateIntakeResponse_Success{Success: &watcherv1.CreateIntakeSuccess{Workspace: &watcherv1.Workspace{Id: string(record.ID)}}}}), nil
}

// stillFailing records that the intake request KEY failed, and answers whether
// its previous asking had failed too.
func (h *Host) stillFailing(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	stood := h.failing[key]
	h.failing[key] = true
	return stood
}

// intakeAnswered ends KEY's failing stretch.
func (h *Host) intakeAnswered(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.failing, key)
}

// ReportLinksChanged republishes the links of every workspace named.
func (h *Host) ReportLinksChanged(ctx context.Context, req *connect.Request[watcherv1.ReportLinksChangedRequest]) (*connect.Response[watcherv1.ReportLinksChangedResponse], error) {
	const rpc = "ReportLinksChanged"
	for _, ws := range req.Msg.GetWorkspaces() {
		id := ids.WorkspaceID(ws.GetId())
		err := h.deps.Verbs.RepublishLinks(ctx, id)
		switch {
		case errors.Is(err, state.ErrNotFound):
			// A workspace forgotten since the Watcher read its links draws
			// nothing.
			h.deps.Log.Debug(opHost, "a workspace whose links changed is no longer in the registry", dlog.Context{dlog.KeyWorkspaceID: string(id)})
		case err != nil:
			return nil, h.fail(rpc, dlog.Context{dlog.KeyWorkspaceID: string(id)}, err)
		}
	}
	return connect.NewResponse(&watcherv1.ReportLinksChangedResponse{Result: &watcherv1.ReportLinksChangedResponse_Success{Success: &watcherv1.ReportLinksChangedSuccess{}}}), nil
}

// ReportGithubDeployments installs, whole, every owned pull request standing
// in a GitHub merge queue.
func (h *Host) ReportGithubDeployments(ctx context.Context, req *connect.Request[watcherv1.ReportGithubDeploymentsRequest]) (*connect.Response[watcherv1.ReportGithubDeploymentsResponse], error) {
	deployments := make([]mergeapi.GithubDeployment, 0, len(req.Msg.GetDeployments()))
	for _, d := range req.Msg.GetDeployments() {
		pr := d.GetPullRequest()
		deployments = append(deployments, mergeapi.GithubDeployment{Workspace: ids.WorkspaceID(d.GetOwner().GetId()),
			PullRequest: linkstate.PullRequestKey{Owner: pr.GetOwner(), Repo: pr.GetRepo(), Number: pr.GetNumber()},
			Place:       int(d.GetPlace()), Total: int(d.GetTotal()), QueuedAt: d.GetQueuedAt().AsTime()})
	}
	h.deps.Deployments.SetGithubDeployments(ctx, deployments)
	return connect.NewResponse(&watcherv1.ReportGithubDeploymentsResponse{Result: &watcherv1.ReportGithubDeploymentsResponse_Success{Success: &watcherv1.ReportGithubDeploymentsSuccess{}}}), nil
}

// ReportComments raises the desktop banner of each comment.
func (h *Host) ReportComments(_ context.Context, req *connect.Request[watcherv1.ReportCommentsRequest]) (*connect.Response[watcherv1.ReportCommentsResponse], error) {
	ws := ids.WorkspaceID(req.Msg.GetWorkspace().GetId())
	for _, c := range req.Msg.GetComments() {
		h.deps.Comments.Commented(ws, c.GetAuthor(), c.GetMarkdown())
	}
	return connect.NewResponse(&watcherv1.ReportCommentsResponse{Result: &watcherv1.ReportCommentsResponse_Success{Success: &watcherv1.ReportCommentsSuccess{}}}), nil
}

// ReadGateChecks parses a lifecycle config's gate checks with the daemon's
// one parser.
func (h *Host) ReadGateChecks(_ context.Context, req *connect.Request[watcherv1.ReadGateChecksRequest]) (*connect.Response[watcherv1.ReadGateChecksResponse], error) {
	success := &watcherv1.ReadGateChecksSuccess{}
	cfg, err := lifecycleconfig.Parse(req.Msg.GetPath(), []byte(req.Msg.GetText()))
	if err != nil {
		success.Config = &watcherv1.ReadGateChecksSuccess_Unusable{Unusable: &watcherv1.ReadGateChecksUnusable{Detail: err.Error()}}
	} else {
		success.Config = &watcherv1.ReadGateChecksSuccess_Parsed{Parsed: &watcherv1.ReadGateChecksParsed{GateChecks: cfg.GetPullRequests().GetGateChecks()}}
	}
	return connect.NewResponse(&watcherv1.ReadGateChecksResponse{Result: &watcherv1.ReadGateChecksResponse_Success{Success: success}}), nil
}

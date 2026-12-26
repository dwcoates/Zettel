package main

import (
	"context"
	"fmt"
	"sync"
	"time"
	"zettel/shared/standdown"

	"google.golang.org/protobuf/types/known/timestamppb"

	watcherv1 "zettel/proto/watcher/v1"

	"zettel/logging/clock"
	"zettel/services/watcher/internal/prwatch"
	"zettel/services/watcher/internal/slackwatch"
	"zettel/services/watcher/internal/watcherhost"
	"zettel/services/watcher/internal/watcherstore"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// reportBound bounds one report the watchers make to the daemon. A report is
// a local unary call the daemon answers from memory or one write of its own:
// the persistent-wifi service's daemon calls answered within 1.31ms worst
// over 300 fresh connections (2026-11-26), and a host call waits while the
// daemon hands over, which its socket holder queues for up to the handover's
// own bound. Two and a half times the handover's measured worst (the deploy
// metrics' 3.9s handover p99, 2026-11-25) is 10s.
const reportBound = 10 * time.Second

// opReports is the operation every report's failure records under.
const opReports = "watcher.service.reports"

// hostReports carries the watchers' reports to the daemon's host service:
// what the daemon draws (deployments, links, banners) and what it acts on (an
// ended pull request, a fired reaction's intake).
type hostReports struct {
	host watcherhost.Host
	log  dlog.Logger
	// deployments is what SetGithubDeployments recorded of the reports that
	// failed since the last one taken.
	deployments *deploymentsOutage
	// intakes is the stretch of askings for an intake no daemon answered.
	// Only the Slack watcher's one asking loop uses it.
	intakes *callOutage
}

// deploymentsOutage is a stretch of deployments reports no daemon took.
type deploymentsOutage struct {
	mu sync.Mutex
	// recorded is whether the stretch holds a record above DEBUG.
	recorded bool
	calls    callOutage
}

// failed takes ERR, a report's failure, and answers what it says and whether
// it is recorded above DEBUG: when it is news, and no mere absence.
func (o *deploymentsOutage) failed(err error) (end callEnd, record bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	end, news := o.calls.judge(err)
	record = news && end != daemonAbsent
	o.recorded = o.recorded || record
	return end, record
}

// taken ends the stretch, answering whether it held a record above DEBUG.
func (o *deploymentsOutage) taken() (recorded bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	recorded = o.recorded
	o.recorded, o.calls = false, callOutage{}
	return recorded
}

func newHostReports(host watcherhost.Host, log dlog.Logger) hostReports {
	return hostReports{host: host, log: log, deployments: &deploymentsOutage{}, intakes: &callOutage{}}
}

var (
	_ prwatch.DeploymentSink    = hostReports{}
	_ prwatch.CommentSink       = hostReports{}
	_ slackwatch.IntakeCreator  = hostReports{}
	_ slackwatch.LinksPublisher = hostReports{}
)

// SetGithubDeployments reports every owned pull request standing in a GitHub
// merge queue, whole. The next owned poll reports the whole set again after a
// failure. That poll comes every few seconds, so until a report is taken each
// cause is recorded once and is DEBUG after: a fault at ERROR, and one reset, a
// daemon leaving, at INFO. A report no daemon was up to take is DEBUG alone:
// the absence itself is recorded once, by the hotspot follow (hotspotOutage).
func (r hostReports) SetGithubDeployments(ctx context.Context, deployments []prwatch.GithubDeployment) {
	req := &watcherv1.ReportGithubDeploymentsRequest{}
	for _, d := range deployments {
		req.Deployments = append(req.Deployments, &watcherv1.ReportGithubDeploymentsEntry{
			Owner: &watcherv1.Workspace{Id: string(d.Workspace)}, PullRequest: prwatch.RefProto(d.PullRequest),
			Place: uint32(d.Place), Total: uint32(d.Total), QueuedAt: timestamppb.New(d.QueuedAt)})
	}
	bounded, cancel := clock.System{}.WithTimeout(ctx, reportBound)
	defer cancel()
	_, err := r.host.ReportGithubDeployments(bounded, req)
	if err == nil {
		if r.deployments.taken() {
			r.log.Info(opReports, "the daemon takes the owned pull requests standing in a GitHub merge queue again", dlog.Context{"deployments": len(deployments)})
		}
		return
	}
	if ctx.Err() != nil {
		// The service is stopping, which ended the call.
		return
	}
	fields := dlog.Context{"deployments": len(deployments), "cause": err.Error()}
	switch end, record := r.deployments.failed(err); {
	case end == daemonAbsent:
		r.log.Debug(opReports, "no daemon is up to take the owned pull requests standing in a GitHub merge queue; the next poll reports them again", fields)
	case !record:
		r.log.Debug(opReports, "still could not report the owned pull requests standing in a GitHub merge queue; the next poll reports them again", fields)
	case end == daemonLeft:
		r.log.Info(opReports, "the daemon closed the connection before it took the owned pull requests standing in a GitHub merge queue; the next poll reports them again", fields)
	default:
		r.log.Error(opReports, "could not report the owned pull requests standing in a GitHub merge queue; the next poll reports them again", fields)
	}
}

// Ended reports that WS's followed PR merged or closed. The request id is the
// end itself, so a report repeated after a restart acts once.
func (r hostReports) Ended(ctx context.Context, ws ids.WorkspaceID, pr watcherstore.PullRequestKey, merged bool) error {
	req := &watcherv1.ReportPullRequestEndedRequest{Workspace: &watcherv1.Workspace{Id: string(ws)}, PullRequest: prwatch.RefProto(pr),
		End: &watcherv1.ReportPullRequestEndedRequest_Closed{Closed: &watcherv1.ReportPullRequestEndedClosed{}}}
	how := "closed"
	if merged {
		how = "merged"
		req.End = &watcherv1.ReportPullRequestEndedRequest_Merged{Merged: &watcherv1.ReportPullRequestEndedMerged{}}
	}
	req.Request = watcherhost.RequestID("pull-request-ended", string(ws), pr.String(), how)
	ctx, cancel := clock.System{}.WithTimeout(ctx, reportBound)
	defer cancel()
	if _, err := r.host.ReportPullRequestEnded(ctx, req); err != nil {
		return fmt.Errorf("report the end of %s's %s: %w", ws, pr, err)
	}
	return nil
}

// LinksRedrawn reports that WS's links' badges changed.
func (r hostReports) LinksRedrawn(ctx context.Context, ws ids.WorkspaceID) error {
	ctx, cancel := clock.System{}.WithTimeout(ctx, reportBound)
	defer cancel()
	if _, err := r.host.ReportLinksChanged(ctx, &watcherv1.ReportLinksChangedRequest{Workspaces: []*watcherv1.Workspace{{Id: string(ws)}}}); err != nil {
		return fmt.Errorf("report %s's links changed: %w", ws, err)
	}
	return nil
}

// RepublishLinks reports that WS's links' badges changed
// (slackwatch.LinksPublisher).
func (r hostReports) RepublishLinks(ctx context.Context, ws ids.WorkspaceID) error {
	return r.LinksRedrawn(ctx, ws)
}

// Commented reports one comment someone other than the user wrote on WS's
// followed pull request, which raises its desktop banner. A failure is
// recorded; the banner is not raised.
func (r hostReports) Commented(ws ids.WorkspaceID, author, comment string) {
	ctx, cancel := clock.System{}.WithTimeout(context.Background(), reportBound)
	defer cancel()
	if _, err := r.host.ReportComments(ctx, &watcherv1.ReportCommentsRequest{Workspace: &watcherv1.Workspace{Id: string(ws)},
		Comments: []*watcherv1.ReportCommentsComment{{Author: author, Markdown: comment}}}); err != nil {
		r.log.Error(opReports, "could not report a comment for its desktop banner; the banner is not raised", dlog.Context{dlog.KeyWorkspaceID: string(ws), "author": author, "cause": err.Error()})
	}
}

// intakeBound bounds one asking for an intake, which makes a worktree and
// starts a session before it answers. It is the bound of the same create made
// for a card's question (workspace.DefaultCardQuestionBound), from the same
// records: 113 creates between 2026-12-21 and 2026-12-24, median 10.7s and
// slowest 99.1s on an ordinary host, and up to five and a half minutes on a busy
// one. The daemon finishes a create it admitted whatever becomes of its request,
// so one that fires leaves the intake owed, and the next asking is answered
// what the create made (slackwatch.Watcher.AskOwedIntakes).
const intakeBound = 12 * time.Minute

// CreateSlackIntake asks the daemon for a fired binding's intake. The
// request id is the intake's name, unique per trigger, so a request repeated
// after a restart answers the workspace the first one made. It answers the
// errors slackwatch.IntakeCreator names. One reset is a daemon leaving; a
// second in a row is a fault (callOutage).
func (r hostReports) CreateSlackIntake(ctx context.Context, req slackwatch.IntakeRequest) error {
	ctx, cancel := clock.System{}.WithTimeout(ctx, intakeBound)
	defer cancel()
	resp, err := r.host.CreateIntake(ctx, &watcherv1.CreateIntakeRequest{Request: watcherhost.RequestID("slack-intake", req.Name),
		Repository: &watcherv1.Repository{Id: req.RepoID}, Name: req.Name, Brief: req.Brief, Values: req.Values})
	if err != nil {
		if end, _ := r.intakes.judge(err); end != daemonFault || standdown.AnsweredHostCall(err) {
			return fmt.Errorf("create the intake %s: %w: %w", req.Name, slackwatch.ErrDaemonAway, err)
		}
		return fmt.Errorf("create the intake %s: %w", req.Name, err)
	}
	*r.intakes = callOutage{}
	switch cause := resp.GetError().GetCause().(type) {
	case nil:
		if resp.GetSuccess() == nil {
			return fmt.Errorf("create the intake %s: the daemon's answer names no outcome", req.Name)
		}
		return nil
	case *watcherv1.CreateIntakeError_UnknownRepository:
		return fmt.Errorf("create the intake %s: %w", req.Name, slackwatch.ErrUnknownRepository)
	case *watcherv1.CreateIntakeError_InvalidName:
		return fmt.Errorf("create the intake %s: %w: %s", req.Name, slackwatch.ErrIntakeRefused, cause.InvalidName.GetDetail())
	default:
		return fmt.Errorf("create the intake %s: the daemon refused it as %T, which this build does not know", req.Name, cause)
	}
}

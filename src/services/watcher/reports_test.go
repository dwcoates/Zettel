package main

import (
	"context"
	"errors"
	"slices"
	"syscall"
	"testing"
	"time"
	"zettel/shared/standdown"

	"google.golang.org/protobuf/proto"

	watcherv1 "zettel/proto/watcher/v1"

	"zettel/services/watcher/internal/prwatch"
	"zettel/services/watcher/internal/slackwatch"
	"zettel/services/watcher/internal/watcherhost"
	"zettel/services/watcher/internal/watcherhost/watcherhosttest"
	"zettel/services/watcher/internal/watcherrpc"
	"zettel/services/watcher/internal/watcherstore"
	"zettel/shared/dlog"
)

var testPR = watcherstore.PullRequestKey{Owner: "o", Repo: "r", Number: 7}

func reports() (hostReports, *watcherhosttest.Host, *dlog.TestLogger) {
	host, log := &watcherhosttest.Host{}, dlog.NewTestLogger()
	return newHostReports(host, log), host, log
}

func TestEndedReportsTheEndUnderAnIDOfTheEndItself(t *testing.T) {
	for _, merged := range []bool{true, false} {
		t.Run(map[bool]string{true: "merged", false: "closed"}[merged], func(t *testing.T) {
			// Arrange
			r, host, _ := reports()

			// Act
			err := r.Ended(context.Background(), "w1", testPR, merged)

			// Assert
			if err != nil || len(host.Ended) != 1 {
				t.Fatalf("Ended = %v, reported %d", err, len(host.Ended))
			}
			got := host.Ended[0]
			how := map[bool]string{true: "merged", false: "closed"}[merged]
			if (got.GetMerged() != nil) != merged || (got.GetClosed() != nil) == merged || got.GetWorkspace().GetId() != "w1" ||
				!proto.Equal(got.GetRequest(), watcherhost.RequestID("pull-request-ended", "w1", testPR.String(), how)) {
				t.Fatalf("reported %v", got)
			}
		})
	}
}

func TestEndedAnswersTheDaemonsFailure(t *testing.T) {
	// Arrange
	r, host, _ := reports()
	host.EndedErr = errors.New("down")

	// Act
	err := r.Ended(context.Background(), "w1", testPR, true)

	// Assert
	if !errors.Is(err, host.EndedErr) {
		t.Fatalf("Ended = %v, want the daemon's failure", err)
	}
}

func TestLinksReportsNameTheWorkspace(t *testing.T) {
	// Arrange
	r, host, _ := reports()

	// Act
	err1 := r.LinksRedrawn(context.Background(), "w1")
	err2 := r.RepublishLinks(context.Background(), "w2")
	host.LinksErr = errors.New("down")
	err3 := r.LinksRedrawn(context.Background(), "w3")

	// Assert
	if err1 != nil || err2 != nil || !errors.Is(err3, host.LinksErr) || len(host.Links) != 3 || host.Links[0] != "w1" || host.Links[1] != "w2" {
		t.Fatalf("errs %v %v %v, links %v", err1, err2, err3, host.Links)
	}
}

func TestSetGithubDeploymentsReportsTheWholeSet(t *testing.T) {
	// Arrange
	r, host, _ := reports()
	at := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

	// Act
	r.SetGithubDeployments(context.Background(), []prwatch.GithubDeployment{{Workspace: "w1", PullRequest: testPR, Place: 1, Total: 2, QueuedAt: at}})

	// Assert
	if len(host.Deployments) != 1 || len(host.Deployments[0].GetDeployments()) != 1 {
		t.Fatalf("reported %v", host.Deployments)
	}
	d := host.Deployments[0].GetDeployments()[0]
	if d.GetOwner().GetId() != "w1" || d.GetPlace() != 1 || d.GetTotal() != 2 || !d.GetQueuedAt().AsTime().Equal(at) || d.GetPullRequest().GetNumber() != 7 {
		t.Fatalf("deployment = %v", d)
	}
}

func TestCommentedReportsTheComment(t *testing.T) {
	// Arrange
	r, host, _ := reports()

	// Act
	r.Commented("w1", "alice", "hi")

	// Assert
	if len(host.Comments) != 1 || host.Comments[0].GetComments()[0].GetAuthor() != "alice" || host.Comments[0].GetWorkspace().GetId() != "w1" {
		t.Fatalf("reported %v", host.Comments)
	}
}

func TestCreateSlackIntakeAsksUnderAnIDOfItsName(t *testing.T) {
	// Arrange
	r, host, _ := reports()

	// Act
	err := r.CreateSlackIntake(context.Background(), slackwatch.IntakeRequest{Name: "ack-1", RepoID: "r1", Brief: "slack-intake", Values: map[string]string{"k": "v"}})

	// Assert
	if err != nil || len(host.Intakes) != 1 {
		t.Fatalf("CreateSlackIntake = %v, asked %d", err, len(host.Intakes))
	}
	got := host.Intakes[0]
	if got.GetName() != "ack-1" || got.GetRepository().GetId() != "r1" || got.GetValues()["k"] != "v" || !proto.Equal(got.GetRequest(), watcherhost.RequestID("slack-intake", "ack-1")) {
		t.Fatalf("asked %v", got)
	}
}

// deadlineHost records how long each asking for an intake is given.
type deadlineHost struct {
	watcherhost.Host
	given time.Duration
}

func (h *deadlineHost) CreateIntake(ctx context.Context, req *watcherv1.CreateIntakeRequest) (*watcherv1.CreateIntakeResponse, error) {
	if at, ok := ctx.Deadline(); ok {
		h.given = time.Until(at)
	}
	return h.Host.CreateIntake(ctx, req)
}

func TestCreateSlackIntakeIsGivenACreatesOwnBound(t *testing.T) {
	// Arrange
	r, inner, _ := reports()
	host := &deadlineHost{Host: inner}
	r.host = host

	// Act
	err := r.CreateSlackIntake(context.Background(), slackwatch.IntakeRequest{Name: "ack-1", RepoID: "r1", Brief: "slack-intake"})

	// Assert: more than any other report's bound, and never unbounded.
	if err != nil || host.given <= reportBound || host.given > intakeBound {
		t.Fatalf("CreateSlackIntake = %v, given %v; want up to %v", err, host.given, intakeBound)
	}
}

func TestCreateSlackIntakeFailures(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *watcherhosttest.Host)
		want    error
	}{
		{name: "an unknown repository", arrange: func(h *watcherhosttest.Host) { h.UnknownRepository = true }, want: slackwatch.ErrUnknownRepository},
		{name: "a name no workspace can have", arrange: func(h *watcherhosttest.Host) { h.InvalidIntakeName = true }, want: slackwatch.ErrIntakeRefused},
		{name: "no daemon up", arrange: func(h *watcherhosttest.Host) { h.IntakeErr = onPort(1, syscall.ECONNREFUSED) }, want: slackwatch.ErrDaemonAway},
		{name: "a daemon that left", arrange: func(h *watcherhosttest.Host) { h.IntakeErr = onPort(1, syscall.ECONNRESET) }, want: slackwatch.ErrDaemonAway},
		{name: "a daemon standing down", arrange: func(h *watcherhosttest.Host) { h.IntakeErr = standdown.HostCall(errors.New("handing over")) }, want: slackwatch.ErrDaemonAway},
		{name: "a daemon that does not answer", arrange: func(h *watcherhosttest.Host) { h.IntakeErr = errors.New("down") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, host, _ := reports()
			tt.arrange(host)

			// Act
			err := r.CreateSlackIntake(context.Background(), slackwatch.IntakeRequest{Name: "ack-1", RepoID: "r1"})

			// Assert
			if err == nil {
				t.Fatal("CreateSlackIntake answered no failure")
			}
			for _, named := range []error{slackwatch.ErrUnknownRepository, slackwatch.ErrIntakeRefused, slackwatch.ErrDaemonAway} {
				if errors.Is(err, named) != (named == tt.want) {
					t.Fatalf("CreateSlackIntake = %v, want %v", err, tt.want)
				}
			}
		})
	}
}

func TestAFailedDrawReportIsRecorded(t *testing.T) {
	tests := []struct {
		name    string
		act     func(r hostReports)
		message string
	}{
		{name: "deployments", act: func(r hostReports) { r.SetGithubDeployments(context.Background(), nil) },
			message: "could not report the owned pull requests standing in a GitHub merge queue; the next poll reports them again"},
		{name: "a comment", act: func(r hostReports) { r.Commented("w1", "alice", "hi") },
			message: "could not report a comment for its desktop banner; the banner is not raised"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			r := newHostReports(&watcherhosttest.Host{DrawErr: errors.New("down")}, log)

			// Act
			tt.act(r)

			// Assert
			if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opReports, Message: tt.message}); !ok {
				t.Fatalf("records = %+v, want %q", log.Records(), tt.message)
			}
		})
	}
}

func TestDeploymentsNoDaemonIsUpToTakeAreNoError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	r := newHostReports(&watcherhosttest.Host{DrawErr: watcherrpc.ErrNoDaemon}, log)

	// Act
	r.SetGithubDeployments(context.Background(), nil)

	// Assert
	recs := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Operation: opReports})
	if len(recs) != 1 || recs[0].Level != "debug" || recs[0].Context["cause"] != watcherrpc.ErrNoDaemon.Error() {
		t.Fatalf("records = %+v, want one DEBUG naming the absent daemon", recs)
	}
}

func TestDeploymentsThatCannotBeReportedAreRecordedOncePerCauseAndStretch(t *testing.T) {
	down, garbled := errors.New("down"), errors.New("garbled")
	tests := []struct {
		name string
		// answers are the daemon's to each report in turn, nil for one taken.
		answers []error
		want    []string
	}{
		{name: "one cause", answers: []error{down, down, nil, nil, down}, want: []string{"error", "debug", "info", "error"}},
		{name: "a second cause in the stretch", answers: []error{down, garbled, down}, want: []string{"error", "error", "debug"}},
		{name: "a cause after an absence", answers: []error{absentErr, down, absentErr, down}, want: []string{"debug", "error", "debug", "debug"}},
		{name: "a stretch of absence alone ends unrecorded", answers: []error{absentErr, nil}, want: []string{"debug"}},
		{name: "a daemon leaving, then resetting on", answers: []error{onPort(1, syscall.ECONNRESET), onPort(2, syscall.ECONNRESET), onPort(3, syscall.ECONNRESET), nil},
			want: []string{"info", "error", "debug", "info"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log, host := dlog.NewTestLogger(), &watcherhosttest.Host{}
			r := newHostReports(host, log)

			// Act
			for _, err := range tt.answers {
				host.DrawErr = err
				r.SetGithubDeployments(context.Background(), nil)
			}

			// Assert
			var levels []string
			for _, rec := range dlog.FilterRecords(log.Records(), dlog.RecordQuery{Operation: opReports}) {
				levels = append(levels, rec.Level)
			}
			if !slices.Equal(levels, tt.want) {
				t.Fatalf("levels = %v, want %v", levels, tt.want)
			}
		})
	}
}

func TestDeploymentsReportedAsTheServiceStopsAreNotRecorded(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	r := newHostReports(&watcherhosttest.Host{DrawErr: context.Canceled}, log)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	r.SetGithubDeployments(ctx, nil)

	// Assert
	if recs := log.Records(); len(recs) != 0 {
		t.Fatalf("records = %+v, want none", recs)
	}
}

func TestDeploymentsPastTheReportsBoundAreRecorded(t *testing.T) {
	// Arrange: the call ends on its own bound while the service runs on.
	log := dlog.NewTestLogger()
	r := newHostReports(&watcherhosttest.Host{DrawErr: context.DeadlineExceeded}, log)

	// Act
	r.SetGithubDeployments(context.Background(), nil)

	// Assert
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: opReports}); !ok {
		t.Fatalf("records = %+v, want the bound's end at ERROR", log.Records())
	}
}

func TestASecondResetInARowIsAFaultUntilADaemonAnswers(t *testing.T) {
	// Arrange
	r, host, _ := reports()
	ask := func(fail error) error {
		host.IntakeErr = fail
		return r.CreateSlackIntake(context.Background(), slackwatch.IntakeRequest{Name: "ack-1", RepoID: "r1"})
	}

	// Act
	first := ask(onPort(1, syscall.ECONNRESET))
	second := ask(onPort(2, syscall.ECONNRESET))
	answered := ask(nil)
	after := ask(onPort(3, syscall.ECONNRESET))

	// Assert
	if !errors.Is(first, slackwatch.ErrDaemonAway) || second == nil || errors.Is(second, slackwatch.ErrDaemonAway) || answered != nil || !errors.Is(after, slackwatch.ErrDaemonAway) {
		t.Fatalf("resets answered %v, %v, then %v, %v", first, second, answered, after)
	}
}

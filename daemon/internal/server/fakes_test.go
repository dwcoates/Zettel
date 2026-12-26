package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/hostapi"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/metricsapi"
	"zettel/daemon/internal/networkapi"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/displaystate"
	"zettel/daemon/internal/state/faultstate"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/noticestate"
	"zettel/daemon/internal/state/onscreenstate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/viewapi"
	"zettel/daemon/internal/workspaceapi"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	rmv1 "zettel/proto/resourcemanager/v1"
	shimv1 "zettel/proto/shim/v1"
	testrunv1 "zettel/proto/testrun/v1"
	watcherv1 "zettel/proto/watcher/v1"
	"zettel/proto/watcher/v1/watcherv1connect"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/briefprompt/briefprompttest"
	"zettel/daemon/internal/classifierupdate"
	"zettel/daemon/internal/commandcatalog"
	"zettel/daemon/internal/creategate"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/features"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/h2cclient"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lifecycleconfig"
	"zettel/daemon/internal/loginrpc"
	"zettel/daemon/internal/metricsquery"
	"zettel/daemon/internal/opentabs"
	"zettel/daemon/internal/pageheld"
	"zettel/daemon/internal/popuprelay"
	"zettel/daemon/internal/procmetrics"
	"zettel/daemon/internal/promptstage"
	"zettel/daemon/internal/publish"
	"zettel/daemon/internal/resourcesclient"
	"zettel/daemon/internal/restarttiming"
	"zettel/daemon/internal/restarttiming/restarttimingtest"
	"zettel/daemon/internal/stallbeat"
	"zettel/daemon/internal/streamslot"
	"zettel/daemon/internal/subagentmaker"
	"zettel/daemon/internal/testcases"
	"zettel/daemon/internal/turnlatch"
	"zettel/daemon/internal/unconfigured/unconfiguredtest"
	"zettel/daemon/internal/vendorspend"
)

// The test doubles. Every fake EMBEDS its interface, so a method the test never
// wires panics loudly the moment a handler reaches for it rather than answering
// a zero value that would make a broken handler look correct.

// testWorkspaceID is the workspace every fixture registers.
const testWorkspaceID = ids.WorkspaceID("ws-1")

// testWorkspaceDir is that workspace's registry directory.
const testWorkspaceDir = "/tmp/zettel-test-workspace"

// fakeSurfaces answers one logger for everything and records client records.
type fakeSurfaces struct {
	dlog.Surfaces
	clientRecords []dlog.ClientRecord
	// centralRecords are the records filed with CentralClientLog (the webhost's).
	centralRecords []dlog.ClientRecord
	workspaceErr   error
	workspace      dlog.Logger
	// global, when set, is the global sink, so a test can assert on what the
	// daemon-wide logger recorded rather than discarding it.
	global dlog.Logger
}

// surfacesInto is the surfaces whose daemon-wide and workspace sinks are both
// log: the one place that pairing is spelled.
func surfacesInto(log dlog.Logger) *fakeSurfaces {
	return &fakeSurfaces{global: log, workspace: log}
}

// logsInto wires a harness's daemon-wide and workspace records into log.
func logsInto(log dlog.Logger) option {
	return func(deps *Deps) { deps.Log = surfacesInto(log) }
}

func TestLogsIntoRecordsBothSinks(t *testing.T) {
	tests := []struct {
		name string
		sink func(dlog.Surfaces) (dlog.Logger, error)
	}{
		{name: "the daemon-wide sink", sink: func(s dlog.Surfaces) (dlog.Logger, error) { return s.Global(), nil }},
		{name: "a workspace's sink", sink: func(s dlog.Surfaces) (dlog.Logger, error) { return s.Workspace("/any") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			var deps Deps
			logsInto(log)(&deps)

			// Act
			sink, err := tt.sink(deps.Log)
			if err != nil {
				t.Fatalf("sink: %v", err)
			}
			sink.Info("test.logs_into", "written", nil)

			// Assert
			if _, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Operation: "test.logs_into"}); !found {
				t.Fatalf("records = %+v, want the one written", log.Records())
			}
		})
	}
}

func (f *fakeSurfaces) Global() dlog.Logger {
	if f.global != nil {
		return f.global
	}
	return dlog.Nowhere()
}

func (f *fakeSurfaces) Workspace(string) (dlog.Logger, error) {
	if f.workspaceErr != nil {
		return nil, f.workspaceErr
	}
	if f.workspace != nil {
		return f.workspace, nil
	}
	return dlog.Nowhere(), nil
}

// WorkspaceOrCentral implements dlog.Surfaces: the workspace's logger when it
// resolves, and the global one — naming the workspace — when it does not.
func (f *fakeSurfaces) WorkspaceOrCentral(dir string) dlog.Logger {
	log, err := f.Workspace(dir)
	if err != nil {
		return f.Global().With(dlog.Context{dlog.KeyUnroutableWorkspace: dir})
	}
	return log
}

func (f *fakeSurfaces) ClientLog(_ string, rec dlog.ClientRecord) error {
	f.clientRecords = append(f.clientRecords, rec)
	return nil
}

func (f *fakeSurfaces) CentralClientLog(rec dlog.ClientRecord) error {
	f.centralRecords = append(f.centralRecords, rec)
	return nil
}

// fakeDB answers the registry lookups the handlers make.
type fakeDB struct {
	// workspaceLinks is each workspace's stored links (WorkspaceLinks);
	// workspaceLinksErr fails the read.
	workspaceLinks    map[ids.WorkspaceID][]linkstate.WorkspaceLink
	workspaceLinksErr error
	// turnCloses are the turns with a recorded close (TurnCloses);
	// turnClosesErr fails the read.
	turnCloses    map[ids.TurnID]promptstate.RecordedClose
	turnClosesErr error
	// bypass is each workspace's queue-bypass standing, and bypassErr fails
	// its read.
	bypass map[ids.WorkspaceID]sessionstate.QueueBypass
	// bypassReads is every workspace QueueBypass was asked about, in order.
	bypassReads []ids.WorkspaceID
	bypassErr   error

	// claimed is every key an earlier try claimed, and claimedErr fails the
	// read of one.
	claimed    map[handOffKey]bool
	claimedErr error

	// prOwners is each pull request's owner PullRequestOwnerOf answers, and
	// prOwnerErr fails that read.
	prOwners   map[linkstate.PullRequestKey]linkstate.PullRequestOwner
	prOwnerErr error
	// runOutputs is each merge run's stored test output, by workspace and the
	// run's row, and runOutputErr fails its read.
	runOutputs   map[ids.WorkspaceID]map[string]*frontendv1.FeedMergeTestsRunPaintedOutput
	runOutputErr error
	State
	// subscribed records every workspace subscription; replacesSub,
	// subscribeErr, endsSub and unsubscribeErr answer them.
	subscribed     []noticestate.WorkspaceSubscription
	replacesSub    bool
	subscribeErr   error
	unsubscribed   [][2]ids.WorkspaceID
	endsSub        bool
	unsubscribeErr error
	workspaces     map[ids.WorkspaceID]workspacestate.Workspace
	// descendsErr fails DescendsFrom.
	descendsErr  error
	repositories []workspacestate.Repository
	// spaceWithin records the repository each SpaceLeadHeadsNamed read was
	// within, nil for none.
	spaceWithin []*ids.RepoID
	// listRepositoriesErr fails the repository read, which the slice cannot.
	listRepositoriesErr error
	// readRegistryErr fails the registry snapshot (ReadRegistry).
	readRegistryErr error
	// testCases is each workspace's recorded test cases; recordCasesErr,
	// testCasesErr and forgetCasesErr fail their write, read and forgetting.
	testCases      map[ids.WorkspaceID][]*testrunv1.TestSelection
	recordCasesErr error
	testCasesErr   error
	forgetCasesErr error
	// listWorkspacesErr fails ListWorkspaces.
	listWorkspacesErr error
	// headsErr fails WorkspaceHeadsAt and WorkspaceHeadsNamed.
	headsErr error
	// summaries are the stored workspace summaries ListWorkspaceSummaries
	// answers; summariesErr fails that read.
	summaries    map[ids.WorkspaceID]workspacestate.WorkspaceSummary
	summariesErr error
	// titles are the stored vendor titles ListVendorTitles answers;
	// titlesErr fails that read.
	titles    map[ids.WorkspaceID]string
	titlesErr error
	drainPut  []deploystate.DrainSchedule
	// feedScalePut records every persisted feed text zoom; feedScalePutErr
	// fails the write; feedScaleRead is what FeedTextScale answers (0 means the
	// default).
	feedScalePut    []float64
	feedScalePutErr error
	feedScaleRead   float64
	// sidebarScalePut records every persisted sidebar text zoom;
	// sidebarScalePutErr fails the write.
	sidebarScalePut    []float64
	sidebarScalePutErr error
	// sessions are the durable session records, by workspace.
	sessions map[ids.WorkspaceID]sessionstate.Session
	// sessionErr fails every session read.
	sessionErr error
	// turnStarts are the recorded turn starts TurnStarts answers;
	// turnStartsErr fails that read.
	turnStarts    []promptstate.TurnStart
	turnStartsErr error
	// folds are the folded production children FoldedChildren answers, each
	// mapped to its survivor; foldsErr fails that read.
	folds    map[ids.WorkspaceID]ids.WorkspaceID
	foldsErr error
	// creationJobs are the creation jobs CreationJob answers, by workspace;
	// creationJobErr fails every creation-job read.
	creationJobs   map[ids.WorkspaceID]workspacestate.CreationJob
	creationJobErr error
	// leases are the occupancy leases in force, by workspace.
	leases map[ids.WorkspaceID]sessionstate.Lease
	// leaseErr fails every lease read.
	leaseErr error
	// workspaceErr fails every registry read, standing in for the closed
	// state client an exiting daemon leaves behind.
	workspaceErr error
	// workspaceErrs fails Workspace for the one workspace each names.
	workspaceErrs map[ids.WorkspaceID]error
	// workspaceReadErrs fails Workspace once per entry, in order, before any
	// other answer: the seam for a record that goes away between two reads.
	workspaceReadErrs []error
	// rowErr fails the whole-row read (Workspace) and never the head
	// (WorkspaceHead): the seam for a handler's own whole-row read failing
	// after its request resolved.
	rowErr error
	// turnStarted answers Turn's start by turn; turnStartedErr fails every
	// read instead (state.ErrNotFound for a turn the workspace never recorded).
	turnStarted    map[ids.TurnID]time.Time
	turnStartedErr error
	// openTurns is what OpenTurns answers; openTurnsErr fails the read.
	openTurns    []promptstate.Turn
	openTurnsErr error
	// workspaceEntered, when set, is closed as the first registry read
	// begins, and that read then waits for workspaceRelease: the seam a test
	// holds a read in flight on.
	workspaceEntered chan struct{}
	workspaceRelease chan struct{}
	// headReads and rowReads count the WorkspaceHead and Workspace reads.
	headReads, rowReads atomic.Int64
	// footerPanels is every footer panel recorded, footerPanelErr failing the
	// read of one and setFooterPanelErr the write.
	footerPanels                      map[ids.WorkspaceID]displaystate.FooterPanel
	footerPanelErr, setFooterPanelErr error
}

func (f *fakeDB) FooterPanel(_ context.Context, id ids.WorkspaceID) (displaystate.FooterPanel, error) {
	return f.footerPanels[id], f.footerPanelErr
}

func (f *fakeDB) SetFooterPanel(_ context.Context, id ids.WorkspaceID, panel displaystate.FooterPanel) error {
	if f.setFooterPanelErr != nil {
		return f.setFooterPanelErr
	}
	if f.footerPanels == nil {
		f.footerPanels = map[ids.WorkspaceID]displaystate.FooterPanel{}
	}
	f.footerPanels[id] = panel
	return nil
}

func (f *fakeDB) Session(_ context.Context, id ids.WorkspaceID) (sessionstate.Session, bool, error) {
	if f.sessionErr != nil {
		return sessionstate.Session{}, false, f.sessionErr
	}
	session, ok := f.sessions[id]
	return session, ok, nil
}

// Sessions answers every seeded session, by workspace, or sessionErr.
func (f *fakeDB) Sessions(context.Context) ([]sessionstate.Session, error) {
	if f.sessionErr != nil {
		return nil, f.sessionErr
	}
	out := make([]sessionstate.Session, 0, len(f.sessions))
	for _, session := range f.sessions {
		out = append(out, session)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Workspace < out[j].Workspace })
	return out, nil
}

// TurnStarts answers the seeded turn starts, or turnStartsErr.
func (f *fakeDB) TurnStarts(context.Context) ([]promptstate.TurnStart, error) {
	if f.turnStartsErr != nil {
		return nil, f.turnStartsErr
	}
	return f.turnStarts, nil
}

func (f *fakeDB) FoldedChildren(context.Context) (map[ids.WorkspaceID]ids.WorkspaceID, error) {
	if f.foldsErr != nil {
		return nil, f.foldsErr
	}
	return f.folds, nil
}

func (f *fakeDB) CreationJob(_ context.Context, id ids.WorkspaceID) (workspacestate.CreationJob, bool, error) {
	if f.creationJobErr != nil {
		return workspacestate.CreationJob{}, false, f.creationJobErr
	}
	job, ok := f.creationJobs[id]
	return job, ok, nil
}

func (f *fakeDB) Lease(_ context.Context, id ids.WorkspaceID) (sessionstate.Lease, bool, error) {
	if f.leaseErr != nil {
		return sessionstate.Lease{}, false, f.leaseErr
	}
	lease, ok := f.leases[id]
	return lease, ok, nil
}

func (f *fakeDB) PullRequestOwnerOf(_ context.Context, pr linkstate.PullRequestKey) (linkstate.PullRequestOwner, bool, error) {
	if f.prOwnerErr != nil {
		return linkstate.PullRequestOwner{}, false, f.prOwnerErr
	}
	owner, ok := f.prOwners[pr]
	return owner, ok, nil
}

// WorkspaceHead answers the head of what Workspace answers, through every one
// of Workspace's seams.
func (f *fakeDB) WorkspaceHead(ctx context.Context, id ids.WorkspaceID) (workspacestate.WorkspaceHead, error) {
	f.headReads.Add(1)
	record, err := f.workspace(ctx, id)
	if err != nil {
		return workspacestate.WorkspaceHead{}, err
	}
	return record.Head(), nil
}

// DescendsFrom walks the fake's recorded parents upward from ws, answering
// descendsErr when it is set.
func (f *fakeDB) DescendsFrom(_ context.Context, ws, ancestor ids.WorkspaceID) (bool, error) {
	if f.descendsErr != nil {
		return false, f.descendsErr
	}
	for at := ws; ; {
		if at == ancestor {
			return true, nil
		}
		record, ok := f.workspaces[at]
		if !ok {
			return false, state.ErrNotFound
		}
		if record.Parent == nil {
			return false, nil
		}
		at = *record.Parent
	}
}

func (f *fakeDB) Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	f.rowReads.Add(1)
	if f.rowErr != nil {
		return workspacestate.Workspace{}, f.rowErr
	}
	return f.workspace(ctx, id)
}

// workspace is the one answer Workspace and WorkspaceHead share.
func (f *fakeDB) workspace(_ context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	if f.workspaceEntered != nil {
		close(f.workspaceEntered)
		f.workspaceEntered = nil
		<-f.workspaceRelease
	}
	if len(f.workspaceReadErrs) > 0 {
		err := f.workspaceReadErrs[0]
		f.workspaceReadErrs = f.workspaceReadErrs[1:]
		if err != nil {
			return workspacestate.Workspace{}, err
		}
	}
	if f.workspaceErr != nil {
		return workspacestate.Workspace{}, f.workspaceErr
	}
	if err := f.workspaceErrs[id]; err != nil {
		return workspacestate.Workspace{}, err
	}
	record, ok := f.workspaces[id]
	if !ok {
		return workspacestate.Workspace{}, state.ErrNotFound
	}
	return record, nil
}

func (f *fakeDB) RecordTestCases(_ context.Context, id ids.WorkspaceID, cases []*testrunv1.TestSelection, _ int64) error {
	if f.recordCasesErr != nil {
		return f.recordCasesErr
	}
	if f.testCases == nil {
		f.testCases = map[ids.WorkspaceID][]*testrunv1.TestSelection{}
	}
	f.testCases[id] = testcases.Add(f.testCases[id], cases)
	return nil
}

func (f *fakeDB) TestCasesOf(_ context.Context, id ids.WorkspaceID) ([]*testrunv1.TestSelection, error) {
	return f.testCases[id], f.testCasesErr
}

func (f *fakeDB) ForgetTestCases(_ context.Context, id ids.WorkspaceID, cases []*testrunv1.TestSelection) (int, error) {
	if f.forgetCasesErr != nil {
		return 0, f.forgetCasesErr
	}
	before := len(f.testCases[id])
	f.testCases[id] = slices.DeleteFunc(f.testCases[id], func(had *testrunv1.TestSelection) bool {
		return slices.ContainsFunc(cases, func(c *testrunv1.TestSelection) bool { return testcases.Key(had) == testcases.Key(c) })
	})
	return before - len(f.testCases[id]), nil
}

func (f *fakeDB) TurnCloses(context.Context, ids.WorkspaceID, []ids.TurnID) (map[ids.TurnID]promptstate.RecordedClose, error) {
	return f.turnCloses, f.turnClosesErr
}

func (f *fakeDB) ListRepositories(context.Context) ([]workspacestate.Repository, error) {
	if f.listRepositoriesErr != nil {
		return nil, f.listRepositoriesErr
	}
	return f.repositories, nil
}

// ReadRegistry answers the seeded workspaces and repositories as one
// snapshot, failing with readRegistryErr. It reads the seeds directly, never
// through ListWorkspaces or ListRepositories, so a caller that reads only the
// snapshot is untouched by those reads' failures.
func (f *fakeDB) ReadRegistry(context.Context) (workspacestate.Registry, error) {
	if f.readRegistryErr != nil {
		return workspacestate.Registry{}, f.readRegistryErr
	}
	out := workspacestate.Registry{Repositories: f.repositories}
	for _, ws := range f.workspaces {
		out.Workspaces = append(out.Workspaces, ws)
	}
	return out, nil
}

// MergeTestsRunOutput answers the seeded output of a merge's run.
func (f *fakeDB) MergeTestsRunOutput(_ context.Context, ws ids.WorkspaceID, row string) (*frontendv1.FeedMergeTestsRunPaintedOutput, bool, error) {
	if f.runOutputErr != nil {
		return nil, false, f.runOutputErr
	}
	output, found := f.runOutputs[ws][row]
	return output, found, nil
}

// Turn answers the turn with its seeded start time, or turnStartedErr when
// set (e.g. state.ErrNotFound for a turn the workspace never recorded).
func (f *fakeDB) Turn(_ context.Context, ws ids.WorkspaceID, turn ids.TurnID) (promptstate.Turn, error) {
	if f.turnStartedErr != nil {
		return promptstate.Turn{}, f.turnStartedErr
	}
	return promptstate.Turn{ID: turn, Workspace: ws, StartedAt: f.turnStarted[turn]}, nil
}

// OpenTurns answers the seeded open turns, or openTurnsErr when set.
func (f *fakeDB) OpenTurns(context.Context, ids.WorkspaceID) ([]promptstate.Turn, error) {
	return f.openTurns, f.openTurnsErr
}

func (f *fakeDB) PutDrainSchedule(_ context.Context, s deploystate.DrainSchedule) error {
	f.drainPut = append(f.drainPut, s)
	return nil
}

// PutFeedTextScale records each persisted feed text zoom, or fails when
// feedScalePutErr is set (the persistence-failure path).
func (f *fakeDB) PutFeedTextScale(_ context.Context, scale float64) error {
	if f.feedScalePutErr != nil {
		return f.feedScalePutErr
	}
	f.feedScalePut = append(f.feedScalePut, scale)
	return nil
}

// PutSidebarTextScale records each persisted sidebar text zoom, or fails
// when sidebarScalePutErr is set (the persistence-failure path).
func (f *fakeDB) PutSidebarTextScale(_ context.Context, scale float64) error {
	if f.sidebarScalePutErr != nil {
		return f.sidebarScalePutErr
	}
	f.sidebarScalePut = append(f.sidebarScalePut, scale)
	return nil
}

// FeedTextScale answers the seeded scale, defaulting to 1.0 like the real
// store's absent-row case.
func (f *fakeDB) FeedTextScale(context.Context) (float64, error) {
	if f.feedScaleRead == 0 {
		return displaystate.DefaultFeedTextScale, nil
	}
	return f.feedScaleRead, nil
}

// fakeOwnership answers a fixed serving standing.
type fakeOwnership struct {
	standing workspaceapi.Standing
	err      error
	// adoptErr fails AwaitAdopted alone.
	adoptErr error
}

func (f *fakeOwnership) Standing(context.Context, ids.WorkspaceID) (workspaceapi.Standing, error) {
	return f.standing, f.err
}

func (f *fakeOwnership) AwaitAdopted(context.Context, ids.WorkspaceID) (workspaceapi.Standing, error) {
	if f.adoptErr != nil {
		return f.standing, f.adoptErr
	}
	return f.standing, f.err
}

func (f *fakeOwnership) Created(ids.WorkspaceID) {}

// retargetCall is one Retarget the operation received.
type retargetCall struct {
	ws     ids.WorkspaceID
	parent string
	// keep is a retarget that leaves the parent as it stands.
	keep bool
	// landing is the explicit landing asked for: empty for the default,
	// "primary", or the workspace landed into.
	landing string
	// asker is the workspace whose agent asked, empty for the user.
	asker string
}

// fakeRetarget answers err and records each retarget.
type fakeRetarget struct {
	err   error
	calls []retargetCall
}

func (f *fakeRetarget) Retarget(_ context.Context, ws ids.WorkspaceID, retarget workspacestate.Retarget) error {
	call := retargetCall{ws: ws, keep: retarget.KeepParent, asker: string(ids.Optional(retarget.Asker))}
	if retarget.Parent != nil {
		call.parent = string(*retarget.Parent)
	}
	if retarget.Landing != nil {
		call.landing = "primary"
		if retarget.Landing.Into != nil {
			call.landing = string(*retarget.Landing.Into)
		}
	}
	f.calls = append(f.calls, call)
	return f.err
}

// AnswerColdGate records the request the handler handed it, and answers
// answerColdGateErr.
func (v *fakeVerbs) AnswerColdGate(_ context.Context, _ ids.WorkspaceID, answer *zettelv1.AnswerColdGateRequest) error {
	v.coldGateAnswers = append(v.coldGateAnswers, answer)
	return v.answerColdGateErr
}

// PassColdGate records the workspace whose gate the handler handed it, and
// answers passColdGateErr.
func (v *fakeVerbs) PassColdGate(_ context.Context, ws ids.WorkspaceID) error {
	v.passedColdGates = append(v.passedColdGates, ws)
	return v.passColdGateErr
}

// fakeVerbs answers whatever the test wired, and records the calls made.
type fakeVerbs struct {
	// filings records every FileIntoSpace, and fileErr fails it.
	filings []filedCall
	fileErr error
	// restatedProduction records every RestateProductionChecks, and
	// restateErr fails it.
	restatedProduction []mergeapi.RepositoryScope
	restateErr         error
	// catalogChecked records every model RequireCatalogModel checked, and
	// catalogErr refuses it.
	catalogChecked []string
	catalogErr     error
	// republished records every workspace RepublishLinks was asked to
	// republish, and republishErr fails it.
	republished  []ids.WorkspaceID
	republishErr error
	// follows answers every LinkFollowsOf.
	follows workspaceapi.LinkFollows
	WorkspaceVerbs
	// api answers the agent API's verbs.
	api agentAPI

	// externalOpens records every url OpenExternal was handed, in order;
	// externalOpenErr is what it answers.
	externalOpens   []string
	externalOpenErr error

	// coldGateAnswers records every AnswerColdGate request the handler handed
	// the verb, in order; answerColdGateErr is what it answers.
	coldGateAnswers   []*zettelv1.AnswerColdGateRequest
	answerColdGateErr error
	// passedColdGates records every workspace PassColdGate was handed, in
	// order; passColdGateErr is what it answers.
	passedColdGates []ids.WorkspaceID
	passColdGateErr error

	// createSpecs records every Create spec, in order.
	createSpecs []workspaceapi.CreateSpec
	// questionsBegun is the keys CardQuestionBegun answers of, and
	// questionBegunErr its failure.
	questionsBegun   map[string]bool
	questionBegunErr error
	// intakeQuestions records every AskAboutCard question, in order;
	// questionIntake is the intake workspace it answers, questionIntakeErr
	// its failure, and cardAddressee the workspace already addressing the
	// card, which it sends the question to instead when set.
	intakeQuestions   []fakeIntakeQuestion
	questionIntake    workspacestate.Workspace
	questionIntakeErr error
	cardAddressee     *workspacestate.Workspace
	// duringIntakeQuestion runs inside every AskAboutCard, under the context it
	// was given, and fails it with what it answers.
	duringIntakeQuestion func(ctx context.Context) error
	// beginQuestionErr fails BeginCardQuestion.
	beginQuestionErr error
	// intakeSpecs records every CreateIntake spec, in order.
	intakeSpecs []workspaceapi.IntakeSpec
	// createJoined, when set, makes EnterCreate answer a ticket that joined
	// that pending create; createHeld makes a ticket's run answer the create held
	// for the network under that ref.
	createJoined workspaceapi.PendingCreateID
	createHeld   workspaceapi.PendingCreateID
	// createTurnHeld makes a ticket's run answer the create held for its
	// requester's turn under this ref, telling its reporter.
	createTurnHeld workspaceapi.PendingCreateID
	// swaps records every Swap pair; swapErr is what it answers.
	swaps   [][2]ids.WorkspaceID
	swapErr error
	// moves records every Move pair; moveErr is what it answers.
	moves   [][2]ids.WorkspaceID
	moveErr error

	// editorOpens records every relayed open, a workspace file's path (and its
	// line, when one was asked) or a daemon file's; openInEditorErr is what
	// OpenInEditor answers.
	editorOpens     []string
	openInEditorErr error
	// feedLinkUnresolved and feedLinkErr are what OpenFeedLink answers.
	feedLinkUnresolved *workspaceapi.UnresolvedLink
	feedLinkErr        error
	// feedLinkReport is each OpenFeedLink call's report flag, in order.
	feedLinkReport []bool

	interruptOutcome workspaceapi.InterruptOutcome
	interruptErr     error
	interruptTarget  workspaceapi.InterruptTarget

	// idleRestart and idleRestartErr are what RestartWhenIdle answers;
	// restarts and idleRestarts count each restart verb asked.
	idleRestart    workspaceapi.IdleRestart
	idleRestartErr error
	restarts       int
	idleRestarts   int

	createTask    workspacestate.Task
	createTaskErr error
	// taskChanges records every UpdateTask change the handler resolved, and
	// updateTaskErr is what UpdateTask answers.
	taskChanges   []workspacestate.TaskChange
	updateTaskErr error

	selectErr error
	// selecting, when set, runs inside Select, as its render does.
	selecting func(ids.WorkspaceID)
	// selectEntered, when set, is closed as Select begins; Select then waits
	// for its caller to leave, answers that, and closes selectLeft.
	selectEntered chan struct{}
	selectLeft    chan struct{}

	// interactions records every interaction RecordInteraction was handed,
	// so the handler's own resolution is what a test asserts;
	// interactionErr is what it answers.
	interactions   []interactionCall
	interactionErr error

	// followed is handed the instant of every link RecordLinkFollowed was told
	// of, which follows the click's own answer, so a test receives it;
	// followErr, when set, is what it answers.
	followed  chan followedLink
	followErr func(ids.WorkspaceID) error
	// backloggedSets records every SetWorkspaceBacklogged the verb received;
	// setBackloggedErr is what it answers.
	backloggedSets   []backloggedSet
	disabledSets     []disabledSet
	setDisabledErr   error
	setBackloggedErr error
	// linkChanges records every links verb received, as "<verb> <args>";
	// linksErr is what each answers, and a success answers links.
	linkChanges []string
	links       []linkstate.WorkspaceLink
	linksErr    error
	// names records every name SetName received; setNameErr is what it
	// answers, and a success answers the name it received.
	names      []string
	setNameErr error
	// renamed is the move SetName answers, its name being the one asked.
	renamed workspaceapi.Renamed
	// summaries records every summary SetSummary received; setSummaryErr is
	// what it answers, and a success answers the summary it received.
	summaries     []workspacestate.WorkspaceSummary
	setSummaryErr error
	// activities records every activity SetActivity received;
	// setActivityErr is its refusal or failure.
	activities     []string
	setActivityErr error
	// opens and selects count every Open and Select the handlers made: the
	// two verbs that bring a workspace up.
	opens, selects atomic.Int32
	// lastSelectHistory is the workspaceapi.SelectionHistory the newest Select
	// was asked for, and lastSelectNarrows whether it narrowed the keys.
	lastSelectHistory atomic.Int32
	lastSelectNarrows atomic.Bool
	// lastSelectStartedAt is the switch instant the newest Select was
	// handed, nil for none; guarded by selectedMu.
	lastSelectStartedAt *time.Time
	// selected is every workspace Select was handed, in order.
	selectedMu sync.Mutex
	selected   []ids.WorkspaceID
	// createThread and createThreadErr answer CreateThread; threadQuestions
	// records each question it was handed.
	createThread    workspacestate.Workspace
	createThreadErr error
	threadQuestions []string
	// registerAllDirs records every dir list RegisterAll was handed, and
	// registerAllAnswers is what it answers.
	registerAllDirs    [][]string
	registerAllAnswers []workspaceapi.Registered
	// registerRecord is what a lone Register answers, or registerErr when
	// set.
	registerRecord workspacestate.Workspace
	registerErr    error
	// registerFacts are the facts the last lone Register was given.
	registerFacts workspacestate.RegisterFacts
	// registeredPaths records every RegisterRepository path the verb received;
	// registerRepositoryAnswer is what it answers, or registerRepositoryErr
	// when set.
	registeredPaths []string
	// forgetRepositoryCalls records every repository forget the verbs
	// received ("containing PATH" or "under DIR"); forgetRepositoryAnswer is
	// what they answer (its first entry for a `containing' forget), or
	// forgetRepositoryErr instead.
	forgetRepositoryCalls    []string
	forgetRepositoryAnswer   []workspaceapi.ForgottenRepository
	forgetRepositoryErr      error
	registerRepositoryAnswer workspaceapi.RegisteredRepository
	registerRepositoryErr    error
	// createdProjects records every CreateProject call, spelled
	// "<kind> <name>"; createProjectAnswer is what it answers, or
	// createProjectErr when set.
	createdProjects     []string
	createProjectAnswer workspaceapi.RegisteredRepository
	createProjectErr    error
	// arrangements records every ArrangeSidebar verb call, spelled
	// "<method> <args>", and arrangeErr is what each answers instead.
	arrangements []string
	arrangeErr   error
	// arrangement is what SidebarArrangement answers, arrangementErr its
	// failure instead.
	arrangement    []sidebarapi.ArrangedRepository
	arrangementErr error

	// sectionFolds records every sidebar view change
	// the handler resolved onto the verbs, and sectionFoldErr is what each of
	// those verbs answers instead.
	sectionFolds   []sectionFold
	sectionFoldErr error
	// sectionSizes records every SizeSections call's changes, and
	// sectionSizeErr is what each answers.
	sectionSizes   [][]viewstate.SectionHeightChange
	sectionSizeErr error
	finishErr      error
	// finishes is every Finish the handler made, in order.
	finishes       []fakeFinish
	forcedFinishes []fakeFinish
	openErr        error

	// openStages are replayed into whatever reporter the rpc armed, and
	// openProgress is the reporter itself so a test can assert its absence.
	openStages   []workspaceapi.OpenStage
	openProgress workspaceapi.OpenProgress
	// revertOpens counts every OpenToRevertMerge the handler made, and
	// revertErr is what each answers.
	revertOpens atomic.Int32
	revertErr   error

	// listTranscripts is what ListTranscripts answers, and
	// listTranscriptsErr the refusal it answers instead.
	listTranscripts    []*zettelv1.WorkspaceTranscript
	listTranscriptsErr error
	// bindStages are replayed into whatever reporter the bind rpc armed;
	// bindProgress is the reporter itself so a test can assert its absence,
	// bindID the conversation the server resolved onto the verb, and bindErr
	// the refusal the verb answers with.
	bindStages   []workspaceapi.BindStage
	bindProgress workspaceapi.BindProgress
	bindID       string
	bindErr      error

	setModel    string
	setModelErr error
	// setDefaultModel is the model the last SetDefaultModel named;
	// setDefaultModelErr fails it.
	setDefaultModel    string
	setDefaultModelErr error

	setEffort    conversationv1.AgentEffortLevel
	setEffortErr error

	// treeWrapAsks is every UpdateTreeWrapColumns width (nil is a clear),
	// treeWrapWorkspaces the workspace each was asked of, answered with
	// treeWrapErr.
	treeWrapAsks       []*uint32
	treeWrapWorkspaces []ids.WorkspaceID
	treeWrapErr        error

	// remoteChanges is every UpdateRemoteControlMode change, answered with
	// remoteOn and remoteErr.
	remoteChanges []sessionstate.RemoteControlChange
	// remoteWorkspaces is the workspace each of remoteChanges was asked of.
	remoteWorkspaces []ids.WorkspaceID
	remoteOn         bool
	remoteErr        error
	// bypassChanges and bypassContexts are every UpdateQueueBypassMode's
	// change and context, answered with bypassOn and bypassErr.
	bypassChanges  []workspaceapi.QueueBypassChange
	bypassContexts []workspaceapi.QueueBypassContext
	bypassOn       bool
	bypassErr      error

	// retries counts every RetryVendorError, answered with retryResponse and
	// retryErr.
	retries       int
	retryResponse *shimv1.RetryVendorErrorNowResponse
	retryErr      error

	// permissionAnswers and questionAnswers are every answer the
	// AnswerPermission and AnswerQuestion verbs were handed, in order;
	// answerPermissionErr and answerQuestionErr are what they answer.
	permissionAnswers   []*conversationv1.AgentAnswer
	questionAnswers     []*conversationv1.AgentAnswer
	answerPermissionErr error
	answerQuestionErr   error
	// draftEdits is every UpdateQuestionDraft call's ask and edit, in order;
	// draftErr is what it answers.
	draftEdits           []fakeServerDraftEdit
	draftErr             error
	setPermissionModeErr error
	// selectAccountDir is the root the last SelectAccount named; the answer
	// and the failure the fixture hands back sit beside it.
	selectAccountDir      string
	selectAccountLoggedIn bool
	selectAccountErr      error
	assignTaskErr         error

	// createRec is the workspace a Create returns on success; createErr, when
	// set, is the failure it returns instead.
	createRec workspacestate.Workspace
	createErr error
	// creationCatalog is what CreationCatalog answers; creationCatalogErr
	// fails it. creationCatalogDirs records each repository dir it was asked
	// about.
	creationCatalog    workspaceapi.CreationCatalog
	creationCatalogErr error
	// namingReports is every create prompt report, in order; readyNamingErr
	// fails an opening.
	namingReports       []string
	readyNamingErr      error
	creationCatalogDirs []string
	// createStages are the stages Create reports through spec.Progress, in
	// order, before it returns — so a test can drive the server's progress
	// relay without the real naming/worktree steps.
	createStages []workspaceapi.CreateStage
	// createEntered, when set, is closed once Create has been called and has
	// reported its stages; createRelease, when set, blocks Create until the
	// test closes it. Together they let a test cancel the accepting request
	// while Create is mid-flight and prove the work is detached from it.
	createEntered chan struct{}
	createRelease chan struct{}
	// createPanic, when set, is what a ticket's run panics with, as a create whose
	// invariant broke does once it is undone (workspaceapi.CreatePanicError).
	createPanic any

	// beginErr refuses a kill's or a nuke's fast half; teardownErr is what
	// its teardown answers. teardownRan, when set, receives the error of the
	// context each teardown ran under, read while it runs, after
	// teardownRelease (when set) is closed.
	beginErr    error
	teardownErr error
	// teardownWork, when set, is what each teardown does before it answers.
	teardownWork    func()
	teardownRan     chan error
	teardownRelease chan struct{}

	// rollBackReq records every RollBack request, whole, in order;
	// rollBackResult and rollBackErr answer it.
	rollBackReq    []workspaceapi.RollbackRequest
	rollBackResult workspaceapi.RollbackResult
	rollBackErr    error
}

// RollBack records the request and answers the scripted result or error.
func (f *fakeVerbs) RollBack(_ context.Context, _ ids.WorkspaceID, req workspaceapi.RollbackRequest) (workspaceapi.RollbackResult, error) {
	f.rollBackReq = append(f.rollBackReq, req)
	return f.rollBackResult, f.rollBackErr
}

// BeginKill answers the scripted fast half and a teardown that reports the
// context it ran under.
func (f *fakeVerbs) BeginKill(context.Context, ids.WorkspaceID) (workspaceapi.Teardown, error) {
	return f.begin()
}

func (f *fakeVerbs) begin() (workspaceapi.Teardown, error) {
	if f.beginErr != nil {
		return nil, f.beginErr
	}
	return func(ctx context.Context) error {
		if f.teardownRelease != nil {
			<-f.teardownRelease
		}
		if f.teardownRan != nil {
			f.teardownRan <- ctx.Err()
		}
		if f.teardownWork != nil {
			f.teardownWork()
		}
		return f.teardownErr
	}, nil
}

// Create records the spec, reports its scripted stages, optionally blocks until
// released, then returns success or the scripted failure. A cancelled context
// at the point of return is itself returned as the failure, so a test proves
// detachment by asserting Create still SUCCEEDED after the request was
// cancelled.
func (f *fakeVerbs) Create(ctx context.Context, spec workspaceapi.CreateSpec) (workspacestate.Workspace, error) {
	f.createSpecs = append(f.createSpecs, spec)
	for _, stage := range f.createStages {
		if spec.Progress != nil {
			spec.Progress.Stage(stage)
		}
	}
	if f.createEntered != nil {
		close(f.createEntered)
	}
	if f.createRelease != nil {
		<-f.createRelease
	}
	if err := ctx.Err(); err != nil {
		return workspacestate.Workspace{}, err
	}
	if f.createErr != nil {
		return workspacestate.Workspace{}, f.createErr
	}
	return f.createRec, nil
}

// CreationCatalog answers creationCatalog, or fails with creationCatalogErr.
func (f *fakeVerbs) CreationCatalog(_ context.Context, repoDir string) (workspaceapi.CreationCatalog, error) {
	f.creationCatalogDirs = append(f.creationCatalogDirs, repoDir)
	return f.creationCatalog, f.creationCatalogErr
}

// ReadyNaming records the report as "open PROMPT DIR", or fails with
// readyNamingErr.
func (f *fakeVerbs) ReadyNaming(repoDir, prompt string) error {
	f.namingReports = append(f.namingReports, "open "+prompt+" "+repoDir)
	return f.readyNamingErr
}

// UnreadyNaming records the report as "close PROMPT".
func (f *fakeVerbs) UnreadyNaming(prompt string) {
	f.namingReports = append(f.namingReports, "close "+prompt)
}

// EnterCreate answers a ticket for the spec, joined to createJoined when that
// names a pending create.
func (f *fakeVerbs) EnterCreate(spec workspaceapi.CreateSpec) *workspaceapi.CreateTicket {
	if f.createJoined != "" {
		return workspaceapi.NewCreateTicket(spec, f.createJoined, true, f.runCreate(spec))
	}
	return workspaceapi.NewCreateTicket(spec, "create-own", false, f.runCreate(spec))
}

// runCreate is the run of a ticket for SPEC (runEnteredCreate).
func (f *fakeVerbs) runCreate(spec workspaceapi.CreateSpec) func(context.Context) (workspacestate.Workspace, error) {
	return func(ctx context.Context) (workspacestate.Workspace, error) { return f.runEnteredCreate(ctx, spec) }
}

// runEnteredCreate runs SPEC through Create, or answers the create held for
// the network when createHeld names one, telling its reporter.
func (f *fakeVerbs) runEnteredCreate(ctx context.Context, spec workspaceapi.CreateSpec) (workspacestate.Workspace, error) {
	if f.createPanic != nil {
		panic(f.createPanic)
	}
	if f.createTurnHeld != "" {
		f.createSpecs = append(f.createSpecs, spec)
		if spec.Progress != nil {
			spec.Progress.WaitingForRequesterTurn(f.createTurnHeld)
		}
		return workspacestate.Workspace{}, &workspaceapi.RequesterTurnWaitError{ID: f.createTurnHeld, Requester: "ws-requester"}
	}
	if f.createHeld != "" {
		f.createSpecs = append(f.createSpecs, spec)
		if spec.Progress != nil {
			spec.Progress.WaitingForNetwork(f.createHeld)
		}
		return workspacestate.Workspace{}, &workspaceapi.NetworkWaitError{ID: f.createHeld, Evidence: networkapi.EvidenceFaultOpen}
	}
	return f.Create(ctx, spec)
}

// UpdateTreeWrapColumns records the width asked (nil is a clear) and answers
// treeWrapErr.
func (f *fakeVerbs) UpdateTreeWrapColumns(_ context.Context, ws ids.WorkspaceID, columns *uint32) error {
	f.treeWrapAsks = append(f.treeWrapAsks, columns)
	f.treeWrapWorkspaces = append(f.treeWrapWorkspaces, ws)
	return f.treeWrapErr
}

func (f *fakeVerbs) UpdateRemoteControlMode(_ context.Context, ws ids.WorkspaceID, change sessionstate.RemoteControlChange) (bool, error) {
	f.remoteChanges = append(f.remoteChanges, change)
	f.remoteWorkspaces = append(f.remoteWorkspaces, ws)
	return f.remoteOn, f.remoteErr
}

// RestateProductionChecks records the scope and answers restateErr.
func (f *fakeVerbs) RestateProductionChecks(_ context.Context, scope mergeapi.RepositoryScope) error {
	f.restatedProduction = append(f.restatedProduction, scope)
	return f.restateErr
}

func (f *fakeVerbs) UpdateQueueBypassMode(_ context.Context, _ ids.WorkspaceID, change workspaceapi.QueueBypassChange, bypassContext workspaceapi.QueueBypassContext) (bool, error) {
	f.bypassChanges = append(f.bypassChanges, change)
	f.bypassContexts = append(f.bypassContexts, bypassContext)
	return f.bypassOn, f.bypassErr
}

func (f *fakeVerbs) SetEffort(_ context.Context, _ ids.WorkspaceID, level conversationv1.AgentEffortLevel) error {
	f.setEffort = level
	return f.setEffortErr
}

func (f *fakeVerbs) RetryVendorError(_ context.Context, _ ids.WorkspaceID) (*shimv1.RetryVendorErrorNowResponse, error) {
	f.retries++
	return f.retryResponse, f.retryErr
}

func (f *fakeVerbs) RequireCatalogModel(_ context.Context, _ ids.WorkspaceID, model string) error {
	f.catalogChecked = append(f.catalogChecked, model)
	return f.catalogErr
}

func (f *fakeVerbs) SetModel(_ context.Context, _ ids.WorkspaceID, model string) error {
	f.setModel = model
	return f.setModelErr
}

// ApplyModel is the merge orchestrator's switch; no server rpc asks for it.
func (f *fakeVerbs) ApplyModel(_ context.Context, ws ids.WorkspaceID, _ string) error {
	return fmt.Errorf("fakeVerbs: the server applied a model on %s, which only the merge orchestrator does", ws)
}

// RestoreModel is the merge orchestrator's handback; no server rpc asks for it.
func (f *fakeVerbs) RestoreModel(_ context.Context, ws ids.WorkspaceID, _ string) error {
	return fmt.Errorf("fakeVerbs: the server restored a model on %s, which only the merge orchestrator does", ws)
}

func (f *fakeVerbs) SetDefaultModel(_ context.Context, _ ids.WorkspaceID, model string) error {
	f.setDefaultModel = model
	return f.setDefaultModelErr
}

// openStages records every stage the server's reporter relayed into the verb,
// so a test can assert the rpc armed a reporter (or deliberately did not).
func (f *fakeVerbs) Open(_ context.Context, _ ids.WorkspaceID, progress workspaceapi.OpenProgress) error {
	f.opens.Add(1)
	f.openProgress = progress
	for _, stage := range f.openStages {
		if progress != nil {
			progress.Stage(stage)
		}
	}
	return f.openErr
}

// OpenToRevertMerge counts the revert-merge opens the rpc routed here.
func (f *fakeVerbs) OpenToRevertMerge(context.Context, ids.WorkspaceID, workspaceapi.OpenProgress) error {
	f.revertOpens.Add(1)
	return f.revertErr
}

func (f *fakeVerbs) ListTranscripts(context.Context, ids.WorkspaceID) ([]*zettelv1.WorkspaceTranscript, error) {
	if f.listTranscriptsErr != nil {
		return nil, f.listTranscriptsErr
	}
	return f.listTranscripts, nil
}

// BindSession records the conversation the server resolved onto it and replays
// its scripted stages, so a test can drive the server's progress relay without
// a session fleet.
func (f *fakeVerbs) BindSession(_ context.Context, _ ids.WorkspaceID, vendorSessionID string, progress workspaceapi.BindProgress) error {
	f.bindID = vendorSessionID
	f.bindProgress = progress
	for _, stage := range f.bindStages {
		if progress != nil {
			progress.Stage(stage)
		}
	}
	return f.bindErr
}

func (f *fakeVerbs) SetPermissionMode(context.Context, ids.WorkspaceID, string) error {
	return f.setPermissionModeErr
}

func (f *fakeVerbs) SelectAccount(_ context.Context, _ ids.WorkspaceID, configDir string) (bool, error) {
	f.selectAccountDir = configDir
	return f.selectAccountLoggedIn, f.selectAccountErr
}

func (f *fakeVerbs) AssignTask(context.Context, ids.WorkspaceID, *ids.TaskID) error {
	return f.assignTaskErr
}

func (f *fakeVerbs) Restart(context.Context, ids.WorkspaceID) error {
	f.restarts++
	return nil
}

func (f *fakeVerbs) RestartWhenIdle(context.Context, ids.WorkspaceID) (workspaceapi.IdleRestart, error) {
	f.idleRestarts++
	return f.idleRestart, f.idleRestartErr
}

func (f *fakeVerbs) Interrupt(_ context.Context, _ ids.WorkspaceID, target workspaceapi.InterruptTarget, _ bool) (workspaceapi.InterruptOutcome, error) {
	f.interruptTarget = target
	return f.interruptOutcome, f.interruptErr
}

func (f *fakeVerbs) CreateThread(_ context.Context, question string) (workspacestate.Workspace, error) {
	f.threadQuestions = append(f.threadQuestions, question)
	return f.createThread, f.createThreadErr
}

func (f *fakeVerbs) CreateTask(context.Context, string) (workspacestate.Task, error) {
	return f.createTask, f.createTaskErr
}

func (f *fakeVerbs) Select(ctx context.Context, ws ids.WorkspaceID, sw workspaceapi.Switch) error {
	f.selects.Add(1)
	f.lastSelectHistory.Store(int32(sw.History))
	f.lastSelectNarrows.Store(sw.NarrowKeys)
	f.selectedMu.Lock()
	f.selected = append(f.selected, ws)
	f.lastSelectStartedAt = sw.StartedAt
	f.selectedMu.Unlock()
	if f.selecting != nil {
		f.selecting(ws)
	}
	if f.selectEntered != nil {
		close(f.selectEntered)
		<-ctx.Done()
		defer close(f.selectLeft)
		return fmt.Errorf("select: revive: %w", ctx.Err())
	}
	return f.selectErr
}

// backloggedSet is one SetBacklogged the verb received.
// disabledSet is one SetWorkspaceDisabled as the verb received it.
type disabledSet struct {
	ws       ids.WorkspaceID
	disabled bool
}

type backloggedSet struct {
	ws         ids.WorkspaceID
	backlogged bool
}

func (f *fakeVerbs) SetDisabled(_ context.Context, ws ids.WorkspaceID, disabled bool) error {
	f.disabledSets = append(f.disabledSets, disabledSet{ws: ws, disabled: disabled})
	return f.setDisabledErr
}

func (f *fakeVerbs) SetBacklogged(_ context.Context, ws ids.WorkspaceID, backlogged bool) error {
	f.backloggedSets = append(f.backloggedSets, backloggedSet{ws: ws, backlogged: backlogged})
	return f.setBackloggedErr
}

// linkChange records one links verb's call and answers the fake's links.
func (f *fakeVerbs) linkChange(change string) ([]linkstate.WorkspaceLink, error) {
	f.linkChanges = append(f.linkChanges, change)
	if f.linksErr != nil {
		return nil, f.linksErr
	}
	return f.links, nil
}

func (f *fakeVerbs) SetLink(_ context.Context, _ ids.WorkspaceID, url, label string, owned bool, announces string) ([]linkstate.WorkspaceLink, error) {
	ownership := "reference"
	if owned {
		ownership = "owned"
	}
	if announces != "" {
		ownership += " announcing " + announces
	}
	return f.linkChange("set " + url + " " + label + " " + ownership)
}

func (f *fakeVerbs) RemoveLink(_ context.Context, _ ids.WorkspaceID, url string) ([]linkstate.WorkspaceLink, error) {
	return f.linkChange("remove " + url)
}

func (f *fakeVerbs) ShowLinks(_ context.Context, _ ids.WorkspaceID, urls []string) ([]linkstate.WorkspaceLink, error) {
	return f.linkChange("show " + strings.Join(urls, ","))
}

func (f *fakeVerbs) ClearLinks(_ context.Context, _ ids.WorkspaceID) ([]linkstate.WorkspaceLink, error) {
	return f.linkChange("clear")
}

func (f *fakeVerbs) RelabelLinks(_ context.Context, _ ids.WorkspaceID, labels []linkstate.LinkLabel) ([]linkstate.WorkspaceLink, error) {
	named := make([]string, len(labels))
	for i, l := range labels {
		named[i] = l.URL + "=" + l.Label
	}
	return f.linkChange("relabel " + strings.Join(named, ","))
}

func (f *fakeVerbs) SetName(_ context.Context, _ ids.WorkspaceID, name string) (workspaceapi.Renamed, error) {
	f.names = append(f.names, name)
	if f.setNameErr != nil {
		return workspaceapi.Renamed{}, f.setNameErr
	}
	renamed := f.renamed
	renamed.Name = name
	return renamed, nil
}

func (f *fakeVerbs) SetSummary(_ context.Context, _ ids.WorkspaceID, summary workspacestate.WorkspaceSummary) (workspacestate.WorkspaceSummary, error) {
	f.summaries = append(f.summaries, summary)
	if f.setSummaryErr != nil {
		return workspacestate.WorkspaceSummary{}, f.setSummaryErr
	}
	return summary, nil
}

func (f *fakeVerbs) SetActivity(_ context.Context, _ ids.WorkspaceID, activity string) (string, error) {
	f.activities = append(f.activities, activity)
	if f.setActivityErr != nil {
		return "", f.setActivityErr
	}
	return activity, nil
}

// Register answers registerRecord, or registerErr when set.
func (f *fakeVerbs) Register(_ context.Context, _ string, facts workspacestate.RegisterFacts) (workspacestate.Workspace, error) {
	f.registerFacts = facts
	if f.registerErr != nil {
		return workspacestate.Workspace{}, f.registerErr
	}
	return f.registerRecord, nil
}

// RegisterAll answers registerAllAnswers, recording the dirs it was handed.
func (f *fakeVerbs) RegisterAll(_ context.Context, dirs []string) []workspaceapi.Registered {
	f.registerAllDirs = append(f.registerAllDirs, dirs)
	return f.registerAllAnswers
}

func (f *fakeVerbs) CreateProject(_ context.Context, name string, kind workspaceapi.ProjectKind) (workspaceapi.RegisteredRepository, error) {
	f.createdProjects = append(f.createdProjects, kind.String()+" "+name)
	if f.createProjectErr != nil {
		return workspaceapi.RegisteredRepository{}, f.createProjectErr
	}
	return f.createProjectAnswer, nil
}

func (f *fakeVerbs) RegisterRepository(_ context.Context, path string) (workspaceapi.RegisteredRepository, error) {
	f.registeredPaths = append(f.registeredPaths, path)
	if f.registerRepositoryErr != nil {
		return workspaceapi.RegisteredRepository{}, f.registerRepositoryErr
	}
	return f.registerRepositoryAnswer, nil
}

func (f *fakeVerbs) ForgetRepository(_ context.Context, path string) (workspaceapi.ForgottenRepository, error) {
	f.forgetRepositoryCalls = append(f.forgetRepositoryCalls, "containing "+path)
	if f.forgetRepositoryErr != nil {
		return workspaceapi.ForgottenRepository{}, f.forgetRepositoryErr
	}
	return f.forgetRepositoryAnswer[0], nil
}

func (f *fakeVerbs) ForgetRepositoriesUnder(_ context.Context, dir string) ([]workspaceapi.ForgottenRepository, error) {
	f.forgetRepositoryCalls = append(f.forgetRepositoryCalls, "under "+dir)
	if f.forgetRepositoryErr != nil {
		return nil, f.forgetRepositoryErr
	}
	return f.forgetRepositoryAnswer, nil
}

func (f *fakeVerbs) UpdateTask(_ context.Context, _ ids.TaskID, change workspacestate.TaskChange) error {
	f.taskChanges = append(f.taskChanges, change)
	return f.updateTaskErr
}

func (f *fakeVerbs) RecordInteraction(_ context.Context, ws ids.WorkspaceID, kind workspaceapi.Interaction) error {
	f.interactions = append(f.interactions, interactionCall{ws: ws, kind: kind})
	return f.interactionErr
}

func (f *fakeVerbs) RecordLinkFollowed(_ context.Context, ws ids.WorkspaceID, at time.Time) error {
	f.followed <- followedLink{ws: ws, at: at}
	if f.followErr == nil {
		return nil
	}
	return f.followErr(ws)
}

// followedLink is one followed link the fake verbs were told of.
type followedLink struct {
	ws ids.WorkspaceID
	at time.Time
}

// interactionCall is one interaction the fake verbs took.
type interactionCall struct {
	ws   ids.WorkspaceID
	kind workspaceapi.Interaction
}

// agentAPI is what the fake verbs answer, and record, for the agent API's
// verbs.
type agentAPI struct {
	status    *zettelv1.WorkspaceStatus
	statusErr error
	// selfFinishes records every FinishSelf's outcome; finishesLater and
	// selfFinishWaits are what each answers, and finishSelfErr refuses it.
	selfFinishes    []fakeSelfFinish
	finishesLater   bool
	finishSelfErr   error
	selfFinishWaits *workspaceapi.FinishWaits
	// standingFinishes records every FinishStanding; standingWaits is what
	// each answers it waits on, and standingErr refuses it.
	standingFinishes []fakeFinish
	standingWaits    *workspaceapi.FinishWaits
	standingErr      error
	// withdrawals records every WithdrawFinishRequest; withdrawn is what each
	// answers, and withdrawErr fails it.
	withdrawals []fakeWithdrawal
	withdrawn   bool
	withdrawErr error
	oneShots    []fakeOneShot
	directive   string
	oneShotErr  error
	awaits      []fakeAwait
	awaitErr    error
	takeBacks   []fakeTakeBack
	takeBackErr error
	// tookBack is what a take-back answers: whether it cleared a mark.
	tookBack bool
	// rosterPublishes is one entry per RepublishRoster asked for: how many
	// prompts had been handed on then.
	rosterPublishes []int
	// prompts, when set, is read at each take-back, so a test can tell
	// whether the take-back came before the prompt was handed on.
	prompts *fakePrompts
}

// fakeWithdrawal is one WithdrawFinishRequest the fake verbs were asked for.
type fakeWithdrawal struct {
	ws ids.WorkspaceID
	by workspaceapi.FinishWithdrawal
	// submitsBefore is how many prompts had been handed on when it was asked
	// for, -1 when the test wired no prompts.
	submitsBefore int
}

// fakeTakeBack is one TakeBackOneShot the fake verbs were asked for.
type fakeTakeBack struct {
	ws ids.WorkspaceID
	by workspaceapi.OneShotTakeBack
	// send is the idempotency key of the prompt that took it back.
	send string
	// submitsBefore is how many prompts had been handed on when it was asked
	// for, -1 when the test wired no prompts.
	submitsBefore int
}

// fakeOneShot is one SetOneShot the fake verbs were asked for.
type fakeOneShot struct {
	ws      ids.WorkspaceID
	asker   *ids.WorkspaceID
	oneShot bool
}

// fakeAwait is one SetCorrespondence the fake verbs were asked for.
type fakeAwait struct {
	ws      ids.WorkspaceID
	asker   *ids.WorkspaceID
	awaited *ids.WorkspaceID
}

func (f *fakeVerbs) Status(context.Context, ids.WorkspaceID) (*zettelv1.WorkspaceStatus, error) {
	return f.api.status, f.api.statusErr
}

// fakeFinish is one Finish or FinishStanding the fake verbs were asked for.
type fakeFinish struct {
	ws       ids.WorkspaceID
	by       workspacestate.FinishCause
	outcome  workspacestate.FinishOutcome
	children workspacestate.ChildrenPolicy
}

// fakeSelfFinish is one FinishSelf the fake verbs were asked for.
type fakeSelfFinish struct {
	ws       ids.WorkspaceID
	outcome  workspacestate.FinishOutcome
	children workspacestate.ChildrenPolicy
}

func (f *fakeVerbs) FinishSelf(_ context.Context, ws ids.WorkspaceID, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) (bool, *workspaceapi.FinishWaits, error) {
	f.api.selfFinishes = append(f.api.selfFinishes, fakeSelfFinish{ws: ws, outcome: outcome, children: children})
	return f.api.finishesLater, f.api.selfFinishWaits, f.api.finishSelfErr
}

func (f *fakeVerbs) FinishStanding(_ context.Context, ws ids.WorkspaceID, by workspacestate.FinishCause, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) (*workspaceapi.FinishWaits, error) {
	f.api.standingFinishes = append(f.api.standingFinishes, fakeFinish{ws: ws, by: by, outcome: outcome, children: children})
	return f.api.standingWaits, f.api.standingErr
}

func (f *fakeVerbs) WithdrawFinishRequest(_ context.Context, ws ids.WorkspaceID, by workspaceapi.FinishWithdrawal) (bool, error) {
	f.api.withdrawals = append(f.api.withdrawals, fakeWithdrawal{ws: ws, by: by, submitsBefore: f.promptsHandedOn()})
	return f.api.withdrawn, f.api.withdrawErr
}

func (f *fakeVerbs) SetOneShot(_ context.Context, ws ids.WorkspaceID, asker *ids.WorkspaceID, oneShot bool) (string, error) {
	f.api.oneShots = append(f.api.oneShots, fakeOneShot{ws: ws, asker: asker, oneShot: oneShot})
	if oneShot {
		return f.api.directive, f.api.oneShotErr
	}
	return "", f.api.oneShotErr
}

func (f *fakeVerbs) TakeBackOneShot(_ context.Context, ws ids.WorkspaceID, by workspaceapi.OneShotTakeBack, send string) (bool, error) {
	f.api.takeBacks = append(f.api.takeBacks, fakeTakeBack{ws: ws, by: by, send: send, submitsBefore: f.promptsHandedOn()})
	return f.api.tookBack, f.api.takeBackErr
}

func (f *fakeVerbs) RepublishRoster(ctx context.Context, _ string) error {
	if ctx.Err() == nil {
		f.api.rosterPublishes = append(f.api.rosterPublishes, f.promptsHandedOn())
	}
	return ctx.Err()
}

// promptsHandedOn is how many prompts the wired fake prompts had handed on,
// -1 when the test wired none.
func (f *fakeVerbs) promptsHandedOn() int {
	if f.api.prompts == nil {
		return -1
	}
	return f.api.prompts.submits
}

func (f *fakeVerbs) SetCorrespondence(_ context.Context, ws ids.WorkspaceID, asker, awaited *ids.WorkspaceID) error {
	f.api.awaits = append(f.api.awaits, fakeAwait{ws: ws, asker: asker, awaited: awaited})
	return f.api.awaitErr
}

func (f *fakeVerbs) Finish(_ context.Context, ws ids.WorkspaceID, by workspacestate.FinishCause, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) error {
	f.finishes = append(f.finishes, fakeFinish{ws: ws, by: by, outcome: outcome, children: children})
	return f.finishErr
}

func (f *fakeVerbs) FinishForced(_ context.Context, ws ids.WorkspaceID, outcome workspacestate.FinishOutcome, children workspacestate.ChildrenPolicy) error {
	f.forcedFinishes = append(f.forcedFinishes, fakeFinish{ws: ws, by: workspacestate.FinishByUser, outcome: outcome, children: children})
	return f.finishErr
}

func (f *fakeVerbs) AnswerPermission(_ context.Context, _ ids.WorkspaceID, answer *conversationv1.AgentAnswer) error {
	f.permissionAnswers = append(f.permissionAnswers, answer)
	return f.answerPermissionErr
}

func (f *fakeVerbs) AnswerQuestion(_ context.Context, _ ids.WorkspaceID, answer *conversationv1.AgentAnswer) error {
	f.questionAnswers = append(f.questionAnswers, answer)
	return f.answerQuestionErr
}

// fakeServerDraftEdit is one UpdateQuestionDraft call.
type fakeServerDraftEdit struct {
	ask  string
	edit viewapi.QuestionEdit
}

func (f *fakeVerbs) UpdateQuestionDraft(_ context.Context, _ ids.WorkspaceID, ask string, edit viewapi.QuestionEdit) error {
	f.draftEdits = append(f.draftEdits, fakeServerDraftEdit{ask: ask, edit: edit})
	return f.draftErr
}

// fakePrompts answers one submission outcome and records the said it was
// handed, so a reply-to-a-past-response test can assert the daemon prepended
// the referenced response before delivery.
type fakePrompts struct {
	PromptHandler
	outcome  promptapi.Outcome
	err      error
	lastSaid *conversationv1.UserSaid
	// lastKey is the idempotency key the last submission was handed with.
	lastKey string
	// lastDelivery is the delivery the last submission was handed with.
	lastDelivery promptstate.Delivery
	// lastOrigin is the origin the last submission was handed with.
	lastOrigin conversationv1.PromptOrigin
	// lastSentBy is the sender the last submission was handed with.
	lastSentBy *ids.WorkspaceID
	// lastWorkspace is the workspace the last submission was handed to.
	lastWorkspace ids.WorkspaceID
	// submits counts the submissions.
	submits int
	// lastRedrive is whether the last submission was marked a re-drive.
	lastRedrive bool
	// earlierTry is what EarlierTry answers of every key.
	earlierTry error
	// laps are the stages every submission's timer is lapped through, as the
	// handler and its queue do.
	laps []promptstage.Stage
	// handOffs are the keys handed off and TAKEN, by workspace and key;
	// another hand-off of one answers ErrDuplicateSubmission, as the durable
	// claim does. handOffErr answers every hand-off without running it.
	handOffs   map[handOffKey]bool
	handOffErr error
	// onHandOff, when set, runs as a hand-off claims its key.
	onHandOff func(key string)
	// threadSubmissions records every SubmitThreadQuestion.
	threadSubmissions []threadSubmission
}

// handOffKey is one workspace's idempotency key.
type handOffKey struct {
	ws  ids.WorkspaceID
	key string
}

// EarlierTry answers earlierTry, and a duplicate for a key already handed off.
func (f *fakePrompts) EarlierTry(_ context.Context, ws ids.WorkspaceID, key string) error {
	if f.handOffs[handOffKey{ws, key}] {
		return promptapi.ErrDuplicateSubmission
	}
	return f.earlierTry
}

// HandOff runs SEND unless its key was already taken, and records it taken.
func (f *fakePrompts) HandOff(_ context.Context, ws ids.WorkspaceID, key string, send func() (bool, error)) error {
	if f.handOffErr != nil {
		return f.handOffErr
	}
	if f.onHandOff != nil {
		f.onHandOff(key)
	}
	k := handOffKey{ws, key}
	if f.handOffs[k] {
		return promptapi.ErrDuplicateSubmission
	}
	taken, err := send()
	if taken && err == nil {
		if f.handOffs == nil {
			f.handOffs = map[handOffKey]bool{}
		}
		f.handOffs[k] = true
	}
	return err
}

// threadSubmission is one SubmitThreadQuestion the handler made.
type threadSubmission struct {
	ws     ids.WorkspaceID
	said   *conversationv1.UserSaid
	key    string
	origin conversationv1.PromptOrigin
	ask    *promptstate.ThreadAsk
}

// lap laps ctx's stage timer through every scripted stage.
func (f *fakePrompts) lap(ctx context.Context) {
	stages, _ := promptapi.TakeStages(ctx)
	for _, stage := range f.laps {
		stages.Lap(stage)
	}
}

// fakeStages records every prompt stage observed, by name.
type fakeStages struct {
	mu  sync.Mutex
	got []promptstage.Stage
}

func (f *fakeStages) ObservePromptStage(stage promptstage.Stage, _ time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, stage)
}

// observed answers every stage observed so far, in order.
func (f *fakeStages) observed() []promptstage.Stage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]promptstage.Stage(nil), f.got...)
}

func (f *fakePrompts) SubmitThreadQuestion(ctx context.Context, ws ids.WorkspaceID, said *conversationv1.UserSaid, key string, origin conversationv1.PromptOrigin, ask *promptstate.ThreadAsk) (promptapi.Outcome, error) {
	f.threadSubmissions = append(f.threadSubmissions, threadSubmission{ws, said, key, origin, ask})
	f.lap(ctx)
	return f.outcome, f.err
}

func (f *fakePrompts) Submit(ctx context.Context, ws ids.WorkspaceID, said *conversationv1.UserSaid, key string, origin conversationv1.PromptOrigin, sentBy *ids.WorkspaceID, delivery promptstate.Delivery, _ *feedid.Ref) (promptapi.Outcome, error) {
	f.lastWorkspace = ws
	f.lastKey = key
	f.lastSaid = said
	f.lastSentBy = sentBy
	f.lastDelivery = delivery
	f.lastOrigin = origin
	f.lastRedrive = promptapi.IsRedrive(ctx)
	f.submits++
	f.lap(ctx)
	return f.outcome, f.err
}

// fakeTurns is Deps.AwaitTurnEnd: it answers each awaited turn's close, once
// the test lets it. A test that must observe what stands while the await is
// open sets entered and release: the await signals entered, then blocks on
// release.
type fakeTurns struct {
	// closes is how every awaited turn ends.
	closes promptstate.TurnClose
	// err fails every await.
	err error
	// entered, when set, is signalled once an await is standing.
	entered chan struct{}
	// release, when set, is what an await blocks on after entering.
	release chan struct{}
	// awaited records every (workspace, turn) awaited.
	awaited []ids.TurnID
}

func (f *fakeTurns) await(_ context.Context, _ ids.WorkspaceID, turn ids.TurnID) (promptstate.TurnClose, error) {
	f.awaited = append(f.awaited, turn)
	if f.entered != nil {
		f.entered <- struct{}{}
	}
	if f.release != nil {
		<-f.release
	}
	return f.closes, f.err
}

// fakeQueue answers the three held-prompt verbs and the edit's steps.
type fakeQueue struct {
	PromptQueue
	releaseErr error
	dropErr    error
	released   []ids.TurnID
	dropped    []ids.TurnID
	// typedIn is every workspace a composer edit was told of, in order;
	// typedMu guards it, since the calls come off the handlers' goroutines.
	typedMu sync.Mutex
	typedIn []ids.WorkspaceID

	// beginErr, commitErr and cancelErr answer the edit's three steps.
	beginErr  error
	commitErr error
	cancelErr error
	// editorLive is what the begin's editor probe answered.
	editorLive []bool
	// committed is every commit's new content, in order.
	committed []*conversationv1.UserSaid
	// cancelled is every cancelled turn, in order.
	cancelled []ids.TurnID
	// editorGone is every workspace whose editor left, in order; the host
	// stream's own goroutine writes it, so goneMu guards it.
	goneMu     sync.Mutex
	editorGone []ids.WorkspaceID
	// edit is the standing edit Editing answers, nil when none stands.
	edit *promptapi.Edit
	// foldErr answers a fold; folds records every fold's two turns, in order.
	foldErr error
	folds   [][2]ids.TurnID

	// heldSince is what HeldSince answers; heldSinceErr fails the read.
	// heldSinceCalls records every `since` HeldSince was asked with, in
	// order, so a test can assert the far-future sentinel for a turn the DB
	// never recorded.
	heldSince      []ids.TurnID
	heldSinceErr   error
	heldSinceCalls []time.Time

	// rollBackErr is RollBack's scripted refusal, answered WITHOUT calling
	// perform — mirroring the real queue's ErrHoldsChanged contract, where a
	// queue that changed since planning refuses before anything runs.
	// rollBackCalls records every call's since and drop, in order.
	rollBackErr   error
	rollBackCalls []rollBackCall

	// heldRolledBack, heldRollBackOK and heldRollBackErr are what
	// RollBackHeld answers; heldRollBackCalls counts its calls.
	heldRolledBack    promptstate.HeldPrompt
	heldRollBackOK    bool
	heldRollBackErr   error
	heldRollBackCalls int
}

func (q *fakeQueue) ComposerEdited(ws ids.WorkspaceID) {
	q.typedMu.Lock()
	defer q.typedMu.Unlock()
	q.typedIn = append(q.typedIn, ws)
}

// rollBackCall is one fakeQueue.RollBack call's since and drop.
type rollBackCall struct {
	Since time.Time
	Drop  []ids.TurnID
}

func (f *fakeQueue) Fold(_ context.Context, _ ids.WorkspaceID, turn, above ids.TurnID) error {
	f.folds = append(f.folds, [2]ids.TurnID{turn, above})
	return f.foldErr
}

func (f *fakeQueue) BeginEdit(_ context.Context, _ ids.WorkspaceID, _ ids.TurnID, editor promptapi.EditorProbe) error {
	f.editorLive = append(f.editorLive, editor())
	return f.beginErr
}

func (f *fakeQueue) CommitEdit(_ context.Context, _ ids.WorkspaceID, _ ids.TurnID, said *conversationv1.UserSaid) error {
	f.committed = append(f.committed, said)
	return f.commitErr
}

func (f *fakeQueue) CancelEdit(_ context.Context, _ ids.WorkspaceID, turn ids.TurnID) error {
	f.cancelled = append(f.cancelled, turn)
	return f.cancelErr
}

func (f *fakeQueue) EditorGone(ws ids.WorkspaceID) {
	f.goneMu.Lock()
	defer f.goneMu.Unlock()
	f.editorGone = append(f.editorGone, ws)
}

// editorsGone answers every workspace whose editor left, in order.
func (f *fakeQueue) editorsGone() []ids.WorkspaceID {
	f.goneMu.Lock()
	defer f.goneMu.Unlock()
	return append([]ids.WorkspaceID(nil), f.editorGone...)
}

func (f *fakeQueue) Editing(ids.WorkspaceID) (promptapi.Edit, bool) {
	if f.edit == nil {
		return promptapi.Edit{}, false
	}
	return *f.edit, true
}

func (f *fakeQueue) Release(_ context.Context, _ ids.WorkspaceID, turn ids.TurnID) error {
	f.released = append(f.released, turn)
	return f.releaseErr
}

func (f *fakeQueue) Drop(_ context.Context, _ ids.WorkspaceID, turn ids.TurnID) error {
	f.dropped = append(f.dropped, turn)
	return f.dropErr
}

// HeldSince records the asked `since` and answers the seeded held turns.
func (f *fakeQueue) HeldSince(_ context.Context, _ ids.WorkspaceID, since time.Time) ([]ids.TurnID, error) {
	f.heldSinceCalls = append(f.heldSinceCalls, since)
	if f.heldSinceErr != nil {
		return nil, f.heldSinceErr
	}
	return f.heldSince, nil
}

// RollBack records the call and, absent a scripted refusal, invokes perform
// exactly as the real queue does when nothing refuses the rollback.
func (f *fakeQueue) RollBack(ctx context.Context, _ ids.WorkspaceID, since time.Time, drop []ids.TurnID, perform func(context.Context) error) error {
	f.rollBackCalls = append(f.rollBackCalls, rollBackCall{Since: since, Drop: drop})
	if f.rollBackErr != nil {
		return f.rollBackErr
	}
	return perform(ctx)
}

// RollBackHeld counts the call and answers the scripted held prompt.
func (f *fakeQueue) RollBackHeld(context.Context, ids.WorkspaceID) (promptstate.HeldPrompt, bool, error) {
	f.heldRollBackCalls++
	return f.heldRolledBack, f.heldRollBackOK, f.heldRollBackErr
}

// fakeMerge answers the orchestrator's four server-facing verbs.
type fakeMerge struct {
	// productionDecisions and folds are every DecideProduction and
	// FoldProduction asked; productionMade answers a dispatch and
	// productionErr fails either.
	productionDecisions []mergeapi.ProductionDecisionRequest
	// productionApproved is every DispatchApprovedProduction asked; it
	// answers productionMade and productionErr as a decision does.
	productionApproved []mergeapi.ProductionDecisionRequest
	// productionRunScopes is every RunProduction asked; it answers
	// productionRunLead and productionRunErr.
	productionRunScopes []mergeapi.RepositoryScope
	productionRunLead   ids.WorkspaceID
	productionRunErr    error
	folds               [][3]ids.WorkspaceID
	productionMade      []workspacestate.Workspace
	productionErr       error
	// releasedEscalations is every ReleaseEscalation asked, and
	// escalationReleaseErr what each answers.
	releasedEscalations  []mergeapi.RepositoryScope
	escalationReleaseErr error
	// contextChanges is every SetContextOptimization asked with its scope, and
	// contextErr what each answers.
	contextChanges []fakeContextChange
	contextErr     error
	// batchCalls is every batching verb asked, in words, and batchErr what each
	// answers.
	batchCalls []string
	batchErr   error
	// productionPauseScopes and productionResumeScopes are every pause and
	// resume asked; productionPaused answers a pause and productionPauseErr
	// fails either.
	productionPauseScopes  []mergeapi.RepositoryScope
	productionResumeScopes []mergeapi.RepositoryScope
	productionPaused       mergeapi.ProductionPaused
	productionPauseErr     error
	MergeQueue
	// entered is every run put under the test service's hold; enterErr refuses
	// them, and restarts cuts each as a restart of the service does.
	entered  []string
	enterErr error
	restarts chan struct{}
	// observedRuns is every ObserveTestRun asked; observing, when set,
	// receives each as it is asked.
	observedRuns []fakeObservedRun
	// works answers MergeWorksIn, which worksErr fails.
	works     bool
	worksErr  error
	observing chan fakeObservedRun
	// landings answers Landings, which landingsErr fails; landingsAsked is
	// every window asked for.
	landings mergeapi.LandingsWindow
	// summaries answer Summary, which summaryErr fails; summaryScopes is every
	// scope it was asked.
	summaries     []mergeapi.SummaryFacts
	summaryErr    error
	summaryScopes []*mergeapi.RepositoryScope
	landingsErr   error
	landingsAsked []fakeLandingsAsk
	// directReports is every RecordDirectLanding, answered directPath or
	// directErr.
	directReports []mergeapi.DirectLanding
	directPath    mergestate.LandingPath
	directErr     error
	// ignoredKinds and unignoredKinds record every IgnoreRecords and
	// UnignoreRecords, which ignoreErr answers.
	ignoredKinds, unignoredKinds []fakeIgnoredKind
	ignoreErr                    error
	// decisions records every DecideDeployCheck, which decideErr answers.
	decisions []fakeDecision
	decideErr error
	// remediations answers LandsDirectly, which remediationErr fails;
	// remediationFinishes records every FinishRemediation, which
	// remediationFinishErr answers.
	remediations         map[ids.WorkspaceID]bool
	remediationErr       error
	remediationFinishes  []ids.WorkspaceID
	remediationFinishErr error
	enqueueErr           error
	pauseErr             error
	pauseScope           *mergeapi.RepositoryScope
	// pauser is who the last pause or hard stop was asked by.
	pauser *mergeapi.Pauser
	// unpaused records whether Unpause was asked, and unpauseScope its scope.
	unpaused     bool
	unpauseScope *mergeapi.RepositoryScope
	// movesTo are the moves to a place asked of the queue, in order.
	movesTo             []fakeMoveTo
	places              []fakePlace
	hardStopScope       *mergeapi.RepositoryScope
	hardStopped         bool
	answerQueueOfferErr error
	// queueOfferAnswers is every AnswerQueueOffer answer, in order.
	queueOfferAnswers []mergeapi.QueueOfferAnswer
	evictErr          error
	holdErr           error
	releaseErr        error
	// holds and releases count the deploy-hold verbs, and holdScopes every
	// repository they named; release is what a release answers.
	holds, releases int
	holdScopes      []mergeapi.RepositoryScope
	release         mergeapi.DeployRelease
	// rollOuts records every RollOutLanding ledger; rollOutRegistered and
	// rollOutErr are its answer.
	rollOuts          []ids.LeaseID
	rollOutRegistered bool
	rollOutErr        error
	moveErr           error
	// evicted records every workspace Evict was asked to take off the queue.
	evicted []ids.WorkspaceID
	// givenUp is every GiveUp asked, with its reason, which giveUpErr answers.
	givenUp   []string
	giveUpErr error
	// declaredLanded is every AlreadyLanded asked, with its reason, which
	// declareLandedErr answers.
	declaredLanded   []string
	declareLandedErr error
	// declaredDropped is every DroppedCommit asked, with its commit and
	// reason, which declareDroppedErr answers.
	declaredDropped   []string
	declareDroppedErr error
	// requeues records every Requeue, answered requeued and requeueErr;
	// discards every Discard, answered discarded and discardErr, each running
	// the close it was handed when discarded is async.
	requeues   []mergeapi.Requeue
	requeued   mergeapi.Requeued
	requeueErr error
	discards   []ids.WorkspaceID
	discardErr error
	// named answers OffQueueMergeNamed by name; a name it lacks is refused as
	// unknown_merge, unless namedErr answers every one.
	named    map[string]ids.WorkspaceID
	namedErr error
	// moves records every move Move was asked for.
	moves []fakeMove
	// enqueuedBy records who each enqueue said asked for the merge, and
	// requests every request whole.
	enqueuedBy []mergeapi.Requester
	requests   []mergeapi.Request
	// logPaths answers TestLogPath by token; logErr refuses every one.
	logPaths map[string]string
	logErr   error
	// tabInterrupts records every InterruptTab's tab; tabRunning and tabErr
	// answer it.
	tabInterrupts []feedid.Ref
	tabRunning    bool
	tabErr        error
	// subscriptions records every Subscribe, unsubscriptions every
	// Unsubscribe; subscribeErr and unsubscribeErr answer them.
	subscriptions   []fakeSubscription
	unsubscriptions []fakeSubscription
	subscribeErr    error
	unsubscribeErr  error
	// replaced is what Subscribe answers; statuses and statusErr answer
	// Status, whose scopes are recorded in statusScopes.
	replaced     bool
	statuses     []mergeapi.QueueStatus
	statusErr    error
	statusScopes []*mergeapi.RepositoryScope
}

func (f *fakeMerge) Status(_ context.Context, scope *mergeapi.RepositoryScope) ([]mergeapi.QueueStatus, error) {
	f.statusScopes = append(f.statusScopes, scope)
	return f.statuses, f.statusErr
}

// fakeMetrics is the metrics store: every query is recorded and answered by
// answer (no series when unset), or failed by err.
type fakeMetrics struct {
	asked  []string
	answer func(query string) []metricsquery.Sample
	err    error
}

func (f *fakeMetrics) Query(_ context.Context, query string) ([]metricsquery.Sample, error) {
	f.asked = append(f.asked, query)
	if f.err != nil {
		return nil, f.err
	}
	if f.answer == nil {
		return nil, nil
	}
	return f.answer(query), nil
}

// Summary answers the merge queue summary's facts, which summaryErr fails;
// summaryScopes is every scope asked.
func (f *fakeMerge) Summary(_ context.Context, scope *mergeapi.RepositoryScope) ([]mergeapi.SummaryFacts, error) {
	f.summaryScopes = append(f.summaryScopes, scope)
	return f.summaries, f.summaryErr
}

// fakeLandingsAsk is one Landings the fake was asked for.
type fakeLandingsAsk struct {
	scope        mergeapi.RepositoryScope
	since, until time.Time
}

func (f *fakeMerge) Landings(_ context.Context, scope mergeapi.RepositoryScope, since, until time.Time) (mergeapi.LandingsWindow, error) {
	f.landingsAsked = append(f.landingsAsked, fakeLandingsAsk{scope: scope, since: since, until: until})
	return f.landings, f.landingsErr
}

func (f *fakeMerge) RecordDirectLanding(_ context.Context, report mergeapi.DirectLanding) (mergestate.LandingPath, error) {
	f.directReports = append(f.directReports, report)
	return f.directPath, f.directErr
}

// fakeSubscription is one Subscribe or Unsubscribe the fake was asked for.
type fakeSubscription struct {
	ws    ids.WorkspaceID
	scope *mergeapi.RepositoryScope
}

func (f *fakeMerge) Subscribe(_ context.Context, ws ids.WorkspaceID, scope *mergeapi.RepositoryScope) (bool, error) {
	f.subscriptions = append(f.subscriptions, fakeSubscription{ws: ws, scope: scope})
	return f.replaced, f.subscribeErr
}

func (f *fakeMerge) Unsubscribe(_ context.Context, ws ids.WorkspaceID, scope *mergeapi.RepositoryScope) error {
	f.unsubscriptions = append(f.unsubscriptions, fakeSubscription{ws: ws, scope: scope})
	return f.unsubscribeErr
}

func (f *fakeMerge) InterruptTab(_ context.Context, _ ids.WorkspaceID, tab feedid.Ref) (bool, error) {
	f.tabInterrupts = append(f.tabInterrupts, tab)
	return f.tabRunning, f.tabErr
}

func (f *fakeMerge) Enqueue(_ context.Context, req mergeapi.Request) error {
	f.enqueuedBy = append(f.enqueuedBy, req.By)
	f.requests = append(f.requests, req)
	return f.enqueueErr
}

// FileIntoSpace records the filing and answers fileErr.
func (v *fakeVerbs) FileIntoSpace(_ context.Context, ws ids.WorkspaceID, filing workspacestate.Filing) error {
	v.filings = append(v.filings, filedCall{ws: ws, filing: filing})
	return v.fileErr
}

// filedCall is one FileIntoSpace a fakeVerbs recorded.
type filedCall struct {
	ws     ids.WorkspaceID
	filing workspacestate.Filing
}

func (v *fakeVerbs) OpenInEditor(_ context.Context, _ ids.WorkspaceID, path string, line *uint32) error {
	open := "file:" + path
	if line != nil {
		open += fmt.Sprintf(":%d", *line)
	}
	v.editorOpens = append(v.editorOpens, open)
	return v.openInEditorErr
}

// OpenExternal records the url the browser would have been handed.
func (v *fakeVerbs) OpenExternal(_ context.Context, _ ids.WorkspaceID, link string) error {
	v.externalOpens = append(v.externalOpens, link)
	return v.externalOpenErr
}

// OpenFeedLink records the link and answers the seeded unresolved question
// and error.
func (v *fakeVerbs) OpenFeedLink(_ context.Context, _ ids.WorkspaceID, href string, report bool) (*workspaceapi.UnresolvedLink, error) {
	v.editorOpens = append(v.editorOpens, "link:"+href)
	v.feedLinkReport = append(v.feedLinkReport, report)
	return v.feedLinkUnresolved, v.feedLinkErr
}

func (v *fakeVerbs) OpenCommitLogInEditor(_ context.Context, _ ids.WorkspaceID, target *zettelv1.OpenInEditorCommitLog) error {
	v.editorOpens = append(v.editorOpens, "commit:"+target.GetRepositoryDir()+"@"+target.GetBranch()+"#"+target.GetCommit())
	return nil
}

func (v *fakeVerbs) RunInTerminal(_ context.Context, _ ids.WorkspaceID, target *zettelv1.OpenInEditorTerminalCommand) error {
	v.editorOpens = append(v.editorOpens, "terminal:"+target.GetCommand())
	return nil
}

func (v *fakeVerbs) OpenDaemonFileInEditor(_ context.Context, _ ids.WorkspaceID, path string) error {
	v.editorOpens = append(v.editorOpens, "daemon:"+path)
	return nil
}

func (f *fakeMerge) TestLogPath(_ context.Context, _ ids.WorkspaceID, token string) (string, error) {
	if f.logErr != nil {
		return "", f.logErr
	}
	return f.logPaths[token], nil
}

func (f *fakeMerge) AnswerQueueOffer(_ context.Context, ws ids.WorkspaceID, answer mergeapi.QueueOfferAnswer) error {
	f.queueOfferAnswers = append(f.queueOfferAnswers, answer)
	return f.answerQueueOfferErr
}

func (f *fakeMerge) OffQueueMergeNamed(_ context.Context, name string) (ids.WorkspaceID, error) {
	if f.namedErr != nil {
		return "", f.namedErr
	}
	ws, ok := f.named[name]
	if !ok {
		return "", &mergeapi.RefusalError{Arm: mergeapi.ArmUnknownMerge, Reason: "no such merge"}
	}
	return ws, nil
}

func (f *fakeMerge) Requeue(_ context.Context, req mergeapi.Requeue) (mergeapi.Requeued, error) {
	f.requeues = append(f.requeues, req)
	return f.requeued, f.requeueErr
}

func (f *fakeMerge) Discard(_ context.Context, ws ids.WorkspaceID) error {
	f.discards = append(f.discards, ws)
	return f.discardErr
}

func (f *fakeMerge) GiveUp(_ context.Context, ws ids.WorkspaceID, reason string) error {
	f.givenUp = append(f.givenUp, string(ws)+": "+reason)
	return f.giveUpErr
}

func (f *fakeMerge) AlreadyLanded(_ context.Context, ws ids.WorkspaceID, reason string) error {
	f.declaredLanded = append(f.declaredLanded, string(ws)+": "+reason)
	return f.declareLandedErr
}

func (f *fakeMerge) DroppedCommit(_ context.Context, ws ids.WorkspaceID, commit, reason string) error {
	f.declaredDropped = append(f.declaredDropped, string(ws)+": "+commit+": "+reason)
	return f.declareDroppedErr
}

func (f *fakeMerge) Evict(_ context.Context, ws ids.WorkspaceID) error {
	f.evicted = append(f.evicted, ws)
	return f.evictErr
}

// fakeMove is one move fakeMerge was asked for.
type fakeMove struct {
	ws   ids.WorkspaceID
	move mergestate.MergeMove
}

// fakeMoveTo is one move to a place the fake was asked for.
type fakeMoveTo struct {
	ws, anchor ids.WorkspaceID
	side       mergestate.MergeSide
}

func (f *fakeMerge) MoveTo(_ context.Context, ws, anchor ids.WorkspaceID, side mergestate.MergeSide) (bool, error) {
	f.movesTo = append(f.movesTo, fakeMoveTo{ws: ws, anchor: anchor, side: side})
	return f.moveErr == nil, f.moveErr
}

type fakePlace struct {
	ws    ids.WorkspaceID
	place mergeapi.MovePlace
}

func (f *fakeMerge) Place(_ context.Context, ws ids.WorkspaceID, place mergeapi.MovePlace) (bool, error) {
	f.places = append(f.places, fakePlace{ws: ws, place: place})
	return f.moveErr == nil, f.moveErr
}

func (f *fakeMerge) Move(_ context.Context, ws ids.WorkspaceID, move mergestate.MergeMove) error {
	f.moves = append(f.moves, fakeMove{ws: ws, move: move})
	return f.moveErr
}

// PauseProduction records the scope and answers productionPaused and
// productionPauseErr.
func (f *fakeMerge) PauseProduction(_ context.Context, scope mergeapi.RepositoryScope) (mergeapi.ProductionPaused, error) {
	f.productionPauseScopes = append(f.productionPauseScopes, scope)
	return f.productionPaused, f.productionPauseErr
}

// ResumeProduction records the scope and answers productionPauseErr.
func (f *fakeMerge) ResumeProduction(_ context.Context, scope mergeapi.RepositoryScope) error {
	f.productionResumeScopes = append(f.productionResumeScopes, scope)
	return f.productionPauseErr
}

func (f *fakeMerge) HoldDeploys(_ context.Context, scope mergeapi.RepositoryScope) error {
	f.holds++
	f.holdScopes = append(f.holdScopes, scope)
	return f.holdErr
}

func (f *fakeMerge) ReleaseDeploys(_ context.Context, scope mergeapi.RepositoryScope) (mergeapi.DeployRelease, error) {
	f.releases++
	f.holdScopes = append(f.holdScopes, scope)
	if f.releaseErr != nil {
		return mergeapi.DeployRelease{}, f.releaseErr
	}
	return f.release, nil
}

func (f *fakeMerge) RollOutLanding(_ context.Context, ledger ids.LeaseID) (bool, error) {
	f.rollOuts = append(f.rollOuts, ledger)
	return f.rollOutRegistered, f.rollOutErr
}

func (f *fakeMerge) Pause(_ context.Context, scope *mergeapi.RepositoryScope, by mergeapi.Pauser) error {
	f.pauseScope, f.pauser = scope, &by
	return f.pauseErr
}

func (f *fakeMerge) HardStop(_ context.Context, scope *mergeapi.RepositoryScope, by mergeapi.Pauser) error {
	f.hardStopScope, f.hardStopped, f.pauser = scope, true, &by
	return f.pauseErr
}

// Unpause records the resume's scope and answers pauseErr.
func (f *fakeMerge) Unpause(_ context.Context, scope *mergeapi.RepositoryScope) error {
	f.unpauseScope, f.unpaused = scope, true
	return f.pauseErr
}

// fakeDecision is one DecideDeployCheck the fake was asked for.
type fakeDecision struct {
	ws       ids.WorkspaceID
	decision mergeapi.Decision
}

func (f *fakeMerge) DecideProduction(_ context.Context, ws ids.WorkspaceID, d mergeapi.ProductionDecisionRequest) ([]workspacestate.Workspace, error) {
	f.productionDecisions = append(f.productionDecisions, d)
	if f.productionErr != nil {
		return nil, f.productionErr
	}
	return f.productionMade, nil
}

func (f *fakeMerge) DispatchApprovedProduction(_ context.Context, ws ids.WorkspaceID, d mergeapi.ProductionDecisionRequest) ([]workspacestate.Workspace, error) {
	f.productionApproved = append(f.productionApproved, d)
	if f.productionErr != nil {
		return nil, f.productionErr
	}
	return f.productionMade, nil
}

// RunProduction records the scope and answers productionRunLead and
// productionRunErr.
func (f *fakeMerge) RunProduction(_ context.Context, scope mergeapi.RepositoryScope) (ids.WorkspaceID, error) {
	f.productionRunScopes = append(f.productionRunScopes, scope)
	return f.productionRunLead, f.productionRunErr
}

func (f *fakeMerge) FoldProduction(_ context.Context, ws, folded, surviving ids.WorkspaceID) error {
	f.folds = append(f.folds, [3]ids.WorkspaceID{ws, folded, surviving})
	return f.productionErr
}

func (f *fakeMerge) DecideDeployCheck(_ context.Context, ws ids.WorkspaceID, d mergeapi.Decision) error {
	f.decisions = append(f.decisions, fakeDecision{ws: ws, decision: d})
	return f.decideErr
}

// fakeObservedRun is one workspace test run handed to the queue's race
// detection.
type fakeObservedRun struct {
	dir   string
	ws    ids.WorkspaceID
	units []*testrunv1.TestRunUnitEnded
	// ended is the observation's context's error when it was asked.
	ended error
}

func (f *fakeMerge) MergeWorksIn(context.Context, ids.WorkspaceID) (bool, error) {
	return f.works, f.worksErr
}

func (f *fakeMerge) ObserveTestRun(ctx context.Context, dir string, ws ids.WorkspaceID, units []*testrunv1.TestRunUnitEnded) {
	run := fakeObservedRun{dir: dir, ws: ws, units: units, ended: ctx.Err()}
	f.observedRuns = append(f.observedRuns, run)
	if f.observing != nil {
		f.observing <- run
	}
}

func (f *fakeMerge) IgnoreRecords(_ context.Context, ws ids.WorkspaceID, kind deploystate.IgnoredRecordKind) error {
	f.ignoredKinds = append(f.ignoredKinds, fakeIgnoredKind{ws: ws, kind: kind})
	return f.ignoreErr
}

func (f *fakeMerge) UnignoreRecords(_ context.Context, ws ids.WorkspaceID, operation, messageContains string) error {
	f.unignoredKinds = append(f.unignoredKinds, fakeIgnoredKind{ws: ws, kind: deploystate.IgnoredRecordKind{Operation: operation, MessageContains: messageContains}})
	return f.ignoreErr
}

// fakeIgnoredKind is one change to the ignored records the fake was asked for.
type fakeIgnoredKind struct {
	ws   ids.WorkspaceID
	kind deploystate.IgnoredRecordKind
}

// fakeContextChange is one SetContextOptimization the fake was asked for.
type fakeContextChange struct {
	scope  mergeapi.RepositoryScope
	change mergeapi.ContextOptimizationChange
}

func (f *fakeMerge) SetContextOptimization(_ context.Context, scope mergeapi.RepositoryScope, change mergeapi.ContextOptimizationChange) error {
	f.contextChanges = append(f.contextChanges, fakeContextChange{scope: scope, change: change})
	return f.contextErr
}

func (f *fakeMerge) SetBatching(_ context.Context, scope mergeapi.RepositoryScope, on bool) error {
	f.batchCalls = append(f.batchCalls, fmt.Sprintf("set %s %v", scope.ID, on))
	return f.batchErr
}

func (f *fakeMerge) ChooseBatch(_ context.Context, ws ids.WorkspaceID, names []string, name, why string) error {
	f.batchCalls = append(f.batchCalls, fmt.Sprintf("choose %s %v %s %s", ws, names, name, why))
	return f.batchErr
}

func (f *fakeMerge) AddToBatch(_ context.Context, ws ids.WorkspaceID, batch string, names []string, name, why string) error {
	f.batchCalls = append(f.batchCalls, fmt.Sprintf("add %s %s %v %s %s", ws, batch, names, name, why))
	return f.batchErr
}

func (f *fakeMerge) DropFromBatch(_ context.Context, ws ids.WorkspaceID, merge, why string) error {
	f.batchCalls = append(f.batchCalls, fmt.Sprintf("drop %s %s %s", ws, merge, why))
	return f.batchErr
}

func (f *fakeMerge) ReleaseEscalation(_ context.Context, scope mergeapi.RepositoryScope) error {
	f.releasedEscalations = append(f.releasedEscalations, scope)
	return f.escalationReleaseErr
}

func (f *fakeMerge) LandsDirectly(_ context.Context, ws ids.WorkspaceID) (bool, error) {
	return f.remediations[ws], f.remediationErr
}

func (f *fakeMerge) FinishRemediation(_ context.Context, ws ids.WorkspaceID, _ *mergestate.VersionIncrement) error {
	f.remediationFinishes = append(f.remediationFinishes, ws)
	return f.remediationFinishErr
}

// fakeDrain answers the schedule verbs and records what it was handed.
type fakeDrain struct {
	ShutdownSchedule
	scheduled []deploystate.DrainSchedule
	cancelErr error
	nowReason *zettelv1.DrainReason
	// cycled are the workspaces CycleDown was asked to park.
	cycled []ids.WorkspaceID
}

func (f *fakeDrain) CycleDown(ws ids.WorkspaceID, _ time.Time) {
	f.cycled = append(f.cycled, ws)
}

func (f *fakeDrain) Schedule(_ context.Context, s deploystate.DrainSchedule) error {
	f.scheduled = append(f.scheduled, s)
	return nil
}

func (f *fakeDrain) Cancel(context.Context) error { return f.cancelErr }

func (f *fakeDrain) ShutdownNow(_ context.Context, reason *zettelv1.DrainReason) error {
	f.nowReason = reason
	return nil
}

// fakeRollout answers the two adoption calls.
type fakeRollout struct {
	Rollout
	adoptHostErr error
	adoptWebErr  error
	// accepted records each AcceptHanded as "WS from OUTGOING host=H web=W",
	// answering acceptErr.
	accepted  []string
	acceptErr error
	// adopting, when set, runs inside each adoption, as the daemon's own
	// adoption runs while the call is held.
	adopting func()
	// awaitAdopted, when set, answers AwaitAdopted; unset, it answers owned.
	awaitAdopted func(ws ids.WorkspaceID) (deployapi.Standing, error)
	// awaitMoveSettled, when set, answers AwaitMoveSettled; unset, it answers
	// the workspace's standing.
	awaitMoveSettled func(ws ids.WorkspaceID) (deployapi.Standing, error)
	// rendezvousArmed answers RendezvousArmed.
	rendezvousArmed bool
	// standings answers Standing by workspace, owned for any it does not name,
	// and successor answers SuccessorAddress.
	standings map[ids.WorkspaceID]deployapi.Standing
	successor string
}

func (f *fakeRollout) Standing(ws ids.WorkspaceID) deployapi.Standing {
	if standing, named := f.standings[ws]; named {
		return standing
	}
	return deployapi.StandingOwned
}

func (f *fakeRollout) SuccessorAddress() string { return f.successor }

// RendezvousArmed answers rendezvousArmed for every workspace.
func (f *fakeRollout) RendezvousArmed(ids.WorkspaceID) bool { return f.rendezvousArmed }

func (f *fakeRollout) AwaitAdopted(_ context.Context, ws ids.WorkspaceID) (deployapi.Standing, error) {
	if f.awaitAdopted == nil {
		return deployapi.StandingOwned, nil
	}
	return f.awaitAdopted(ws)
}

func (f *fakeRollout) AwaitMoveSettled(_ context.Context, ws ids.WorkspaceID) (deployapi.Standing, error) {
	if f.awaitMoveSettled == nil {
		return f.Standing(ws), nil
	}
	return f.awaitMoveSettled(ws)
}

// fakeMakers answers which workspace spawned a subagent: the workspace
// seeded for its id, subagentmaker.ErrNotFound for any other, or err.
type fakeMakers struct {
	spawners map[string]workspacestate.Workspace
	err      error
}

func (f *fakeMakers) Find(_ context.Context, _ ids.RepoID, agentID string) (workspacestate.Workspace, error) {
	if f.err != nil {
		return workspacestate.Workspace{}, f.err
	}
	if ws, ok := f.spawners[agentID]; ok {
		return ws, nil
	}
	return workspacestate.Workspace{}, subagentmaker.ErrNotFound
}

// fakeDeployer answers the Deploy rpc with a scripted result.
type fakeDeployer struct {
	mu     sync.Mutex
	forced []bool
	result deployapi.Result
	err    error
	// edges are the web view host reconciles asked for, in order.
	edges []string
	// webapp is the installed webapp build a page attach states, and
	// webappErr the failure of reading it.
	webapp    string
	webappErr error
	// staleElisp names the elisp builds an Emacs stream's verdict finds
	// stale, against the checkout build freshElisp; any other build is
	// current. verdictErr, when set, is the verdict's failure.
	staleElisp map[string]bool
	verdictErr error
	// verdicts are the Emacs streams decided, in order.
	verdicts []string
}

// freshElisp is the checkout's elisp build a fake deployer's verdict names.
const freshElisp = "elisp-fresh"

// fakeModuleRoot is the checkout a fake deployer's stale verdict reloads from.
const fakeModuleRoot = "/fake/zettel"

func (f *fakeDeployer) ElispVerdict(stream, running string) (deployapi.ElispVerdict, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verdicts = append(f.verdicts, stream)
	if f.verdictErr != nil {
		return deployapi.ElispVerdict{}, f.verdictErr
	}
	if f.staleElisp[running] {
		return deployapi.ElispVerdict{Fresh: freshElisp, ModuleRoot: fakeModuleRoot, Stale: true}, nil
	}
	return deployapi.ElispVerdict{Fresh: running, ModuleRoot: fakeModuleRoot}, nil
}

// decided answers the Emacs streams a verdict was asked for so far.
func (f *fakeDeployer) decided() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.verdicts...)
}

// fakeInstalledWebapp is the installed webapp build a fake deployer states
// unless a test sets another.
const fakeInstalledWebapp = "webapp-installed"

func (f *fakeDeployer) InstalledWebapp() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.webappErr != nil {
		return "", f.webappErr
	}
	if f.webapp == "" {
		return fakeInstalledWebapp, nil
	}
	return f.webapp, nil
}

func (f *fakeDeployer) ReconcileWebhost(edge string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edges = append(f.edges, edge)
	return 0
}

// reconciled answers the web view host reconciles asked for so far.
func (f *fakeDeployer) reconciled() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.edges...)
}

func (f *fakeDeployer) Deploy(_ context.Context, force bool) (deployapi.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forced = append(f.forced, force)
	return f.result, f.err
}

func (f *fakeRollout) AdoptHost(context.Context, ids.WorkspaceID) error {
	if f.adopting != nil {
		f.adopting()
	}
	return f.adoptHostErr
}

func (f *fakeRollout) AcceptHanded(_ context.Context, ws ids.WorkspaceID, outgoing ids.InstanceID, expected deployapi.Participants) error {
	f.accepted = append(f.accepted, fmt.Sprintf("%s from %s host=%v web=%v", ws, outgoing, expected.Host, expected.Web))
	return f.acceptErr
}

func (f *fakeRollout) AdoptWeb(context.Context, ids.WorkspaceID) error {
	if f.adopting != nil {
		f.adopting()
	}
	return f.adoptWebErr
}

// fakeHealth answers the two health reports.
type fakeHealth struct {
	health.Reporter
	daemon  *zettelv1.DaemonHealthResponse
	session *zettelv1.SessionHealthResponse
	// sessionAsks counts every Session report asked for.
	sessionAsks int
	// daemonErr, when set, fails every daemon report.
	daemonErr error
	// faults are the open faults every scope answers with.
	faults []faultstate.Fault
	// faultsErr fails every open-fault read.
	faultsErr error
}

func (f *fakeHealth) OpenFaults(context.Context, faultstate.FaultScope) ([]faultstate.Fault, error) {
	if f.faultsErr != nil {
		return nil, f.faultsErr
	}
	return f.faults, nil
}

// fakeSessionFacts is a SessionFacts. It answers per workspace, so a test
// arranges a live session by putting facts in and an absent one by leaving
// them out.
type fakeSessionFacts struct {
	facts map[ids.WorkspaceID]HostFacts
	gates map[ids.WorkspaceID]HostGateKind
}

func (f *fakeSessionFacts) StandingGate(ws ids.WorkspaceID) (HostGateKind, bool) {
	got, ok := f.gates[ws]
	return got, ok
}

func (f *fakeSessionFacts) HostSessionFacts(ws ids.WorkspaceID) (HostFacts, bool) {
	got, ok := f.facts[ws]
	return got, ok
}

func (f *fakeHealth) Daemon(context.Context) (*zettelv1.DaemonHealthResponse, error) {
	if f.daemonErr != nil {
		return nil, f.daemonErr
	}
	return f.daemon, nil
}

func (f *fakeHealth) Session(context.Context, ids.WorkspaceID) (*zettelv1.SessionHealthResponse, error) {
	f.sessionAsks++
	return f.session, nil
}

// fakeLogin answers the pty verbs and drives the terminal stream by hand.
type fakeLogin struct {
	configDir   string
	openErr     error
	watchFrames chan loginrpc.Output
	watchErr    error
	// watchEntered, when set, is told each Watch call as it begins, and the
	// call then waits for its context to end: a watch held before it accepts.
	watchEntered chan struct{}
	sendErr      error
	closeErr     error
}

func (f *fakeLogin) Open(context.Context, ids.WorkspaceID) (string, error) {
	return f.configDir, f.openErr
}

func (f *fakeLogin) Watch(ctx context.Context, _ ids.WorkspaceID) (<-chan loginrpc.Output, error) {
	if f.watchEntered != nil {
		f.watchEntered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.watchErr != nil {
		return nil, f.watchErr
	}
	return f.watchFrames, nil
}

func (f *fakeLogin) SendKeystrokes(context.Context, ids.WorkspaceID, []byte) error {
	return f.sendErr
}

func (f *fakeLogin) SendResize(context.Context, ids.WorkspaceID, loginrpc.Resize) error {
	return f.sendErr
}

func (f *fakeLogin) Close(context.Context, ids.WorkspaceID) error { return f.closeErr }

// fakeFeed answers the page and tail seams.
type fakeFeed struct {
	FeedViews
	// targets is the response row each label targets (ComposerTargets),
	// keyed by label; a missing label targets nothing. targetReplies records
	// the reply each ComposerTargets call was asked for, in order.
	targets map[string]string
	// cards is each card a question may name, keyed by row id (CardText).
	cards map[string]viewapi.CardText
	// findRow answers FindRow, which stands for loading older pages; nil finds
	// no row. findRows records the rows it was asked for.
	findRow  func(row string) error
	findRows []string
	// onTextRead, when set, runs as CardText or BubbleText is read, before it
	// answers.
	onTextRead func()
	// revisable is each final response a highlight may name, keyed by row id.
	revisable     map[string]viewapi.RevisableResponse
	targetReplies []string
	// neighbors is each label's neighbor (EntryNeighbor), keyed by the
	// label, a NUL, and the way's name ("next", "previous", "following", "parent").
	neighbors map[string]string
	// labelMoves is what WatchLabelChanges announces (moveLabels).
	labelMoves publish.Events[ids.WorkspaceID]
	// entryTargets is the response row each prompt row's entry answers, keyed
	// by the prompt's row id, a NUL, and the entry's label: what EntryTarget
	// answers.
	entryTargets map[string]string
	// branches is the words ResponseBranches answers for each response row,
	// keyed by row id; a missing row has none.
	branches map[string]string
	// nodes is each response row's tree nodes, keyed by row id, a NUL, and
	// the node's label: what ResponseNode answers.
	nodes map[string]bool
	// sent are the sent rows SentPrompt drew, in order.
	sentMu sync.Mutex
	sent   []sentRow
	// readNewest is told each workspace ReadNewest read, and readNewestErr is
	// what it answers.
	readNewest    chan ids.WorkspaceID
	readNewestErr error
	// hostAsks is each workspace's standing ask HostAsk answers, and
	// askMoves the stream WatchHostAsks hands the server.
	hostAsksMu sync.Mutex
	hostAsks   map[ids.WorkspaceID]*zettelv1.HostAsk
	askMoves   publish.Events[ids.WorkspaceID]
	page       *frontendv1.FeedPage
	token      *zettelv1.FeedWatchToken
	openErr    error
	// held is the held section OpenPage answers with.
	held      *frontendv1.FeedHeld
	olderPage *frontendv1.FeedPage
	olderErr  error
	tail      *fakeTail
	tailErr   error
	lastFeed  feedid.Feed
	// lastWS is the workspace whose feed OpenPage or OlderPage last read.
	lastWS    ids.WorkspaceID
	openCalls int
	// olderKeys are the oldest held rows' keys OlderPage was asked above, in
	// order.
	olderKeys []string
	// finals is the ordered selectable final-response set and prompts the
	// ordered selectable rollback-prompt set, which TurnBoundaries merges for
	// SelectFeedRow's turn-boundary step; markdown is each selectable row's copied
	// markdown, keyed by FeedId value, for the reply-prefix path.
	finals   []*frontendv1.FeedId
	prompts  []*frontendv1.FeedId
	markdown map[string]string
	// unreadable names rows SelectableMarkdown misses even though they are
	// finals or rollback prompts: the resolver defect a selection must refuse.
	unreadable map[string]bool
	// promptRows names selectable rows that are prompts but not rollback
	// prompts (an agent prompt, a user prompt a rollback cannot reach).
	promptRows map[string]bool
	// unselectable names bubbles the reader cannot select (a thinking bubble,
	// an interim response) by row, each with its text: BubbleText answers them
	// and SelectableText misses them, as the resolver does.
	unselectable map[string]string
	// beforeCompaction names the rows said before the workspace's most recent
	// compaction: SelectableText and BubbleText report RowText.BeforeCompaction
	// for them.
	beforeCompaction map[string]bool
	// mergeHeads names the merge bubble heads SetMergeFold accepts, and
	// mergeFolds records each fold it was told, keyed by row. foldOutcome,
	// when set, is what every fold is answered instead, and keeps none.
	mergeHeads  map[string]bool
	mergeFolds  map[string]bool
	foldOutcome mergefacts.MergeFoldOutcome

	// rollbackTarget and rollbackTargetOK are what RollbackTarget answers —
	// one scripted answer suffices, since no rollback test asks it about more
	// than one row at a time. rollbackTargetRows records every row it was
	// asked about, in order, so a test can assert WHICH row a plan targeted.
	rollbackTarget   viewapi.RollbackTarget
	rollbackTargetOK bool
	// onRollbackTarget, when set, runs as RollbackTarget is read, before it
	// answers.
	onRollbackTarget   func()
	rollbackTargetRows []*frontendv1.FeedId
	// rollbackChoices is what RollbackChoices answers.
	rollbackChoices []viewapi.RollbackChoice
	// promptFollowed is what PromptFollowed answers; promptFollowedRows
	// records every row it was asked about.
	promptFollowed     bool
	promptFollowedRows []*frontendv1.FeedId
	// liveDetached is what LiveDetachedIn answers; liveDetachedCalls counts
	// how many times it was called, so a test can assert it was never
	// computed when files are kept.
	liveDetached      int
	liveDetachedCalls int
	// rollBackTurnsErr is RollBackTurns' scripted error; rollBackTurnsCalls
	// records every turns slice handed to it, in order.
	rollBackTurnsErr   error
	rollBackTurnsCalls [][]ids.TurnID

	// olderFinals and olderPrompts are what each LoadOlder call loads, in
	// order: the rows it prepends to finals and prompts. loadOlderErr fails
	// every call; loadOlderCalls counts them.
	olderFinals    [][]*frontendv1.FeedId
	olderPrompts   [][]*frontendv1.FeedId
	loadOlderErr   error
	loadOlderCalls int

	// throughPages are the pages LoadThrough hands over, then answers
	// throughErr or the target; throughOldest is the oldest held row's key it
	// was asked to walk above, nil when the reader named none.
	throughPages  []*frontendv1.FeedPage
	throughErr    error
	throughOldest *string
}

// LoadOlder loads the next scripted older page, false when none is left.
func (f *fakeFeed) HostAsk(ws ids.WorkspaceID) *zettelv1.HostAsk {
	f.hostAsksMu.Lock()
	defer f.hostAsksMu.Unlock()
	return f.hostAsks[ws]
}

func (f *fakeFeed) WatchHostAsks(ctx context.Context) (<-chan ids.WorkspaceID, func()) {
	return f.askMoves.SubscribeCounted(ctx)
}

// setHostAsk stands ASK (nil: none) for WS and announces the move, as the
// feed resolver does on a card's draw.
func (f *fakeFeed) setHostAsk(ws ids.WorkspaceID, ask *zettelv1.HostAsk) {
	f.hostAsksMu.Lock()
	if f.hostAsks == nil {
		f.hostAsks = map[ids.WorkspaceID]*zettelv1.HostAsk{}
	}
	f.hostAsks[ws] = ask
	f.hostAsksMu.Unlock()
	f.askMoves.Emit(ws)
}

func (f *fakeFeed) LoadOlder(context.Context, ids.WorkspaceID) (bool, error) {
	f.loadOlderCalls++
	if f.loadOlderErr != nil {
		return false, f.loadOlderErr
	}
	if len(f.olderFinals) == 0 && len(f.olderPrompts) == 0 {
		return false, nil
	}
	if len(f.olderFinals) > 0 {
		f.finals = append(append([]*frontendv1.FeedId{}, f.olderFinals[0]...), f.finals...)
		f.olderFinals = f.olderFinals[1:]
	}
	if len(f.olderPrompts) > 0 {
		f.prompts = append(append([]*frontendv1.FeedId{}, f.olderPrompts[0]...), f.prompts...)
		f.olderPrompts = f.olderPrompts[1:]
	}
	return true, nil
}

// LoadThrough hands over the scripted pages, then answers the scripted outcome.
func (f *fakeFeed) LoadThrough(_ context.Context, _ ids.WorkspaceID, oldestHeld *string, target *frontendv1.FeedId, emit func(*frontendv1.FeedPage) error) (*frontendv1.FeedId, error) {
	f.throughOldest = oldestHeld
	for _, page := range f.throughPages {
		if err := emit(page); err != nil {
			return nil, err
		}
	}
	if f.throughErr != nil {
		return nil, f.throughErr
	}
	return target, nil
}

func (f *fakeFeed) FinalResponses(ids.WorkspaceID) []*frontendv1.FeedId {
	return f.finals
}

func (f *fakeFeed) RollbackPrompts(ids.WorkspaceID) []*frontendv1.FeedId {
	return f.prompts
}

// TurnBoundaries answers prompts and finals as one walk. The fake's feed order
// is the rows' FeedId value order, so a test spells the interleaving it wants
// in its row names.
func (f *fakeFeed) TurnBoundaries(ids.WorkspaceID) []viewapi.TurnBoundary {
	out := make([]viewapi.TurnBoundary, 0, len(f.prompts)+len(f.finals))
	for _, row := range f.prompts {
		out = append(out, viewapi.TurnBoundary{Row: row, Kind: viewapi.TurnBoundaryPrompt})
	}
	for _, row := range f.finals {
		out = append(out, viewapi.TurnBoundary{Row: row, Kind: viewapi.TurnBoundaryResponse})
	}
	slices.SortStableFunc(out, func(a, b viewapi.TurnBoundary) int {
		return strings.Compare(a.Row.GetValue(), b.Row.GetValue())
	})
	return out
}

func (f *fakeFeed) SetMergeFold(_ ids.WorkspaceID, id *frontendv1.FeedId, folded bool) mergefacts.MergeFoldOutcome {
	if f.foldOutcome != 0 {
		return f.foldOutcome
	}
	if !f.mergeHeads[id.GetValue()] {
		return mergefacts.MergeFoldNoHead
	}
	if f.mergeFolds == nil {
		f.mergeFolds = map[string]bool{}
	}
	f.mergeFolds[id.GetValue()] = folded
	return mergefacts.MergeFoldKept
}

// SelectableText answers a row's scripted text. Like the resolver, it
// treats every final response and rollback prompt as selectable (they are
// landed root-feed rows by construction), answering "text of <row>" for one
// with no scripted text; unreadable breaks that guarantee for a row, so a test
// can drive the defect path. An unselectable row is never selectable.
func (f *fakeFeed) ComposerTargets(_ ids.WorkspaceID, reply *frontendv1.FeedId, labels []string) []*frontendv1.FeedId {
	f.sentMu.Lock()
	f.targetReplies = append(f.targetReplies, reply.GetValue())
	f.sentMu.Unlock()
	out := make([]*frontendv1.FeedId, len(labels))
	for i, label := range labels {
		if row, ok := f.targets[label]; ok {
			out[i] = &frontendv1.FeedId{Value: row}
		}
	}
	return out
}

func (f *fakeFeed) EntryNeighbor(_ ids.WorkspaceID, _ *frontendv1.FeedId, label string, way viewapi.NeighborWay) (string, bool) {
	neighbor, ok := f.neighbors[label+"\x00"+way.String()]
	return neighbor, ok
}

func (f *fakeFeed) WatchLabelChanges(ctx context.Context) (<-chan ids.WorkspaceID, func()) {
	return f.labelMoves.SubscribeCounted(ctx)
}

func (f *fakeFeed) EntryTarget(_ ids.WorkspaceID, id *frontendv1.FeedId, label string) (*frontendv1.FeedId, bool) {
	target, ok := f.entryTargets[id.GetValue()+"\x00"+label]
	if !ok {
		return nil, false
	}
	return &frontendv1.FeedId{Value: target}, true
}

func (f *fakeFeed) ResponseBranches(_ ids.WorkspaceID, id *frontendv1.FeedId, _ []string) (string, bool) {
	words, ok := f.branches[id.GetValue()]
	return words, ok
}

func (f *fakeFeed) ResponseNode(_ ids.WorkspaceID, id *frontendv1.FeedId, label string) bool {
	return f.nodes[id.GetValue()+"\x00"+label]
}

func (f *fakeFeed) SelectableText(_ ids.WorkspaceID, id *frontendv1.FeedId) (viewapi.RowText, bool) {
	text, ok := f.selectableText(id)
	text.BeforeCompaction = f.beforeCompaction[id.GetValue()]
	return text, ok
}

// selectableText is SelectableText's answer before BeforeCompaction is stamped.
func (f *fakeFeed) selectableText(id *frontendv1.FeedId) (viewapi.RowText, bool) {
	prompt := indexOfFeedID(f.prompts, id) >= 0 || f.promptRows[id.GetValue()]
	if f.unreadable[id.GetValue()] {
		return viewapi.RowText{}, false
	}
	if md, ok := f.markdown[id.GetValue()]; ok {
		return viewapi.RowText{Markdown: md, Prompt: prompt}, true
	}
	if indexOfFeedID(f.finals, id) >= 0 || prompt {
		return viewapi.RowText{Markdown: "text of " + id.GetValue(), Prompt: prompt}, true
	}
	return viewapi.RowText{}, false
}

// FindRow records the row and answers findRow.
func (f *fakeFeed) FindRow(_ context.Context, _ ids.WorkspaceID, row *frontendv1.FeedId) error {
	f.findRows = append(f.findRows, row.GetValue())
	if f.findRow == nil {
		return viewapi.ErrTargetNotFound
	}
	return f.findRow(row.GetValue())
}

// CardText answers the seeded card.
func (f *fakeFeed) CardText(_ ids.WorkspaceID, row *frontendv1.FeedId) (viewapi.CardText, bool) {
	if f.onTextRead != nil {
		f.onTextRead()
	}
	card, ok := f.cards[row.GetValue()]
	return card, ok
}

// BubbleText answers an unselectable row's text, and otherwise what
// SelectableText does: every selectable row is a bubble with text.
func (f *fakeFeed) BubbleText(ws ids.WorkspaceID, id *frontendv1.FeedId) (viewapi.RowText, bool) {
	if f.onTextRead != nil {
		f.onTextRead()
	}
	if md, ok := f.unselectable[id.GetValue()]; ok {
		return viewapi.RowText{Markdown: md, BeforeCompaction: f.beforeCompaction[id.GetValue()]}, true
	}
	return f.SelectableText(ws, id)
}

// RollbackTarget records the row it was asked about and answers the seeded
// target and ok.
func (f *fakeFeed) RollbackTarget(_ ids.WorkspaceID, row *frontendv1.FeedId) (viewapi.RollbackTarget, bool) {
	f.rollbackTargetRows = append(f.rollbackTargetRows, row)
	if f.onRollbackTarget != nil {
		f.onRollbackTarget()
	}
	return f.rollbackTarget, f.rollbackTargetOK
}

// RollbackChoices answers the seeded choices.
func (f *fakeFeed) RollbackChoices(ids.WorkspaceID) []viewapi.RollbackChoice {
	return f.rollbackChoices
}

// PromptFollowed records the row it was asked about and answers the seeded
// verdict.
func (f *fakeFeed) PromptFollowed(_ ids.WorkspaceID, row *frontendv1.FeedId) bool {
	f.promptFollowedRows = append(f.promptFollowedRows, row)
	return f.promptFollowed
}

// LiveDetachedIn records that it was called and answers the seeded count.
func (f *fakeFeed) LiveDetachedIn(ids.WorkspaceID, []ids.TurnID) int {
	f.liveDetachedCalls++
	return f.liveDetached
}

// RollBackTurns records the turns it was handed and answers the seeded error.
func (f *fakeFeed) RollBackTurns(_ ids.WorkspaceID, turns []ids.TurnID) error {
	f.rollBackTurnsCalls = append(f.rollBackTurnsCalls, turns)
	return f.rollBackTurnsErr
}

func (f *fakeFeed) OpenPage(_ context.Context, ws ids.WorkspaceID, target feedid.Feed) (*frontendv1.FeedPage, *zettelv1.FeedWatchToken, *frontendv1.FeedHeld, error) {
	f.openCalls++
	f.lastWS = ws
	f.lastFeed = target
	return f.page, f.token, f.held, f.openErr
}

func (f *fakeFeed) OlderPage(_ context.Context, ws ids.WorkspaceID, target feedid.Feed, oldestHeld string) (*frontendv1.FeedPage, error) {
	f.lastWS = ws
	f.lastFeed = target
	f.olderKeys = append(f.olderKeys, oldestHeld)
	return f.olderPage, f.olderErr
}

func (f *fakeFeed) Tail(context.Context, ids.WorkspaceID, feedid.Feed, *zettelv1.FeedWatchToken) (viewapi.Tail, error) {
	if f.tailErr != nil {
		return nil, f.tailErr
	}
	return f.tail, nil
}

// fakeTail hands the handler a publication channel the test drives.
type fakeTail struct {
	pubs  chan viewapi.Publication
	token *zettelv1.FeedWatchToken
}

func (t *fakeTail) Publications(context.Context) (<-chan viewapi.Publication, func()) {
	return t.pubs, func() {}
}

func (t *fakeTail) Token() *zettelv1.FeedWatchToken { return t.token }

// fakeFooter, fakeTopbar and fakeSidebar each own one topic per
// workspace, which is exactly the publisher seam the handlers subscribe to.
type fakeFooter struct {
	FooterViews
	topic publish.Topic[*frontendv1.FooterView]

	// faults are the faults the server opened on the footer.
	faultsMu sync.Mutex
	faults   []viewapi.Fault

	edges participantRecorder
}

// OpenFault records a fault the server opened.
func (f *fakeFooter) OpenFault(_ ids.WorkspaceID, fault viewapi.Fault) {
	f.faultsMu.Lock()
	defer f.faultsMu.Unlock()
	f.faults = append(f.faults, fault)
}

// openedFaults answers the faults opened so far.
func (f *fakeFooter) openedFaults() []viewapi.Fault {
	f.faultsMu.Lock()
	defer f.faultsMu.Unlock()
	return append([]viewapi.Fault(nil), f.faults...)
}

func (f *fakeFooter) Topic(ids.WorkspaceID) *publish.Topic[*frontendv1.FooterView] {
	return &f.topic
}

// SetParticipants records the stream-liveness edges the server states, which
// is the other two hops of connectivity truth.
func (f *fakeFooter) SetParticipants(ws ids.WorkspaceID, host, web bool) {
	f.edges.record(participantEdge{WS: ws, Host: host, Web: web})
}

// Participants is the recorded edges, in order.
func (f *fakeFooter) Participants() []participantEdge { return f.edges.all() }

// AwaitEdge blocks for the next participant edge, so a test synchronizes on
// the handler's own publication rather than on a delay.
func (f *fakeFooter) AwaitEdge(t *testing.T) participantEdge { return f.edges.await(t) }

// participantEdge is one stated host/web stream liveness for a workspace.
type participantEdge struct {
	WS   ids.WorkspaceID
	Host bool
	Web  bool
}

// participantRecorder records the edges and hands each one to a waiter, which
// is what lets a test synchronize on an asynchronous close edge without a
// delay. The channel is generously buffered: a dropped edge would be a silent
// hang, so an overflow fails loudly instead.
type participantRecorder struct {
	mu   sync.Mutex
	all_ []participantEdge
	ch   chan participantEdge
}

func (p *participantRecorder) record(e participantEdge) {
	p.mu.Lock()
	if p.ch == nil {
		p.ch = make(chan participantEdge, 64)
	}
	p.all_ = append(p.all_, e)
	ch := p.ch
	p.mu.Unlock()
	select {
	case ch <- e:
	default:
		panic("the participant edge channel overflowed; the recorder lost an edge")
	}
}

func (p *participantRecorder) all() []participantEdge {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]participantEdge(nil), p.all_...)
}

func (p *participantRecorder) await(t *testing.T) participantEdge {
	t.Helper()
	p.mu.Lock()
	if p.ch == nil {
		p.ch = make(chan participantEdge, 64)
	}
	ch := p.ch
	p.mu.Unlock()
	select {
	case e := <-ch:
		return e
	case <-time.After(10 * time.Second):
		t.Fatal("no participant edge arrived")
		return participantEdge{}
	}
}

type fakeTopbar struct {
	TopbarViews
	topic publish.Topic[*frontendv1.TopbarView]

	// contextWindow is what ContextWindow answers for every workspace.
	contextWindow int64

	edges participantRecorder
}

func (f *fakeTopbar) Topic(ids.WorkspaceID) *publish.Topic[*frontendv1.TopbarView] {
	return &f.topic
}

// ContextWindow answers the window set on the fake, failing loudly when a
// test reads one it never set.
func (f *fakeTopbar) ContextWindow(ids.WorkspaceID) int64 {
	if f.contextWindow <= 0 {
		panic("fakeTopbar.ContextWindow: the test set no context window")
	}
	return f.contextWindow
}

// SetParticipants records the stream-liveness edges the server states.
func (f *fakeTopbar) SetParticipants(ws ids.WorkspaceID, host, web bool) {
	f.edges.record(participantEdge{WS: ws, Host: host, Web: web})
}

// Participants is the recorded edges, in order.
func (f *fakeTopbar) Participants() []participantEdge { return f.edges.all() }

// AwaitEdge blocks for the next participant edge the topbar was told.
func (f *fakeTopbar) AwaitEdge(t *testing.T) participantEdge { return f.edges.await(t) }

type fakeSidebar struct {
	// visibility is each workspace's seeded visibility (Visibility), which a
	// test may change while the server reads it, under visibilityMu.
	visibilityMu sync.Mutex
	visibility   map[ids.WorkspaceID]onscreenstate.Visibility
	SidebarViews
	topic publish.Topic[*frontendv1.RosterPush]
	// revision is what Revision answers.
	revision uint64
	// recency is the recency reach Emacs streams attach and reports replace,
	// held as the real roster holds it: scoped to the stream.
	recency streamslot.Slot[sidebarapi.RecencyReach]
	// recencyReleased, when a test sets it before a stream opens, is told
	// each stream's release of its reach.
	recencyReleased chan struct{}
	// merged are the merged rows MergedRows answers beside the topic's
	// latest push.
	merged []*frontendv1.RosterRow
	// page answers MergedPage, and pages records every query it was asked.
	page  func(sidebarapi.MergedPageQuery) (sidebarapi.MergedPage, error)
	pages []sidebarapi.MergedPageQuery
}

func (f *fakeSidebar) AttachRecencyReach(moved bool) (release func()) {
	reach := sidebarapi.RecencyReach{}
	if held, standing := f.recency.Get(); moved && standing {
		reach = held
	}
	generation, _ := f.recency.Attach(reach)
	released := f.recencyReleased
	return func() {
		f.recency.Release(generation)
		if released != nil {
			released <- struct{}{}
		}
	}
}

func (f *fakeSidebar) ReportRecencyReach(reach sidebarapi.RecencyReach) error {
	if _, _, attached := f.recency.Update(reach); !attached {
		return sidebarapi.ErrNoEmacsStream
	}
	return nil
}

// heldRecencyReach answers the reach standing, and whether a stream stands.
func (f *fakeSidebar) heldRecencyReach() (sidebarapi.RecencyReach, bool) { return f.recency.Get() }

func (f *fakeSidebar) Topic() *publish.Topic[*frontendv1.RosterPush] { return &f.topic }

// MergedRows answers the fake's merged rows with the topic's latest push,
// false before any push.
func (f *fakeSidebar) MergedRows() ([]*frontendv1.RosterRow, *frontendv1.RosterPush, bool) {
	push, ok := f.topic.Latest()
	return f.merged, push, ok
}

// MergedMentions answers what a mention needs of the fake's merged rows.
func (f *fakeSidebar) MergedMentions() *sidebarapi.MergedMentions {
	return mergedMentionsOf(f.merged...)
}

// MergedPage records Q and answers it through page.
func (f *fakeSidebar) MergedPage(q sidebarapi.MergedPageQuery) (sidebarapi.MergedPage, error) {
	f.pages = append(f.pages, q)
	return f.page(q)
}

func (f *fakeSidebar) Revision() uint64 { return f.revision }

// Visibility answers the seeded visibility of WS, UnselectedVisible for a
// workspace no test seeded: the ordinary workspace a test drives is visible.
func (f *fakeSidebar) Visibility(ws ids.WorkspaceID) onscreenstate.Visibility {
	f.visibilityMu.Lock()
	defer f.visibilityMu.Unlock()
	if v, ok := f.visibility[ws]; ok {
		return v
	}
	return onscreenstate.UnselectedVisible
}

// setVisibility seeds the visibility of WS.
func (f *fakeSidebar) setVisibility(ws ids.WorkspaceID, v onscreenstate.Visibility) {
	f.visibilityMu.Lock()
	defer f.visibilityMu.Unlock()
	if f.visibility == nil {
		f.visibility = map[ids.WorkspaceID]onscreenstate.Visibility{}
	}
	f.visibility[ws] = v
}

// harness is one running surface over real Connect handlers.
type harness struct {
	// Notices records the prompts and notices measured (Deps.Notices).
	Notices *briefprompttest.Meter
	t       *testing.T
	// AccountRoots is the config dir each directory is routed to
	// (Deps.AccountRootFor); a directory it does not name is routed to
	// defaultAccountRoot.
	AccountRoots map[string]string
	// KnownAccountRoots is what the surface's KnownAccountRoots dependency
	// answers.
	KnownAccountRoots []string
	// IncumbentAddress is what the surface's IncumbentAddress dependency
	// answers: the daemon serving what a joining daemon has not adopted, or
	// empty when none does.
	IncumbentAddress string
	// SharedAddress is what the surface's SharedAddress dependency answers:
	// "" unless a test shares the daemons' address through a holder.
	SharedAddress string
	// ServingElsewhere is the private address of another daemon whose
	// serving row holds the workspace, "" when none does.
	ServingElsewhere string
	// Instances are the OTHER daemons that run, by instance id, with each
	// one's private address (Deps.InstanceAddress). An instance not here does
	// not run.
	Instances map[ids.InstanceID]string
	// Peers are the other live daemons an Emacs is stood on (Deps.Peers).
	Peers *fakePeers
	// Turns is what Deps.AwaitTurnEnd awaits turns on.
	Turns *fakeTurns
	// ColdGates are the standing cold gates ColdGateOf answers, by workspace.
	ColdGates map[ids.WorkspaceID]*conversationv1.SessionCold
	// Deps is the COMPLETE dependency set the surface was built from, so a
	// test of one missing dependency strips exactly that one (withoutDep).
	Deps   Deps
	Server Server
	HTTP   *httptest.Server
	// Client marks every call as forwarded, so a call for a workspace this
	// surface does not serve reaches its handler here, which is what nearly
	// every test exercises. Unmarked is a plain client, whose calls the
	// surface forwards to the daemon serving their workspace (forward.go).
	Client    zettelv1connect.ZettelClient
	Unmarked  zettelv1connect.ZettelClient
	DB        *fakeDB
	Ownership *fakeOwnership
	Verbs     *fakeVerbs
	// Watcher is the Watcher behind its passthrough; Remotes reads a
	// workspace's origin.
	Watcher *fakeWatcher
	Remotes *fakeRemotes
	// ForkPoints answers about the fork parents this daemon serves, and
	// ForkTurnEnds is the latches a wait on one is taken from.
	ForkPoints   *fakeForkPoints
	ForkTurnEnds *turnlatch.Latches
	Creates      *creategate.Gate
	Retarget     *fakeRetarget
	Prompts      *fakePrompts
	HeldPrompts  *fakeHeldPrompts
	// Stages is what every SubmitPrompt recorded of its stages.
	Stages   *fakeStages
	Chat     *fakeChat
	Gathers  *fakeGathers
	Queue    *fakeQueue
	Merge    *fakeMerge
	Metrics  *fakeMetrics
	Makers   *fakeMakers
	Drain    *fakeDrain
	Rollout  *fakeRollout
	Deployer *fakeDeployer
	Health   *fakeHealth
	Facts    *fakeSessionFacts
	Login    *fakeLogin
	Feed     *fakeFeed
	Images   *fakeImageSources
	Footer   *fakeFooter
	Topbar   *fakeTopbar
	Sidebar  *fakeSidebar
	Memory   *fakeMemory
	// LoudFaults is the standing loud faults every Emacs stream is told.
	LoudFaults publish.Topic[*zettelv1.DaemonFaultsStanding]
	// Emacs records every Emacs pid a stream attached and every release.
	Emacs *fakeEmacsMeasure
	// Banners is the desktop banners a ReportEditorFocus gain claims.
	Banners *fakeBanners
	// PersistentWifi is the persistent-wifi controller the rpc delegates to.
	PersistentWifi *fakePersistentWifi
	// Configuration is the Configuration Monitor every reported meeting
	// reaches.
	Configuration *unconfiguredtest.Recorder
	// BackloggedKeepalives is the cache keeper SendBackloggedKeepalives delegates to.
	BackloggedKeepalives *fakeBackloggedKeepalives
	// KeepLives is the cache keeper KeepLiveWorkspace delegates to.
	KeepLives *fakeKeepLives
	// NewsDigest is the news digest the two rpcs delegate to.
	NewsDigest *fakeNewsDigest
	// Revisions records every revision a highlighted prompt asked for.
	Revisions *fakeRevisions
	Resources *fakeResources
	// TestGovernor is the test CPU governor's switch.
	TestGovernor *fakeTestGovernor
	// ClassifierPrompt is the routing brief's updater the rpc delegates to.
	ClassifierPrompt *fakeClassifierPrompt
	EditorInstances  *fakeEditorInstances
	// Opens is the REAL OpenTabs coordinator over the fakes in OpenWorld.
	Opens *opentabs.Coordinator
	// Withheld names the workspaces the daemon runs nothing for.
	Withheld *fakeWithheld
	// StallBeat and Pages record what the server hands its two web-process
	// detectors.
	StallBeat   *fakeStallBeat
	Pages       *fakeSupersededPages
	OpenWorld   *fakeOpenWorld
	ChessBoards *fakeChessSquares
	// HotReload records the web streams' builds the server tells the
	// deploy's hot reload card.
	HotReload *fakeHotReload
	LogSites  *fakeLogSites
	// Latencies records what ReportLatencies accepts.
	Latencies *fakeLatencies
	// HostSleep is when the host slept, as ReportLatencies asks.
	HostSleep *fakeHostSleep
	// ProcessAges is how long the host was awake since an editor started, as
	// ReportLatencies asks.
	ProcessAges *fakeProcessAges
	// HostMemory is the host's memory pressure, normal unless a test says.
	HostMemory *fakeHostMemory
	// HeldPages is the held-page table ReportPageState writes, counting
	// through PageCounts.
	HeldPages  *pageheld.Table
	PageCounts *fakePageCounts
	// PopupRelay is the sidebar popup relay the two relay rpcs and their page
	// subscriptions share.
	PopupRelay *popuprelay.Hub
	// VendorSpend is what ReportVendorSpend recorded.
	VendorSpend *fakeVendorSpend
	RPCs        *fakeRPCs
	// Reconnects times the streams a test expects back.
	Reconnects *restarttiming.Reconnects
	// ReconnectRecords keeps what Reconnects timed.
	ReconnectRecords *restarttimingtest.Recorder
	// SlashCommands is the real catalog table, which a test feeds directly.
	SlashCommands *commandcatalog.Catalogs
	// SlackChannels answers ListSlackChannels with whatever a test sets.
	SlackChannels *fakeSlackChannels
	// Mentions is the composer mentions' record, one topic per workspace,
	// which a test publishes to.
	Mentions *fakeMentions
	// Selections is the composer selections' record, which
	// ReportComposerSelection records into and a test publishes to.
	Selections *fakeSelections
	Surfaces   *fakeSurfaces
	Tests      *fakeTests
	// TestService is the tests service a measurement runs on.
	TestService *fakeRedundancyTests
	WebappDist  string
}

// fakeBanners answers one scripted claim and one scripted notify decision, and
// records every claim, forget and notify.
type fakeBanners struct {
	// focus is Emacs's desktop focus, attached by an Emacs WatchDaemon stream.
	focus *fakeFocus

	mu      sync.Mutex
	claim   hostapi.Claim
	claims  int
	forgets []string
	// decision is what every Notify answers (Dispatched by default).
	decision hostapi.Decision
	// noProgramCause is what NoProgramCause answers.
	noProgramCause string
	notified       []fakeNotify
	// clickedWS is every workspace a reported click named.
	clickedWS []ids.WorkspaceID
}

// fakeFocus is Emacs's desktop focus kept as the notifier keeps it: scoped to
// one stream, a later stream superseding an earlier one, unfocused while none
// stands.
type fakeFocus struct{ slot streamslot.Slot[bool] }

func (f *fakeFocus) Attach(focused bool) (release func()) {
	generation, _ := f.slot.Attach(focused)
	return func() { f.slot.Release(generation) }
}

func (f *fakeFocus) Report(focused bool) (gained bool, err error) {
	previous, _, attached := f.slot.Update(focused)
	if !attached {
		return false, hostapi.ErrNoEmacsStream
	}
	return focused && !previous, nil
}

func (f *fakeFocus) Focused() bool {
	focused, attached := f.slot.Get()
	return attached && focused
}

// fakeWithheld is Deps.Withheld naming the workspaces a test withholds, or
// failing as the read of the folds does.
//
// It decides by the id alone, so a test of what the server asks reads GIVEN, the
// records of the last call: the real filter decides by the whole row.
type fakeWithheld struct {
	ids   []ids.WorkspaceID
	err   error
	given []workspacestate.Workspace
}

func (f *fakeWithheld) of(_ context.Context, records []workspacestate.Workspace) ([]workspacestate.Workspace, error) {
	f.given = slices.Clone(records)
	if f.err != nil {
		return nil, f.err
	}
	var withheld []workspacestate.Workspace
	for _, record := range records {
		if slices.Contains(f.ids, record.ID) {
			withheld = append(withheld, record)
		}
	}
	return withheld, nil
}

// fakeNotify is one Notify a fakeBanners was handed.
type fakeNotify struct {
	ws      ids.WorkspaceID
	message string
}

func (b *fakeBanners) Focus() EditorFocus { return b.focus }

func (b *fakeBanners) Notify(ws ids.WorkspaceID, message string) hostapi.Decision {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.notified = append(b.notified, fakeNotify{ws: ws, message: message})
	return b.decision
}

func (b *fakeBanners) notifies() []fakeNotify {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]fakeNotify(nil), b.notified...)
}

func (b *fakeBanners) Clicked(ws ids.WorkspaceID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.clickedWS = append(b.clickedWS, ws)
}

func (b *fakeBanners) clicks() []ids.WorkspaceID {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]ids.WorkspaceID(nil), b.clickedWS...)
}

func (b *fakeBanners) NoProgramCause() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.noProgramCause
}

func (b *fakeBanners) Claim() hostapi.Claim {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.claims++
	return b.claim
}

func (b *fakeBanners) claimCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.claims
}

func (b *fakeBanners) Forget(reason string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forgets = append(b.forgets, reason)
}

func (b *fakeBanners) forgotten() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.forgets...)
}

// option customizes a harness before it is built.
type option func(*Deps)

// newHarness builds the surface, serves it over httptest with h2c, and dials it
// with a real Connect client. Every test that exercises a handler goes through
// the real transport, so the codecs and the transport are covered by every one.
func newHarness(t *testing.T, opts ...option) *harness {
	t.Helper()
	t.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1")

	dist := t.TempDir()
	if err := os.WriteFile(filepath.Join(dist, entryPoint), []byte("<html>first</html>"), 0o644); err != nil {
		t.Fatalf("write the entry point: %v", err)
	}

	h := &harness{
		t:                 t,
		IncumbentAddress:  "127.0.0.1:8888",
		KnownAccountRoots: []string{defaultAccountRoot, "/home/.claude-work"},
		DB: &fakeDB{workspaces: map[ids.WorkspaceID]workspacestate.Workspace{
			testWorkspaceID: {ID: testWorkspaceID, Dir: testWorkspaceDir, Name: "test"},
		}},
		Ownership:    &fakeOwnership{standing: workspaceapi.StandingOwned},
		Verbs:        &fakeVerbs{followed: make(chan followedLink, 8)},
		Watcher:      &fakeWatcher{},
		Remotes:      &fakeRemotes{},
		Creates:      creategate.New(),
		Retarget:     &fakeRetarget{},
		ForkPoints:   &fakeForkPoints{},
		ForkTurnEnds: turnlatch.New(),
		Prompts:      &fakePrompts{},
		HeldPrompts:  &fakeHeldPrompts{},
		Stages:       &fakeStages{},
		Turns:        &fakeTurns{},
		Queue:        &fakeQueue{},
		Merge:        &fakeMerge{},
		Metrics:      &fakeMetrics{},
		Makers:       &fakeMakers{},
		Drain:        &fakeDrain{},
		Rollout:      &fakeRollout{},
		Deployer:     &fakeDeployer{},
		Health:       &fakeHealth{},
		Facts:        &fakeSessionFacts{facts: map[ids.WorkspaceID]HostFacts{}},
		Login:        &fakeLogin{},
		Feed:         &fakeFeed{},
		Images:       &fakeImageSources{},
		Footer:       &fakeFooter{},
		Topbar:       &fakeTopbar{},
		Sidebar:      &fakeSidebar{},
		Memory:       &fakeMemory{},
		Chat:         &fakeChat{},
		Gathers:      &fakeGathers{},
		Surfaces:     &fakeSurfaces{},
		Emacs:        &fakeEmacsMeasure{},
		Banners:      &fakeBanners{focus: &fakeFocus{}},
		WebappDist:   dist,

		PersistentWifi:       &fakePersistentWifi{},
		Configuration:        &unconfiguredtest.Recorder{},
		BackloggedKeepalives: &fakeBackloggedKeepalives{},
		KeepLives:            &fakeKeepLives{},
		Latencies:            &fakeLatencies{enabled: true},
		HostSleep:            &fakeHostSleep{},
		ProcessAges:          &fakeProcessAges{},
		HostMemory:           &fakeHostMemory{level: 1},
		PageCounts:           &fakePageCounts{},
		VendorSpend:          &fakeVendorSpend{enabled: true},
		RPCs:                 &fakeRPCs{},
		ReconnectRecords:     &restarttimingtest.Recorder{},
		NewsDigest:           &fakeNewsDigest{},
		Revisions:            &fakeRevisions{},
		Resources:            &fakeResources{},
		TestGovernor:         &fakeTestGovernor{},
		ClassifierPrompt:     &fakeClassifierPrompt{},
		EditorInstances:      &fakeEditorInstances{},
		OpenWorld:            newFakeOpenWorld(),
		ChessBoards:          &fakeChessSquares{},
		HotReload:            &fakeHotReload{},
		LogSites:             &fakeLogSites{},
		SlashCommands:        commandcatalog.New(),
		SlackChannels:        &fakeSlackChannels{},
		Mentions:             &fakeMentions{topics: map[ids.WorkspaceID]*publish.Topic[*zettelv1.HostWorkspaceMentions]{}},
		Selections:           &fakeSelections{},
		StallBeat:            &fakeStallBeat{},
		Pages:                &fakeSupersededPages{},
		Peers:                &fakePeers{},
	}
	h.HeldPages = pageheld.New(h.PageCounts, dlog.NewTestLogger())
	h.PopupRelay = popuprelay.New(dlog.NewTestLogger())

	opens, err := opentabs.New(h.OpenWorld.deps())
	if err != nil {
		t.Fatalf("opentabs.New: %v", err)
	}
	h.Opens = opens
	h.Withheld = &fakeWithheld{}

	h.Tests = &fakeTests{}
	h.TestService = &fakeRedundancyTests{run: "r1"}
	if h.Notices == nil {
		h.Notices = &briefprompttest.Meter{}
	}
	deps := Deps{
		AccountRootFor:    h.accountRootFor,
		Notices:           h.Notices,
		PromptStages:      h.Stages,
		DeployConfig:      lifecycleconfig.OnDisk{},
		Tests:             h.Tests,
		TestService:       h.TestService,
		TestServiceEnv:    []string{"PATH=/gate/bin"},
		SubagentMakers:    h.Makers,
		DB:                h.DB,
		Prompts:           h.Prompts,
		HeldPrompts:       h.HeldPrompts,
		Queue:             h.Queue,
		HeldRollback:      h.Queue,
		Verbs:             h.Verbs,
		Watcher:           h.Watcher,
		WatcherHost:       watcherv1connect.UnimplementedWatcherHostHandler{},
		Remotes:           h.Remotes,
		Retarget:          h.Retarget,
		ForkPoints:        h.ForkPoints,
		TurnEnds:          h.ForkTurnEnds,
		Merge:             h.Merge,
		Metrics:           h.Metrics,
		Drain:             h.Drain,
		Rollout:           h.Rollout,
		Deploy:            h.Deployer,
		Health:            h.Health,
		SessionFacts:      h.Facts,
		SlashCommands:     h.SlashCommands,
		SlackChannels:     h.SlackChannels,
		Mentions:          h.Mentions,
		Selections:        h.Selections,
		Login:             h.Login,
		Ownership:         h.Ownership,
		SuccessorAddress:  func() string { return "127.0.0.1:9999" },
		IncumbentAddress:  func() string { return h.IncumbentAddress },
		KnownAccountRoots: func() []string { return h.KnownAccountRoots },
		Forward:           h2cclient.Client(),
		SharedAddress:     func() string { return h.SharedAddress },
		ServingElsewhere: func(context.Context, ids.WorkspaceID) (string, bool, error) {
			return h.ServingElsewhere, h.ServingElsewhere != "", nil
		},
		Instance: testInstance,
		InstanceAddress: func(instance ids.InstanceID) (string, bool, error) {
			address, alive := h.Instances[instance]
			return address, alive, nil
		},
		Peers:        h.Peers,
		AwaitTurnEnd: h.Turns.await,
		ColdGateOf: func(ws ids.WorkspaceID) (*conversationv1.SessionCold, bool) {
			cold, ok := h.ColdGates[ws]
			return cold, ok
		},
		Creates:        h.Creates,
		Feed:           h.Feed,
		Images:         h.Images,
		Footer:         h.Footer,
		Topbar:         h.Topbar,
		Sidebar:        h.Sidebar,
		Memory:         h.Memory,
		Chat:           h.Chat,
		Gathers:        h.Gathers,
		LoudFaults:     &h.LoudFaults,
		Emacs:          h.Emacs,
		Banners:        h.Banners,
		PersistentWifi: h.PersistentWifi,
		Configuration:  h.Configuration,
		// Every feature is on, so every verb is served as itself.
		Features:             features.All(),
		BackloggedKeepalives: h.BackloggedKeepalives,
		KeepLives:            h.KeepLives,
		NewsDigest:           h.NewsDigest,
		Revisions:            h.Revisions,
		Resources:            h.Resources,
		TestGovernor:         h.TestGovernor,
		ResourcesHost:        resourcesclient.Host{Self: 1, Emacs: noEmacs{}},
		ClassifierPrompt:     h.ClassifierPrompt,
		EditorInstances:      h.EditorInstances,
		Opens:                h.Opens,
		Withheld:             h.Withheld.of,
		StallBeat:            h.StallBeat,
		Pages:                h.Pages,
		WebappDist:           dist,
		ImageOrigin:          http.NotFoundHandler(),
		ChessBoards:          h.ChessBoards,
		Latencies:            h.Latencies,
		HostSleep:            h.HostSleep,
		ProcessAges:          h.ProcessAges,
		HostMemory:           h.HostMemory,
		HeldPages:            h.HeldPages,
		PopupRelay:           h.PopupRelay,
		VendorSpend:          h.VendorSpend,
		RPCs:                 h.RPCs,
		Reconnects:           h.reconnects(),
		HotReload:            h.HotReload,
		ChessWidgetBundle:    http.NotFoundHandler(),
		LogSites:             h.LogSites,
		Log:                  h.Surfaces,
	}
	for _, apply := range opts {
		apply(&deps)
	}

	h.Deps = deps
	surface, err := New(deps)
	if err != nil {
		t.Fatalf("build the surface: %v", err)
	}
	h.Server = surface
	h.HTTP = httptest.NewServer(H2C(surface, h.Surfaces.Global()))
	t.Cleanup(func() {
		h.HTTP.Close()
		_ = surface.Close()
	})
	h.Client = echoingAttachments{zettelv1connect.NewZettelClient(h.HTTP.Client(), h.HTTP.URL, connect.WithInterceptors(markForwarded{})), h}
	h.Unmarked = echoingAttachments{zettelv1connect.NewZettelClient(h.HTTP.Client(), h.HTTP.URL), h}
	return h
}

// testInstance is the instance id every harness surface runs as.
const testInstance = ids.InstanceID("daemon-under-test")

// echoingAttachments is a client that does what a page does with the
// attachment it was issued: a SubscribePage or UnsubscribePage that names
// none is sent with the one its page stands under on the surface. A test of
// a call with another attachment, or with none, sets the field itself (an
// empty PageAttachment is sent as it is).
type echoingAttachments struct {
	zettelv1connect.ZettelClient
	h *harness
}

// attachmentOf answers the attachment PAGE stands under on the harness's
// surface, or one of this daemon's that names no stream when it holds none.
func (h *harness) attachmentOf(page string) *zettelv1.PageAttachment {
	out := &zettelv1.PageAttachment{Instance: string(h.Deps.Instance)}
	if held, ok := h.Server.(*server).pageFor(page); ok {
		out.Sequence = held.sequence
	}
	return out
}

func (c echoingAttachments) SubscribePage(ctx context.Context, req *connect.Request[zettelv1.SubscribePageRequest]) (*connect.Response[zettelv1.SubscribePageResponse], error) {
	if req.Msg.Attachment == nil {
		req.Msg.Attachment = c.h.attachmentOf(req.Msg.GetPage())
	}
	return c.ZettelClient.SubscribePage(ctx, req)
}

func (c echoingAttachments) UnsubscribePage(ctx context.Context, req *connect.Request[zettelv1.UnsubscribePageRequest]) (*connect.Response[zettelv1.UnsubscribePageResponse], error) {
	if req.Msg.Attachment == nil {
		req.Msg.Attachment = c.h.attachmentOf(req.Msg.GetPage())
	}
	return c.ZettelClient.UnsubscribePage(ctx, req)
}

// markForwarded marks every call as forwarded (ForwardedHeader).
type markForwarded struct{}

func (markForwarded) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		req.Header().Set(ForwardedHeader, "1")
		return next(ctx, req)
	}
}

func (markForwarded) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		conn := next(ctx, spec)
		conn.RequestHeader().Set(ForwardedHeader, "1")
		return conn
	}
}

func (markForwarded) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

// h2cClient dials the surface over CLEARTEXT HTTP/2, which is the other half of
// the one-listener contract: one origin serving HTTP/1.1 and h2c alike.
func h2cClient() *http.Client {
	return h2cclient.Client()
}

// ref is the workspace ref a test echoes back.
func ref() *workspacev1.WorkspaceRef {
	return &workspacev1.WorkspaceRef{Id: string(testWorkspaceID), Dir: testWorkspaceDir}
}

// connectCode answers a Connect error's code, failing the test when err is not
// a Connect error at all.
func connectCode(t *testing.T, err error) connect.Code {
	t.Helper()
	var cerr *connect.Error
	if !errors.As(err, &cerr) {
		t.Fatalf("expected a Connect error, got %v", err)
	}
	return cerr.Code()
}

// logRecord is one record a recordingLogger captured.
type logRecord struct {
	Level     string
	Operation string
	Message   string
	Context   dlog.Context
}

// recordingLogger captures every record so a test can assert BOTH the shape of
// what was logged and that nothing was logged at a level it forbids: a
// dlog.TestLogger (usable as its zero value), read as logRecords whose
// levels are spelled upper case.
type recordingLogger struct {
	dlog.TestLogger
}

// records answers every captured record, in order.
func (l *recordingLogger) records() []logRecord {
	captured := l.Records()
	out := make([]logRecord, len(captured))
	for i, r := range captured {
		out[i] = logRecord{Level: strings.ToUpper(r.Level), Operation: r.Operation, Message: r.Message, Context: r.Context}
	}
	return out
}

// at answers the records captured at one level.
func (l *recordingLogger) at(level string) []logRecord {
	var out []logRecord
	for _, rec := range l.records() {
		if rec.Level == level {
			out = append(out, rec)
		}
	}
	return out
}

// receiveHostEvent reads the host stream until an EVENT arm arrives, skipping
// the `host` state pushes.
//
// Every fresh subscription now opens with the workspace's host STATE (the
// stream's whole point), so a test asserting on one of the four event arms has
// to read past it rather than assume the first frame is its own.
// receiveWebEvent reads past the web stream's opening `session_identity`
// state push to the next EVENT, exactly as receiveHostEvent reads past the
// host stream's state.
func receiveWebEvent(
	t *testing.T,
	stream *connect.ServerStreamForClient[zettelv1.WatchWebWorkspaceResponse],
) *zettelv1.WatchWebWorkspaceResponse {
	t.Helper()
	return receivePush(t, stream, "an event", func(r *zettelv1.WatchWebWorkspaceResponse) *zettelv1.WatchWebWorkspaceResponse {
		if r.GetSessionIdentity() != nil {
			return nil
		}
		return r
	})
}

// hostStandingState reports whether R is standing state every host
// subscription is sent first (the host state, the mention targets, what the next prompt refers to), never the
// event a test waits for.
func hostStandingState(r *zettelv1.WatchHostWorkspaceResponse) bool {
	return r.GetHost() != nil || r.GetMentionTargets() != nil || r.GetNextPromptReference() != nil
}

// markHostStream pushes the event a test raises to mark where a host stream's
// next event must be: a load-page request (LoadPageInEditor), which only a
// held workspace's page can raise, so it rides that workspace's host stream.
func markHostStream(h *harness, ws ids.WorkspaceID) {
	h.Server.(*server).pushLoadPageRequested(ws)
}

// isHostMark reports whether PUSH is the event markHostStream raises.
func isHostMark(push *zettelv1.WatchHostWorkspaceResponse) bool {
	return push.GetLoadPageRequested() != nil
}

func receiveHostEvent(
	t *testing.T,
	stream *connect.ServerStreamForClient[zettelv1.WatchHostWorkspaceResponse],
) *zettelv1.WatchHostWorkspaceResponse {
	t.Helper()
	return receivePush(t, stream, "an event", func(r *zettelv1.WatchHostWorkspaceResponse) *zettelv1.WatchHostWorkspaceResponse {
		if hostStandingState(r) {
			return nil
		}
		return r
	})
}

func (v *fakeVerbs) Move(_ context.Context, ws, target ids.WorkspaceID) error {
	v.moves = append(v.moves, [2]ids.WorkspaceID{ws, target})
	return v.moveErr
}

func (v *fakeVerbs) Swap(_ context.Context, ws, target ids.WorkspaceID) error {
	v.swaps = append(v.swaps, [2]ids.WorkspaceID{ws, target})
	return v.swapErr
}

// arrange records one arrangement verb call and answers arrangeErr.
func (v *fakeVerbs) arrange(call string) error {
	v.arrangements = append(v.arrangements, call)
	return v.arrangeErr
}

func (v *fakeVerbs) CreateSubsection(_ context.Context, repo ids.RepoID, name string) (workspacestate.Subsection, error) {
	return workspacestate.Subsection{ID: "sub-new", Repo: repo, Name: name, Place: 1}, v.arrange("CreateSubsection " + string(repo) + " " + name)
}

func (v *fakeVerbs) CreateAgentSubsection(_ context.Context, creator ids.WorkspaceID, name string, members []ids.WorkspaceID) (workspacestate.Subsection, error) {
	return workspacestate.Subsection{ID: "sub-agent", Name: name, Place: 1, CreatedBy: &creator},
		v.arrange(fmt.Sprintf("CreateAgentSubsection %s %s %v", creator, name, members))
}

func (v *fakeVerbs) RenameSubsection(_ context.Context, id ids.SubsectionID, name string) error {
	return v.arrange("RenameSubsection " + string(id) + " " + name)
}

func (v *fakeVerbs) DeleteSubsection(_ context.Context, id ids.SubsectionID) error {
	return v.arrange("DeleteSubsection " + string(id))
}

func (v *fakeVerbs) MoveSubsection(_ context.Context, id ids.SubsectionID, to viewstate.Anchor) error {
	return v.arrange("MoveSubsection " + string(id) + " " + viewstate.AnchorField(to))
}

func (v *fakeVerbs) MoveChild(_ context.Context, ws ids.WorkspaceID, before *ids.WorkspaceID) error {
	return v.arrange("MoveChild " + string(ws) + " " + ids.Optional(before))
}

func (v *fakeVerbs) MoveRepositoryBlock(_ context.Context, parent ids.WorkspaceID, repo ids.RepoID, before *ids.RepoID) error {
	return v.arrange("MoveRepositoryBlock " + string(parent) + " " + string(repo) + " " + ids.Optional(before))
}

func (v *fakeVerbs) MoveRepository(_ context.Context, id ids.RepoID, before *ids.RepoID) error {
	return v.arrange("MoveRepository " + string(id) + " " + ids.Optional(before))
}

func (v *fakeVerbs) PlaceWorkspaces(_ context.Context, ws []ids.WorkspaceID, into *ids.SubsectionID, at viewstate.Anchor) error {
	return v.arrange(fmt.Sprintf("PlaceWorkspaces %v %s %s", ws, ids.Optional(into), viewstate.AnchorField(at)))
}

func (v *fakeVerbs) PlaceWorkspacesByAgent(_ context.Context, ws []ids.WorkspaceID, into *ids.SubsectionID, at viewstate.Anchor) error {
	return v.arrange(fmt.Sprintf("PlaceWorkspacesByAgent %v %s %s", ws, ids.Optional(into), viewstate.AnchorField(at)))
}

func (v *fakeVerbs) SidebarArrangement(context.Context) ([]sidebarapi.ArrangedRepository, error) {
	return v.arrangement, v.arrangementErr
}

// sectionFold is one FoldMergedSection (merged), FoldBacklog (backlogged) or
// FoldOpenSection (open) the verb received.
type sectionFold struct {
	merged     bool
	backlogged bool
	open       bool
	folded     bool
}

func (v *fakeVerbs) FoldMergedSection(_ context.Context, folded bool) error {
	v.sectionFolds = append(v.sectionFolds, sectionFold{merged: true, folded: folded})
	return v.sectionFoldErr
}

func (v *fakeVerbs) FoldBacklog(_ context.Context, folded bool) error {
	v.sectionFolds = append(v.sectionFolds, sectionFold{backlogged: true, folded: folded})
	return v.sectionFoldErr
}

func (v *fakeVerbs) SizeSections(_ context.Context, changes []viewstate.SectionHeightChange) error {
	v.sectionSizes = append(v.sectionSizes, changes)
	return v.sectionSizeErr
}

// ShowSection records the section shown as an arrangement call and answers
// arrangeErr.
func (v *fakeVerbs) ShowSection(_ context.Context, section viewstate.ShownSection) error {
	return v.arrange("ShowSection " + section.String())
}

func (v *fakeVerbs) FoldOpenSection(_ context.Context, folded bool) error {
	v.sectionFolds = append(v.sectionFolds, sectionFold{open: true, folded: folded})
	return v.sectionFoldErr
}

// fakeBackloggedKeepalives counts every call and answers a scripted response.
type fakeBackloggedKeepalives struct {
	calls    int
	response *zettelv1.SendBackloggedKeepalivesResponse
}

func (f *fakeBackloggedKeepalives) SendBackloggedKeepalives(context.Context) *zettelv1.SendBackloggedKeepalivesResponse {
	f.calls++
	return f.response
}

// fakeKeepLives answers every keep-live with response, or err, and records
// the workspaces it was asked to keep live.
type fakeKeepLives struct {
	asked    []ids.WorkspaceID
	response *zettelv1.KeepLiveWorkspaceResponse
	err      error
}

func (f *fakeKeepLives) KeepLive(_ context.Context, ws ids.WorkspaceID) (*zettelv1.KeepLiveWorkspaceResponse, error) {
	f.asked = append(f.asked, ws)
	return f.response, f.err
}

// fakePersistentWifi records every action and answers a scripted response,
// or the scripted err when one is set (a service the call could not reach).
type fakePersistentWifi struct {
	mu       sync.Mutex
	topic    publish.Topic[*zettelv1.PersistentWifiState]
	requests []*zettelv1.UpdatePersistentWifiModeRequest
	response *zettelv1.UpdatePersistentWifiModeResponse
	err      error
}

func (f *fakePersistentWifi) Update(_ context.Context, req *zettelv1.UpdatePersistentWifiModeRequest) (*zettelv1.UpdatePersistentWifiModeResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	return f.response, f.err
}

func (f *fakePersistentWifi) Topic() *publish.Topic[*zettelv1.PersistentWifiState] {
	return &f.topic
}

// fakeNewsDigest records every dismiss and refresh and answers scripted
// responses or failures.
// fakeResources is a scripted Resource Manager, recording what the
// passthroughs sent it.
type fakeResources struct {
	mu         sync.Mutex
	prune      *rmv1.PruneStorageResponse
	reap       *rmv1.ReapWorktreesResponse
	err        error
	pruneAsked []*rmv1.PruneStorageRequest
	reapAsked  []*rmv1.ReapWorktreesRequest
}

func (f *fakeResources) PruneStorage(_ context.Context, req *rmv1.PruneStorageRequest) (*rmv1.PruneStorageResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruneAsked = append(f.pruneAsked, req)
	return f.prune, f.err
}

func (f *fakeResources) ReapWorktrees(_ context.Context, req *rmv1.ReapWorktreesRequest) (*rmv1.ReapWorktreesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reapAsked = append(f.reapAsked, req)
	return f.reap, f.err
}

// noEmacs is a daemon with no Emacs standing.
type noEmacs struct{}

func (noEmacs) EmacsPID() (int, bool) { return 0, false }

type fakeNewsDigest struct {
	mu           sync.Mutex
	topic        publish.Topic[*zettelv1.NewsDigestStanding]
	dismissals   []*zettelv1.DismissNewsDigestRequest
	refreshes    int
	dismiss      *zettelv1.DismissNewsDigestResponse
	dismissErr   error
	refresh      *zettelv1.RefreshNewsDigestResponse
	refreshErr   error
	redisplays   int
	redisplayErr error
}

func (f *fakeNewsDigest) Dismiss(_ context.Context, req *zettelv1.DismissNewsDigestRequest) (*zettelv1.DismissNewsDigestResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dismissals = append(f.dismissals, req)
	return f.dismiss, f.dismissErr
}

func (f *fakeNewsDigest) Refresh(context.Context) (*zettelv1.RefreshNewsDigestResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshes++
	return f.refresh, f.refreshErr
}

func (f *fakeNewsDigest) Redisplay(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redisplays++
	return f.redisplayErr
}

// fakeClassifierPrompt records every update and answers a scripted result or
// failure.
type fakeClassifierPrompt struct {
	mu      sync.Mutex
	updates []classifierupdate.Request
	result  classifierupdate.Result
	err     error
}

func (f *fakeClassifierPrompt) Update(_ context.Context, req classifierupdate.Request) (classifierupdate.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, req)
	return f.result, f.err
}

// fakeOpenWorld is the OpenTabs coordinator's collaborators: the roster's
// opening edges.
type fakeOpenWorld struct {
	mu      sync.Mutex
	opening []string
	// log is the coordinator's logger, whose records a test awaits (a page's
	// stream ending is one).
	log *dlog.TestLogger
}

func newFakeOpenWorld() *fakeOpenWorld {
	return &fakeOpenWorld{log: dlog.NewTestLogger()}
}

func (f *fakeOpenWorld) deps() opentabs.Deps {
	return opentabs.Deps{
		Opening: func(ws ids.WorkspaceID, opening bool) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.opening = append(f.opening, fmt.Sprintf("%s:%v", ws, opening))
		},
		// The conversation reads at once, and the roster
		// answers a bare row naming the workspace: the server's own tests are
		// about the stream, not the open's work (internal/opentabs covers it).
		ReadConversation: func(context.Context, ids.WorkspaceID) error { return nil },
		Row: func(ws ids.WorkspaceID) (*frontendv1.RosterRow, uint64, bool) {
			return &frontendv1.RosterRow{Workspace: &frontendv1.RosterRowWorkspace{
				Workspace: &workspacev1.WorkspaceRef{Id: string(ws)}}}, 1, true
		},
		// Every workspace has a row, so none is listed as a thread.
		Thread: func(ids.WorkspaceID) (uint64, bool) { return 0, false },
		Now:    time.Now,
		Log:    f.log,
	}
}

// fakeEditorInstances answers a scripted verdict on every Emacs instance and
// records what it was told.
type fakeEditorInstances struct {
	mu    sync.Mutex
	isNew bool
	err   error
	seen  []string
}

func (f *fakeEditorInstances) Connected(_ context.Context, instance string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, instance)
	return f.isNew, f.err
}

func (f *fakeNewsDigest) Topic() *publish.Topic[*zettelv1.NewsDigestStanding] {
	return &f.topic
}

// withoutDep answers the harness's complete Deps with ONE dependency stripped,
// so New's refusal of that dependency is the only refusal it can make,
// whatever order New checks its dependencies in.
func (h *harness) withoutDep(strip func(*Deps)) Deps {
	deps := h.Deps
	strip(&deps)
	return deps
}

// fakePeers is DaemonPeers answering what a test sets, which a successor
// joining mid-test changes.
type fakePeers struct {
	mu        sync.Mutex
	elders    []string
	addresses []string
}

func (p *fakePeers) Elders() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.elders)
}

func (p *fakePeers) Addresses() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.addresses)
}

// set makes the live daemons at ADDRESSES this one's peers.
func (p *fakePeers) set(addresses ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.addresses = addresses
}

// fakeStallBeat records every stall the server observes.
type fakeStallBeat struct {
	mu       sync.Mutex
	observed []observedStall
	census   []observedCensus
}

type observedCensus struct {
	doc stallbeat.Document
	at  time.Time
	c   stallbeat.Census
}

func (f *fakeStallBeat) Census(doc stallbeat.Document, at time.Time, c stallbeat.Census) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.census = append(f.census, observedCensus{doc: doc, at: at, c: c})
}

func (f *fakeStallBeat) censuses() []observedCensus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]observedCensus(nil), f.census...)
}

type observedStall struct {
	document  stallbeat.Document
	at        time.Time
	blockedMS int64
}

func (f *fakeStallBeat) Observe(document stallbeat.Document, at time.Time, blockedMS int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.observed = append(f.observed, observedStall{document: document, at: at, blockedMS: blockedMS})
}

func (f *fakeStallBeat) stalls() []observedStall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]observedStall(nil), f.observed...)
}

// fakeSupersededPages records every page the server reports serving a workspace.
type fakeSupersededPages struct {
	mu     sync.Mutex
	served []servedPage
}

type servedPage struct {
	page string
	ws   ids.WorkspaceID
}

func (f *fakeSupersededPages) Served(page string, ws ids.WorkspaceID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.served = append(f.served, servedPage{page: page, ws: ws})
}

func (f *fakeSupersededPages) pages() []servedPage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]servedPage(nil), f.served...)
}

// observedLatency is one latency ReportLatencies recorded.
type observedLatency struct {
	workspace ids.WorkspaceID
	kind      string
	seconds   float64
}

// fakeLatencies is a metrics surface that records what it is given.
// fakeVendorSpend records every vendor spend report it is handed, refusing
// one the real fold would refuse, by vendorspend.Validate.
type fakeVendorSpend struct {
	mu       sync.Mutex
	enabled  bool
	reported []reportedSpend
}

// reportedSpend is one ReportVendorSpend the fake recorded.
type reportedSpend struct {
	ws        ids.WorkspaceID
	configDir string
	entries   int
}

func (f *fakeVendorSpend) Enabled() bool { return f.enabled }

func (f *fakeVendorSpend) ObserveVendorSpend(ws ids.WorkspaceID, configDir string, entries []*conversationv1.VendorSpend) error {
	for _, e := range entries {
		if err := vendorspend.Validate(e); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reported = append(f.reported, reportedSpend{ws: ws, configDir: configDir, entries: len(entries)})
	return nil
}

// reports answers every report recorded.
func (f *fakeVendorSpend) reports() []reportedSpend {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]reportedSpend(nil), f.reported...)
}

type fakeLatencies struct {
	mu       sync.Mutex
	enabled  bool
	observed []observedLatency
	restarts []restarttiming.Observation
	editor   []observedLatency
	stalls   []observedEditorStall
	pages    []observedPageStall
	memory   []metricsapi.EditorMemory
}

// observedEditorStall is one editor stall recorded with its culprit.
type observedEditorStall struct {
	kind    string
	culprit metricsapi.StallCulprit
	seconds float64
}

func (f *fakeLatencies) Enabled() bool { return f.enabled }

// fakeHostSleep is a host that slept once, from its from to its to; the zero
// value is one that never slept.
type fakeHostSleep struct{ from, to time.Time }

func (f *fakeHostSleep) Slept(from, to time.Time) time.Duration {
	if from.Before(f.from) {
		from = f.from
	}
	if to.After(f.to) {
		to = f.to
	}
	return max(0, to.Sub(from))
}

// fakeHostMemory is a host at one memory pressure level, or one whose level
// cannot be read.
type fakeHostMemory struct {
	level int
	err   error
}

func (f *fakeHostMemory) MemoryPressure() (int, error) { return f.level, f.err }

// fakeProcessAges is a kernel that has one process, awake as long as it says
// when read at readAt, or fails every read with err.
type fakeProcessAges struct {
	pid    int
	awake  time.Duration
	readAt time.Time
	err    error
}

func (f *fakeProcessAges) AwakeAge(pid int) (time.Duration, time.Time, error) {
	if f.err != nil {
		return 0, time.Time{}, f.err
	}
	if pid != f.pid {
		return 0, time.Time{}, procmetrics.ErrGone
	}
	return f.awake, f.readAt, nil
}

func (f *fakeLatencies) ObserveEditorStall(kind metricsapi.LatencyKind, culprit metricsapi.StallCulprit, seconds float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stalls = append(f.stalls, observedEditorStall{kind: kind.Name, culprit: culprit, seconds: seconds})
}

// observedPageStall is one page stall recorded with its workspace and culprit.
type observedPageStall struct {
	workspace ids.WorkspaceID
	kind      string
	culprit   metricsapi.StallCulprit
	seconds   float64
}

func (f *fakeLatencies) ObservePageStall(ws ids.WorkspaceID, kind metricsapi.LatencyKind, culprit metricsapi.StallCulprit, seconds float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages = append(f.pages, observedPageStall{workspace: ws, kind: kind.Name, culprit: culprit, seconds: seconds})
}

// pageStalls answers every page stall recorded.
func (f *fakeLatencies) pageStalls() []observedPageStall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]observedPageStall(nil), f.pages...)
}

func (f *fakeLatencies) ObserveEditorMemory(m metricsapi.EditorMemory) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.memory = append(f.memory, m)
}

// editorMemory answers every editor memory window recorded.
func (f *fakeLatencies) editorMemory() []metricsapi.EditorMemory {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]metricsapi.EditorMemory(nil), f.memory...)
}

// editorStalls answers every editor stall recorded.
func (f *fakeLatencies) editorStalls() []observedEditorStall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]observedEditorStall(nil), f.stalls...)
}

func (f *fakeLatencies) ObserveEditorLatency(kind metricsapi.LatencyKind, seconds float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.editor = append(f.editor, observedLatency{kind: kind.Name, seconds: seconds})
}

// editorLatencies answers every editor-wide latency recorded.
func (f *fakeLatencies) editorLatencies() []observedLatency {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]observedLatency(nil), f.editor...)
}

func (f *fakeLatencies) ObserveAffected(restarttiming.Affected) {}

func (f *fakeLatencies) ObserveRestart(o restarttiming.Observation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts = append(f.restarts, o)
}

func (f *fakeLatencies) ObserveLatency(ws ids.WorkspaceID, kind metricsapi.LatencyKind, seconds float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.observed = append(f.observed, observedLatency{workspace: ws, kind: kind.Name, seconds: seconds})
}

// fakeRPCs records every rpc timing, as rpc:outcome.
type fakeRPCs struct {
	mu       sync.Mutex
	observed []string
}

func (f *fakeRPCs) ObserveRPC(rpc, outcome string, took time.Duration) {
	if took < 0 {
		panic("a negative rpc duration")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.observed = append(f.observed, rpc+":"+outcome)
}

func (f *fakeRPCs) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.observed...)
}

func (f *fakeLatencies) all() []observedLatency {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]observedLatency(nil), f.observed...)
}

// startups answers every restart recorded, as phase/cause/seconds.
func (f *fakeLatencies) startups() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, o := range f.restarts {
		out = append(out, fmt.Sprintf("%s:%s/%s/%v", o.Restart(), o.Phase(), o.Cause(), o.Seconds()))
	}
	return out
}

func (f *fakeDB) SubscribeWorkspace(_ context.Context, sub noticestate.WorkspaceSubscription) (bool, error) {
	if f.subscribeErr != nil {
		return false, f.subscribeErr
	}
	f.subscribed = append(f.subscribed, sub)
	return f.replacesSub, nil
}

func (f *fakeDB) UnsubscribeWorkspace(_ context.Context, subscriber, followed ids.WorkspaceID) (bool, error) {
	f.unsubscribed = append(f.unsubscribed, [2]ids.WorkspaceID{subscriber, followed})
	return f.endsSub, f.unsubscribeErr
}

// FoldSpace records the space's fold as an arrangement call and answers
// arrangeErr, so a test can refuse it.
func (v *fakeVerbs) FoldSpace(_ context.Context, lead ids.WorkspaceID, folded bool, requester workspaceapi.FoldRequester) error {
	return v.arrange(fmt.Sprintf("FoldSpace %s %v by %s %q", lead, folded, requester.RPC, requester.RequestID))
}

// reconnects answers the harness's reconnect tracker, building it on first
// use over ReconnectRecords and the wall clock.
func (h *harness) reconnects() *restarttiming.Reconnects {
	if h.Reconnects == nil {
		h.Reconnects = restarttiming.NewReconnects(h.ReconnectRecords, restarttiming.NoWindows{}, time.Now)
	}
	return h.Reconnects
}

// sentRow is one SentPrompt the server asked the feed for.
type sentRow struct {
	sender ids.WorkspaceID
	key    string
	to     []viewapi.SentTo
}

func (f *fakeFeed) SentPrompt(sender ids.WorkspaceID, key string, _ *conversationv1.UserSaid, to []viewapi.SentTo) {
	f.sentMu.Lock()
	defer f.sentMu.Unlock()
	f.sent = append(f.sent, sentRow{sender: sender, key: key, to: append([]viewapi.SentTo(nil), to...)})
}

// sentRows answers the sent rows drawn so far.
func (f *fakeFeed) sentRows() []sentRow {
	f.sentMu.Lock()
	defer f.sentMu.Unlock()
	return append([]sentRow(nil), f.sent...)
}

// fakeEmacsMeasure records the Emacs pids streams attached, and their releases,
// in order, as "attach:<pid>" and "release:<pid>".
type fakeEmacsMeasure struct {
	mu     sync.Mutex
	events []string
	// released is signalled once per release, so a test awaits a stream's end.
	released chan struct{}
	// attaching, when set, runs as each attach arrives.
	attaching func()
}

func (f *fakeEmacsMeasure) AttachEmacs(pid int) func() {
	if f.attaching != nil {
		f.attaching()
	}
	f.mu.Lock()
	f.events = append(f.events, fmt.Sprintf("attach:%d", pid))
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		f.events = append(f.events, fmt.Sprintf("release:%d", pid))
		ch := f.released
		f.mu.Unlock()
		if ch != nil {
			ch <- struct{}{}
		}
	}
}

func (f *fakeEmacsMeasure) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

// fakeImageSources is FeedImages answering what a test scripts: a
// composer image resolves to `resolved` unless `composerErr` is set, and a
// drawn image is accepted unless `drawnErr` is set.
type fakeImageSources struct {
	resolved    *frontendv1.FeedImageBlock
	composerErr error
	drawnErr    error
}

func (f *fakeImageSources) Composer(*conversationv1.ImageBlock) (*frontendv1.FeedImageBlock, error) {
	if f.composerErr != nil {
		return nil, f.composerErr
	}
	return f.resolved, nil
}

func (f *fakeImageSources) Drawn(*frontendv1.FeedImageBlock) error {
	return f.drawnErr
}

func (f *fakeQueue) Supersede(context.Context, ids.WorkspaceID, ids.TurnID) (bool, error) {
	return false, nil
}

// ListWorkspaces answers every registered workspace, by id.
func (d *fakeDB) ListWorkspaces(context.Context) ([]workspacestate.Workspace, error) {
	if d.listWorkspacesErr != nil {
		return nil, d.listWorkspacesErr
	}
	out := make([]workspacestate.Workspace, 0, len(d.workspaces))
	for _, ws := range d.workspaces {
		out = append(out, ws)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// WorkspaceHeadsAt answers the heads of the registered workspaces at one of
// DIRS, by id, or headsErr.
func (d *fakeDB) WorkspaceHeadsAt(_ context.Context, dirs []string) ([]workspacestate.WorkspaceHead, error) {
	return d.heads(func(ws workspacestate.Workspace) bool { return slices.Contains(dirs, ws.Dir) })
}

// WorkspaceHeadsNamed answers the heads of the registered workspaces named
// NAME, by id, or headsErr.
func (d *fakeDB) WorkspaceHeadsNamed(_ context.Context, name string) ([]workspacestate.WorkspaceHead, error) {
	return d.heads(func(ws workspacestate.Workspace) bool {
		return ws.Name == name && (ws.Leads == workspacestate.LeadsNothing || ws.Leads == workspacestate.SpaceRepository)
	})
}

// SpaceLeadHeadsNamed answers the leads of NAME's spaces as the store does,
// leads whose own name is NAME standing for spaces of every kind: a
// repository's lead of any repository, every other lead within WITHIN alone.
// It records WITHIN.
func (d *fakeDB) SpaceLeadHeadsNamed(_ context.Context, name string, within *ids.RepoID) ([]workspacestate.WorkspaceHead, error) {
	d.spaceWithin = append(d.spaceWithin, within)
	return d.heads(func(ws workspacestate.Workspace) bool {
		switch {
		case ws.Leads == workspacestate.LeadsNothing || ws.Name != name:
			return false
		case ws.Leads == workspacestate.SpaceRepository:
			return true
		}
		return within != nil && ws.Repo == *within
	})
}

// heads is the one answer of the head reads: the registered workspaces KEEP
// holds, by id.
func (d *fakeDB) heads(keep func(workspacestate.Workspace) bool) ([]workspacestate.WorkspaceHead, error) {
	if d.headsErr != nil {
		return nil, d.headsErr
	}
	var out []workspacestate.WorkspaceHead
	for _, ws := range d.workspaces {
		if keep(ws) {
			out = append(out, ws.Head())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ListVendorTitles answers the seeded vendor titles, or titlesErr.
func (d *fakeDB) ListVendorTitles(context.Context) (map[ids.WorkspaceID]string, error) {
	if d.titlesErr != nil {
		return nil, d.titlesErr
	}
	return d.titles, nil
}

// ListWorkspaceSummaries answers the seeded summaries, or summariesErr.
func (d *fakeDB) ListWorkspaceSummaries(context.Context) (map[ids.WorkspaceID]workspacestate.WorkspaceSummary, error) {
	if d.summariesErr != nil {
		return nil, d.summariesErr
	}
	return d.summaries, nil
}

func (f *fakeFeed) ReadNewest(_ context.Context, ws ids.WorkspaceID) error {
	if f.readNewest != nil {
		f.readNewest <- ws
	}
	return f.readNewestErr
}

// fakeRevisions records every revision asked for, and answers err.
type fakeRevisions struct {
	asks []promptapi.Ask
	err  error
	// running is how many revisions Stop finds and stops.
	running int
	// stops records the workspace of every Stop.
	stops []ids.WorkspaceID
}

func (f *fakeRevisions) Stop(ws ids.WorkspaceID) int {
	f.stops = append(f.stops, ws)
	stopped := f.running
	f.running = 0
	return stopped
}

func (f *fakeRevisions) Revise(_ ids.WorkspaceID, ask promptapi.Ask) error {
	if f.err != nil {
		return f.err
	}
	f.asks = append(f.asks, ask)
	return nil
}

// RevisableFinalResponse answers the seeded revisable responses.
func (f *fakeFeed) RevisableFinalResponse(_ ids.WorkspaceID, row *frontendv1.FeedId) (viewapi.RevisableResponse, bool) {
	response, ok := f.revisable[row.GetValue()]
	return response, ok
}

// fakeMemory is the memory popups: it answers what the test sets and records
// the open set each overview was handed.
type fakeMemory struct {
	mu       sync.Mutex
	overview *frontendv1.SidebarMemoryOverview
	overErr  error
	// open is the open set the last Overview call was handed, read back.
	open      []ids.WorkspaceID
	workspace *frontendv1.SidebarWorkspaceMemory
}

func (f *fakeMemory) Overview(open []ids.WorkspaceID) (*frontendv1.SidebarMemoryOverview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open = open
	return f.overview, f.overErr
}

func (f *fakeMemory) Workspace(ids.WorkspaceID) *frontendv1.SidebarWorkspaceMemory {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.workspace
}

// CardQuestionBegun answers whether the test began to hand KEY's question over.
func (f *fakeVerbs) CardQuestionBegun(_ context.Context, _ ids.WorkspaceID, key string) (bool, error) {
	return f.questionsBegun[key], f.questionBegunErr
}

// BeginCardQuestion records KEY's question begun, which CardQuestionBegun then
// answers.
func (f *fakeVerbs) BeginCardQuestion(_ context.Context, _ ids.WorkspaceID, key string) error {
	if f.beginQuestionErr != nil {
		return f.beginQuestionErr
	}
	if f.questionsBegun == nil {
		f.questionsBegun = map[string]bool{}
	}
	f.questionsBegun[key] = true
	return nil
}

// fakeHeldPrompts is the held-prompt ingress: it records every workspace it
// was told the person prompted.
type fakeHeldPrompts struct {
	mu       sync.Mutex
	prompted []ids.WorkspaceID
}

func (f *fakeHeldPrompts) PersonPrompted(ws ids.WorkspaceID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prompted = append(f.prompted, ws)
}

// told answers every workspace it was told of.
func (f *fakeHeldPrompts) told() []ids.WorkspaceID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ids.WorkspaceID(nil), f.prompted...)
}

// fakeIntakeQuestion is one AskAboutCard call.
type fakeIntakeQuestion struct {
	asker    ids.WorkspaceID
	row      string
	key      string
	question string
}

// AskAboutCard records the call, then sends the question to cardAddressee
// when one is set, as the verb does for a card already addressed, and answers
// questionIntake otherwise.
func (f *fakeVerbs) AskAboutCard(ctx context.Context, card workspacestate.IntakeCard, key, question string, send workspaceapi.CardQuestionSend) (workspaceapi.CardQuestionAnswer, error) {
	f.intakeQuestions = append(f.intakeQuestions, fakeIntakeQuestion{asker: card.Asker, row: card.Row, key: key, question: question})
	if f.duringIntakeQuestion != nil {
		if err := f.duringIntakeQuestion(ctx); err != nil {
			return workspaceapi.CardQuestionAnswer{}, err
		}
	}
	if f.cardAddressee != nil {
		refused, err := send(ctx, *f.cardAddressee)
		if err != nil {
			return workspaceapi.CardQuestionAnswer{}, err
		}
		return workspaceapi.CardQuestionAnswer{Recipient: *f.cardAddressee, Refused: refused}, nil
	}
	if f.questionIntakeErr != nil {
		return workspaceapi.CardQuestionAnswer{}, f.questionIntakeErr
	}
	return workspaceapi.CardQuestionAnswer{Recipient: f.questionIntake}, nil
}

func (f *fakeVerbs) CreateIntake(_ context.Context, spec workspaceapi.IntakeSpec) (workspacestate.Workspace, error) {
	f.intakeSpecs = append(f.intakeSpecs, spec)
	return f.questionIntake, nil
}

// SubmissionClaimed answers whether the test claimed WS's KEY before.
func (d *fakeDB) SubmissionClaimed(_ context.Context, ws ids.WorkspaceID, key string) (bool, error) {
	return d.claimed[handOffKey{ws, key}], d.claimedErr
}

// QueueBypass answers the standing the test set, none by default.
func (d *fakeDB) QueueBypass(_ context.Context, ws ids.WorkspaceID) (sessionstate.QueueBypass, error) {
	d.bypassReads = append(d.bypassReads, ws)
	if d.bypassErr != nil {
		return sessionstate.QueueBypass{}, d.bypassErr
	}
	if ws == "" {
		// The store answers no workspace for the empty id, as wsm does.
		return sessionstate.QueueBypass{}, fmt.Errorf("wsm: workspace %s: %w", ws, state.ErrNotFound)
	}
	return d.bypass[ws], nil
}

// fakeMentions is the composer mentions' record: one topic per workspace,
// holding nothing until a test publishes to it, as a workspace that never
// mentioned anything holds nothing.
type fakeMentions struct {
	mu     sync.Mutex
	topics map[ids.WorkspaceID]*publish.Topic[*zettelv1.HostWorkspaceMentions]
}

func (f *fakeMentions) Topic(ws ids.WorkspaceID) *publish.Topic[*zettelv1.HostWorkspaceMentions] {
	f.mu.Lock()
	defer f.mu.Unlock()
	topic, ok := f.topics[ws]
	if !ok {
		topic = &publish.Topic[*zettelv1.HostWorkspaceMentions]{}
		f.topics[ws] = topic
	}
	return topic
}

// fakeSelection is one selection the server handed the record.
type fakeSelection struct {
	Kind displaystate.ComposerSelectionKind
	Name string
}

// fakeSelections is the composer selections' record: one topic, holding
// nothing until a test publishes to it, and every selection the server handed
// it, refused with err when a test sets one.
type fakeSelections struct {
	mu       sync.Mutex
	topic    publish.Topic[*zettelv1.HostComposerSelections]
	err      error
	selected []fakeSelection
}

func (f *fakeSelections) Selected(_ context.Context, kind displaystate.ComposerSelectionKind, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.selected = append(f.selected, fakeSelection{Kind: kind, Name: name})
	return f.err
}

func (f *fakeSelections) Topic() *publish.Topic[*zettelv1.HostComposerSelections] {
	return &f.topic
}

// fakeSlackChannels answers ListSlackChannels with the response a test set,
// and pending when it set none.
type fakeSlackChannels struct {
	response *zettelv1.ListSlackChannelsResponse
}

func (f *fakeSlackChannels) Response() *zettelv1.ListSlackChannelsResponse {
	if f.response == nil {
		return &zettelv1.ListSlackChannelsResponse{Result: &zettelv1.ListSlackChannelsResponse_Success{
			Success: &zettelv1.ListSlackChannelsSuccess{Listing: &zettelv1.ListSlackChannelsSuccess_Pending{
				Pending: &zettelv1.ListSlackChannelsPending{},
			}},
		}}
	}
	return f.response
}

// defaultAccountRoot is the config dir a directory the harness's AccountRoots
// does not name is routed to.
const defaultAccountRoot = "/home/.claude"

// accountRootFor is the harness's Deps.AccountRootFor: AccountRoots, else the
// default root.
func (h *harness) accountRootFor(dir string) string {
	if root, ok := h.AccountRoots[dir]; ok {
		return root
	}
	return defaultAccountRoot
}

func (d *fakeDB) WorkspaceLinks(_ context.Context, id ids.WorkspaceID) ([]linkstate.WorkspaceLink, error) {
	if d.workspaceLinksErr != nil {
		return nil, d.workspaceLinksErr
	}
	return d.workspaceLinks[id], nil
}

// fakeHotReload records what the server tells the deploy's hot reload card,
// as "webview:<ws>:<build>", "webview_gone:<ws>" or "webhost:<build>".
type fakeHotReload struct {
	mu     sync.Mutex
	events []string
}

func (f *fakeHotReload) record(event string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
}

// told answers every recorded event, in order.
func (f *fakeHotReload) told() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeHotReload) WebviewReported(ws ids.WorkspaceID, build string) {
	f.record("webview:" + string(ws) + ":" + build)
}
func (f *fakeHotReload) WebviewGone(ws ids.WorkspaceID) { f.record("webview_gone:" + string(ws)) }
func (f *fakeHotReload) WebviewNotHeld(ws ids.WorkspaceID) {
	f.record("webview_not_held:" + string(ws))
}
func (f *fakeHotReload) WebhostReported(build string) { f.record("webhost:" + build) }

// fakePageCounts records every page load and unload the held-page table
// counted.
type fakePageCounts struct {
	mu      sync.Mutex
	loads   []pageheld.LoadReason
	unloads []pageheld.UnloadReason
}

func (f *fakePageCounts) CountPageLoad(r pageheld.LoadReason) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loads = append(f.loads, r)
}

func (f *fakePageCounts) CountPageUnload(r pageheld.UnloadReason) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unloads = append(f.unloads, r)
}

func (f *fakePageCounts) counted() ([]pageheld.LoadReason, []pageheld.UnloadReason) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pageheld.LoadReason(nil), f.loads...), append([]pageheld.UnloadReason(nil), f.unloads...)
}

// fakeWatcher is the Watcher behind its passthrough: it records every request
// it is passed, in order, and answers each rpc from answers (by the request's
// message name, the zero response when none is scripted), or fails every
// call with err.
type fakeWatcher struct {
	asked   []proto.Message
	answers map[string]proto.Message
	err     error
}

// answer records REQ and answers the scripted response for it, ZERO when none
// is.
func answerAs[T proto.Message](w *fakeWatcher, req proto.Message, zero T) (T, error) {
	w.asked = append(w.asked, req)
	if w.err != nil {
		var none T
		return none, w.err
	}
	if out, ok := w.answers[string(req.ProtoReflect().Descriptor().Name())]; ok {
		return out.(T), nil
	}
	return zero, nil
}

// script answers every request named like REQ with RESP.
func (w *fakeWatcher) script(req, resp proto.Message) {
	if w.answers == nil {
		w.answers = map[string]proto.Message{}
	}
	w.answers[string(req.ProtoReflect().Descriptor().Name())] = resp
}

// last is the latest request passed, failing the test when none was.
func (w *fakeWatcher) last(t *testing.T) proto.Message {
	t.Helper()
	if len(w.asked) == 0 {
		t.Fatal("nothing was passed to the Watcher")
	}
	return w.asked[len(w.asked)-1]
}

func (w *fakeWatcher) SubscribePullRequest(_ context.Context, req *watcherv1.SubscribePullRequestRequest) (*zettelv1.SubscribePullRequestResponse, error) {
	return answerAs(w, req, &zettelv1.SubscribePullRequestResponse{})
}

func (w *fakeWatcher) UnsubscribePullRequest(_ context.Context, req *watcherv1.UnsubscribePullRequestRequest) (*zettelv1.UnsubscribePullRequestResponse, error) {
	return answerAs(w, req, &zettelv1.UnsubscribePullRequestResponse{})
}

func (w *fakeWatcher) ListPullRequestSubscriptions(_ context.Context, req *watcherv1.ListPullRequestSubscriptionsRequest) (*zettelv1.ListPullRequestSubscriptionsResponse, error) {
	return answerAs(w, req, &zettelv1.ListPullRequestSubscriptionsResponse{})
}

func (w *fakeWatcher) CommentOnPullRequest(_ context.Context, req *watcherv1.CommentOnPullRequestRequest) (*zettelv1.CommentOnPullRequestResponse, error) {
	return answerAs(w, req, &zettelv1.CommentOnPullRequestResponse{})
}

func (w *fakeWatcher) SubscribeGithubMergeQueue(_ context.Context, req *watcherv1.SubscribeGithubMergeQueueRequest) (*zettelv1.SubscribeGithubMergeQueueResponse, error) {
	return answerAs(w, req, &zettelv1.SubscribeGithubMergeQueueResponse{})
}

func (w *fakeWatcher) UnsubscribeGithubMergeQueue(_ context.Context, req *watcherv1.UnsubscribeGithubMergeQueueRequest) (*zettelv1.UnsubscribeGithubMergeQueueResponse, error) {
	return answerAs(w, req, &zettelv1.UnsubscribeGithubMergeQueueResponse{})
}

func (w *fakeWatcher) ListGithubMergeQueueSubscriptions(_ context.Context, req *watcherv1.ListGithubMergeQueueSubscriptionsRequest) (*zettelv1.ListGithubMergeQueueSubscriptionsResponse, error) {
	return answerAs(w, req, &zettelv1.ListGithubMergeQueueSubscriptionsResponse{})
}

func (w *fakeWatcher) SubscribeGithubWorkflowRun(_ context.Context, req *watcherv1.SubscribeGithubWorkflowRunRequest) (*zettelv1.SubscribeGithubWorkflowRunResponse, error) {
	return answerAs(w, req, &zettelv1.SubscribeGithubWorkflowRunResponse{})
}

func (w *fakeWatcher) UnsubscribeGithubWorkflowRun(_ context.Context, req *watcherv1.UnsubscribeGithubWorkflowRunRequest) (*zettelv1.UnsubscribeGithubWorkflowRunResponse, error) {
	return answerAs(w, req, &zettelv1.UnsubscribeGithubWorkflowRunResponse{})
}

func (w *fakeWatcher) ListGithubWorkflowRunSubscriptions(_ context.Context, req *watcherv1.ListGithubWorkflowRunSubscriptionsRequest) (*zettelv1.ListGithubWorkflowRunSubscriptionsResponse, error) {
	return answerAs(w, req, &zettelv1.ListGithubWorkflowRunSubscriptionsResponse{})
}

func (w *fakeWatcher) SubscribeSlackThread(_ context.Context, req *watcherv1.SubscribeSlackThreadRequest) (*zettelv1.SubscribeSlackThreadResponse, error) {
	return answerAs(w, req, &zettelv1.SubscribeSlackThreadResponse{})
}

func (w *fakeWatcher) UnsubscribeSlackThread(_ context.Context, req *watcherv1.UnsubscribeSlackThreadRequest) (*zettelv1.UnsubscribeSlackThreadResponse, error) {
	return answerAs(w, req, &zettelv1.UnsubscribeSlackThreadResponse{})
}

func (w *fakeWatcher) SetSlackThreadMode(_ context.Context, req *watcherv1.SetSlackThreadModeRequest) (*zettelv1.SetSlackThreadModeResponse, error) {
	return answerAs(w, req, &zettelv1.SetSlackThreadModeResponse{})
}

func (w *fakeWatcher) ListSlackThreadSubscriptions(_ context.Context, req *watcherv1.ListSlackThreadSubscriptionsRequest) (*zettelv1.ListSlackThreadSubscriptionsResponse, error) {
	return answerAs(w, req, &zettelv1.ListSlackThreadSubscriptionsResponse{})
}

func (w *fakeWatcher) ReadSlackThread(_ context.Context, req *watcherv1.ReadSlackThreadRequest) (*zettelv1.ReadSlackThreadResponse, error) {
	return answerAs(w, req, &zettelv1.ReadSlackThreadResponse{})
}

func (w *fakeWatcher) PostToSlackThread(_ context.Context, req *watcherv1.PostToSlackThreadRequest) (*zettelv1.PostToSlackThreadResponse, error) {
	return answerAs(w, req, &zettelv1.PostToSlackThreadResponse{})
}

func (w *fakeWatcher) GetSlackStatus(_ context.Context, req *watcherv1.GetSlackStatusRequest) (*zettelv1.GetSlackStatusResponse, error) {
	return answerAs(w, req, &zettelv1.GetSlackStatusResponse{})
}

func (w *fakeWatcher) UpdateSlackReactionSettings(_ context.Context, req *watcherv1.UpdateSlackReactionSettingsRequest) (*zettelv1.UpdateSlackReactionSettingsResponse, error) {
	return answerAs(w, req, &zettelv1.UpdateSlackReactionSettingsResponse{})
}

// LinkFollowsOf answers follows.
func (v *fakeVerbs) LinkFollowsOf(context.Context, ids.WorkspaceID, []linkstate.WorkspaceLink) workspaceapi.LinkFollows {
	return v.follows
}

// fakeForkPoints answers about the fork parents this daemon serves. Each hold
// hands cut to its use and reports the use's return on returned; each await is
// announced on waiting and stands until latch closes.
type fakeForkPoints struct {
	cut      *conversationv1.ForkCut
	probeErr error
	latch    chan struct{}
	awaitErr error
	holdErr  error
	// standsErr answers ForkPointStands, onStands runs as it is asked, and
	// checked is the point it was asked about.
	standsErr error
	onStands  func()
	checked   *conversationv1.ForkCut
	// afterUse is what a hold answers once its use returned.
	afterUse error
	returned chan error
	waiting  chan struct{}
}

func (f *fakeForkPoints) HoldForkPoint(ctx context.Context, _ dlog.Logger, _ ids.WorkspaceID, use workspaceapi.ForkUse) error {
	if f.holdErr != nil {
		return f.holdErr
	}
	err := use(ctx, f.cut)
	if f.returned != nil {
		f.returned <- err
	}
	if err != nil {
		return err
	}
	return f.afterUse
}

func (f *fakeForkPoints) LocalProbeForkPoint(context.Context, dlog.Logger, ids.WorkspaceID) error {
	return f.probeErr
}

func (f *fakeForkPoints) LocalAwaitForkable(ctx context.Context, _ dlog.Logger, _ ids.WorkspaceID, _ workspaceapi.TurnEnds) error {
	if f.waiting != nil {
		close(f.waiting)
	}
	if f.awaitErr != nil {
		return f.awaitErr
	}
	select {
	case <-f.latch:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (f *fakeForkPoints) ForkPointStands(_ context.Context, _ dlog.Logger, _ ids.WorkspaceID, cut *conversationv1.ForkCut) error {
	f.checked = cut
	if f.onStands != nil {
		f.onStands()
	}
	return f.standsErr
}

func (f *fakeMerge) EnterTestService(ctx context.Context, run string) (context.Context, func(), error) {
	f.entered = append(f.entered, run)
	if f.enterErr != nil {
		return nil, nil, f.enterErr
	}
	on, cut := context.WithCancelCause(ctx)
	if f.restarts != nil {
		go func() {
			select {
			case <-f.restarts:
				cut(mergeapi.ErrTestServiceRestart)
			case <-on.Done():
			}
		}()
	}
	return on, func() { cut(nil) }, nil
}

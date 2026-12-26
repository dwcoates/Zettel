package turnpathtest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/state/accountstate"
	"zettel/daemon/internal/state/onscreenstate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/rowvalues"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/integration/fakeshim/shimfacts"
	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/chessboardrpc"
	"zettel/daemon/internal/classifier"
	"zettel/daemon/internal/commandcatalog"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/imageorigin"
	"zettel/daemon/internal/lockwatch"
	"zettel/daemon/internal/netstate"
	"zettel/daemon/internal/paint"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/prompts"
	"zettel/daemon/internal/promptstage"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/revealpace"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/startslots"
	"zettel/daemon/internal/tempdirs/tempdirstest"
	"zettel/daemon/internal/turnpath"
	"zettel/daemon/internal/unconfigured"
	"zettel/daemon/internal/viewquiet"
	"zettel/daemon/internal/vocab"
	"zettel/daemon/internal/wsm"
	"zettel/daemon/internal/wsm/wsmtest"
	"zettel/logging/clock/clocktest"
)

// Epoch is the instant every driver's clock starts at.
var Epoch = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// Outside is everything the turn path reaches outside itself, in memory: the
// real parts that hold no process, network or file of their own (the state
// client on an in-memory database, the slash-command catalogs, the loud
// faults, the start slots), and for every other component a fake that records
// what it was told on Told.
type Outside struct {
	// DB is the state client Deps.State is.
	DB wsm.DB
	// Clock is every part's one clock. It moves only when the test advances it.
	Clock *clocktest.Fake
	// Log holds every record of every part.
	Log *dlog.TestLogger
	// Told is every edge told to a component outside.
	Told *Told
	// Judge decides where a prompt submitted while a turn runs goes.
	Judge *Judge
	// Network is what a failed classification's words are judged by.
	Network *Network
	// Loud is the standing loud faults every Emacs is told.
	Loud *health.LoudFaults

	surfaces *dlog.TestSurfaces
	dirs     *workspaceDirs
	// pacing is the reveal pacer the feed was built on, nil until it is.
	pacing *revealpace.Pacer
}

// closePacing makes the reveal pacer's writes still owed, once no session can
// settle another block, and ends its goroutine.
func (o *Outside) closePacing() {
	if o.pacing != nil {
		o.pacing.Close()
	}
}

// newOutside builds the components outside the turn path.
func newOutside(t *testing.T) *Outside {
	t.Helper()
	surfaces := dlog.NewTestSurfaces()
	log := surfaces.Global().(*dlog.TestLogger)
	db := wsmtest.OpenMemory(t, wsm.WithLogger(log), wsm.WithTemporaryGuard(tempdirstest.Guard(t)))
	told := &Told{}
	return &Outside{
		DB: db, Clock: clocktest.NewFake(t, Epoch), Log: log, Told: told,
		Judge:   &Judge{verdict: classifier.Verdict{Route: classifier.RouteQueue, Reason: "the driver's judge queues"}},
		Network: &Network{told: told}, Loud: health.NewLoudFaults(log),
		surfaces: surfaces, dirs: &workspaceDirs{of: map[ids.WorkspaceID]string{}},
	}
}

// vocabularyDir is the repository's vocabulary (proto/vocab), which the views
// and the painter are built from: the one of the nearest directory above the
// test's own package, which its binary runs in, that holds one.
func vocabularyDir() (string, error) {
	start, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("find the vocabulary: %w", err)
	}
	for dir := start; ; dir = filepath.Dir(dir) {
		vocabulary := filepath.Join(dir, "proto", "vocab")
		if _, err := os.Stat(filepath.Join(vocabulary, vocab.RenderColorsFile)); err == nil {
			return vocabulary, nil
		}
		if dir == filepath.Dir(dir) {
			return "", fmt.Errorf("no directory above %s holds proto/vocab/%s", start, vocab.RenderColorsFile)
		}
	}
}

// deps is the turn path's dependencies on O, with SESSIONS as the sessions
// the watchers and the queue reach. Every field of turnpath.Deps is set but
// the two that are optional.
func (o *Outside) deps(ctx context.Context, t *testing.T, sessions func(turnpath.SessionWiring) (turnpath.Sessions, error)) turnpath.Deps {
	t.Helper()
	told := o.Told
	vocabDir, err := vocabularyDir()
	if err != nil {
		t.Fatalf("turnpathtest: %v", err)
	}
	colors, err := vocab.LoadRenderColors(vocabDir)
	if err != nil {
		t.Fatalf("turnpathtest: load the color vocabulary: %v", err)
	}
	classes, err := vocab.LoadPaintClasses(vocabDir)
	if err != nil {
		t.Fatalf("turnpathtest: load the paint classes: %v", err)
	}
	painter, err := paint.New(classes)
	if err != nil {
		t.Fatalf("turnpathtest: build the painter: %v", err)
	}
	images, err := imageorigin.New(o.Log)
	if err != nil {
		t.Fatalf("turnpathtest: build the image origin: %v", err)
	}
	resolveImage, err := feed.PathImageResolver(images.Register, o.Log)
	if err != nil {
		t.Fatalf("turnpathtest: build the image resolver: %v", err)
	}
	// ITS SWEEP IS NEVER RUN: a stalled lock shows as a step that never ends.
	stalls, err := lockwatch.New(lockwatch.Deps{Log: o.Log})
	if err != nil {
		t.Fatalf("turnpathtest: build the lock watchdog: %v", err)
	}
	// THE HEALTH REPORTER IS THE REAL ONE, over the state client the views are
	// shown every fault of, so a fault a watcher raises is drawn.
	var reporter health.Reporter
	return turnpath.Deps{
		Context: ctx, Log: o.surfaces, Clock: o.Clock, State: o.DB,
		Instance: instance, WorkspaceDir: o.dirs.resolve, Stalls: stalls,

		Colors: colors, Painter: painter, Quiet: viewquiet.New(quietTelemetry{told}),
		StripSentinels: prompts.SentinelStripper(o.Log), ResolveImage: resolveImage,

		TurnSpent: func(ws ids.WorkspaceID, spent footer.TurnSpent) { told.note("Deps.TurnSpent", ws, spent) },
		KeepAccountUsage: func(usage accountstate.AccountUsage) error {
			told.note("Deps.KeepAccountUsage", "", usage)
			return nil
		},

		RosterWrites: rosterWrites{told}, VisibilityTelemetry: visibilityTelemetry{told},
		LoudFaults: o.Loud, Network: o.Network,

		SlashCommands: commandcatalog.New(), Configuration: configuration{}, ResponseLinks: responseLinks{told},
		Home: "/home/user",

		Edges: edges{told}, MergeAsks: mergeAsks{told}, Measurements: measurements{told},

		Attention:          func() (turnpath.Attention, bool) { return attention{told}, true },
		Health:             func() (health.Reporter, bool) { return reporter, reporter != nil },
		Shims:              func() (turnpath.ShimReplacer, bool) { return shimReplacer{told}, true },
		WithheldStandDowns: func() (turnpath.WithheldRetrier, bool) { return withheld{told}, true },
		TurnEnded:          func(ws ids.WorkspaceID) { told.note("Deps.TurnEnded", ws, nil) },
		FellFree:           func(ws ids.WorkspaceID) { told.note("Deps.FellFree", ws, nil) },
		PublishHost:        func(ws ids.WorkspaceID) { told.note("Deps.PublishHost", ws, nil) },

		Judge: o.Judge, Submissions: submissions{told}, Verdicts: verdicts{told}, Stages: stages{told}, Finishes: finishes{}, Leases: leases{told},
		Merges: merges{}, Retirements: retirements{told}, GatePass: gatePass{told}, DrainRefusals: drainRefusals{told},
		RestartSlots: startslots.New(startSlots), StandingDown: func() bool { return false },

		FeedSources: func(status turnpath.Status) (turnpath.FeedSources, error) {
			var err error
			reporter, err = health.New(health.Deps{
				DB: turnpath.HealthState{DB: status.State}, Log: o.surfaces, Instance: instance, PID: os.Getpid(), Now: o.Clock.Now,
				Live:     func(ids.WorkspaceID) (exists, connected bool) { return true, true },
				BuildSHA: func() (string, error) { return shimfacts.DefaultBuildSHA, nil },
			})
			if err != nil {
				return turnpath.FeedSources{}, err
			}
			o.pacing, err = revealpace.Load(ctx, status.State, o.Log)
			if err != nil {
				return turnpath.FeedSources{}, err
			}
			return turnpath.FeedSources{
				Answers: answers{told}, Pacing: o.pacing, ChessBoards: chessBoards{}, SlackChannels: slackChannels{},
				AnswerSettled: func(ws ids.WorkspaceID, markdown string, _ int64) {
					told.note("FeedSources.AnswerSettled", ws, markdown)
				},
			}, nil
		},
		Observers: func(turnpath.Views) (turnpath.Observers, error) {
			return turnpath.Observers{
				Summaries: summaries{told}, CacheKeeper: cacheKeeper{told},
				RemoteControl: remoteControl{told},
				Resumptions: func(ws ids.WorkspaceID, report promptqueue.ResumeReport) {
					told.note("Observers.Resumptions", ws, report)
				},
			}, nil
		},
		Sessions: sessions,
	}
}

// instance is every driver's daemon instance.
const instance = "turnpathtest"

// startSlots is the vendor starts the drivers' pool admits at once.
const startSlots = 4

// workspaceDirs resolves the directories of the workspaces a driver
// registered.
type workspaceDirs struct {
	mu sync.Mutex
	of map[ids.WorkspaceID]string
}

func (d *workspaceDirs) set(ws ids.WorkspaceID, dir string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.of[ws] = dir
}

// resolve answers WS's directory, the state client's own error for one no
// workspace was registered with.
func (d *workspaceDirs) resolve(ws ids.WorkspaceID) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	dir, ok := d.of[ws]
	if !ok {
		return "", fmt.Errorf("turnpathtest: no workspace %s was registered", ws)
	}
	return dir, nil
}

// Judge is the scripted classifier.
type Judge struct {
	mu      sync.Mutex
	verdict classifier.Verdict
	err     error
}

// Rules has every later prompt judged VERDICT.
func (j *Judge) Rules(verdict classifier.Verdict) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.verdict, j.err = verdict, nil
}

// Fails has every later classification fail with ERR.
func (j *Judge) Fails(err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.err = err
}

// Judge implements classifier.Judge.
func (j *Judge) Judge(context.Context, string, string) (classifier.Verdict, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.verdict, j.err
}

// Prepare, Unprepare and Close implement classifier.Judge: the scripted judge
// starts no process ahead of a prompt.
func (*Judge) Prepare(ids.WorkspaceID, ids.TurnID) {}
func (*Judge) Unprepare(ids.TurnID)                {}
func (*Judge) Close()                              {}

// Network is the network's state: it is told every fault, and blames no
// failed classification on the network until the test says so.
type Network struct {
	told *Told

	mu      sync.Mutex
	verdict netstate.Verdict
}

// Blames has every later failed classification judged VERDICT.
func (n *Network) Blames(verdict netstate.Verdict) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.verdict = verdict
}

func (n *Network) Classify(context.Context, string) netstate.Verdict {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.verdict
}

func (n *Network) FaultOpened(ws ids.WorkspaceID, line health.FaultLine) {
	n.told.note("Network.FaultOpened", ws, line)
}

func (n *Network) FaultClosed(ws ids.WorkspaceID, id ids.FaultID) {
	n.told.note("Network.FaultClosed", ws, id)
}

// ---- the components that only record ----

type quietTelemetry struct{ *Told }

func (t quietTelemetry) CountViewRenderSkipped(view string) {
	t.note("Quiet.CountViewRenderSkipped", "", view)
}

type rosterWrites struct{ *Told }

func (t rosterWrites) ResultSink() sidebar.ResultSink {
	return func(ws ids.WorkspaceID, result *rowvalues.TurnResult) { t.note("RosterWrites.Result", ws, result) }
}

func (t rosterWrites) ViewedSink() sidebar.ViewedSink {
	return func(ws ids.WorkspaceID, arm string) { t.note("RosterWrites.Viewed", ws, arm) }
}

func (t rosterWrites) StatusChangeSink() sidebar.StatusChangeSink {
	return func(ws ids.WorkspaceID, at time.Time) { t.note("RosterWrites.StatusChange", ws, at) }
}

func (t rosterWrites) QueueLabelSink() sidebar.QueueLabelSink {
	return func(ws ids.WorkspaceID, label *workspacestate.QueueLabel) {
		t.note("RosterWrites.QueueLabel", ws, label)
	}
}

func (t rosterWrites) VisibilitySink() sidebar.VisibilitySink {
	return func(changes map[ids.WorkspaceID]onscreenstate.Visibility) {
		for ws, to := range changes {
			t.note("RosterWrites.Visibility", ws, to)
		}
	}
}

type visibilityTelemetry struct{ *Told }

func (t visibilityTelemetry) SetVisibilityCounts(counts map[visibilitystate.VisibilityReason]int) {
	t.note("VisibilityTelemetry.SetVisibilityCounts", "", counts)
}

func (t visibilityTelemetry) CountVisibilityChange(_, to onscreenstate.Visibility, _ visibilitystate.VisibilityReason) {
	t.note("VisibilityTelemetry.CountVisibilityChange", "", to)
}

func (t visibilityTelemetry) CountResultRead(by sidebar.ResultReadBy) {
	t.note("VisibilityTelemetry.CountResultRead", "", by)
}

// configuration reports every feature configured.
type configuration struct{}

func (configuration) For(ids.WorkspaceID) unconfigured.Gaps { return unconfigured.NoWorkspace{} }

type responseLinks struct{ *Told }

func (t responseLinks) AddResponseLinks(_ context.Context, ws ids.WorkspaceID, urls []string, _ string) error {
	t.note("ResponseLinks.AddResponseLinks", ws, urls)
	return nil
}

type edges struct{ *Told }

func (t edges) NeedsInput(ws ids.WorkspaceID)          { t.note("Edges.NeedsInput", ws, nil) }
func (t edges) TurnStarted(ws ids.WorkspaceID)         { t.note("Edges.TurnStarted", ws, nil) }
func (t edges) TurnEnded(ws ids.WorkspaceID)           { t.note("Edges.TurnEnded", ws, nil) }
func (t edges) TurnEndedUnobserved(ws ids.WorkspaceID) { t.note("Edges.TurnEndedUnobserved", ws, nil) }

type mergeAsks struct{ *Told }

func (t mergeAsks) OnPermission(ws ids.WorkspaceID, _ *conversationv1.AgentId, p *conversationv1.AgentPermission) {
	t.note("MergeAsks.OnPermission", ws, p)
}

func (t mergeAsks) OnQuestion(ws ids.WorkspaceID, _ *conversationv1.AgentId, q *conversationv1.AgentQuestion) {
	t.note("MergeAsks.OnQuestion", ws, q)
}

type measurements struct{ *Told }

func (t measurements) FoldShimMeasurements(ws ids.WorkspaceID, m *shimv1.ShimMeasurements) {
	t.note("Measurements.FoldShimMeasurements", ws, m)
}

type attention struct{ *Told }

func (t attention) Notify(_ context.Context, ws ids.WorkspaceID, note sessionapi.HostNotification) error {
	t.note("Attention.Notify", ws, note)
	return nil
}

func (t attention) AsksSettled(_ context.Context, ws ids.WorkspaceID) error {
	t.note("Attention.AsksSettled", ws, nil)
	return nil
}

type shimReplacer struct{ *Told }

func (t shimReplacer) ShimReported(ws ids.WorkspaceID, build string) {
	t.note("Shims.ShimReported", ws, build)
}

func (t shimReplacer) BounceShim(_ context.Context, ws ids.WorkspaceID, reason rollout.RelaunchReason, _ bool, _ func(context.Context), _ func(error)) (bounce.Decision, error) {
	t.note("Shims.BounceShim", ws, reason)
	return bounce.Decision{}, nil
}

type withheld struct{ *Told }

func (t withheld) RetryWithheld(ws ids.WorkspaceID) {
	t.note("WithheldStandDowns.RetryWithheld", ws, nil)
}

type submissions struct{ *Told }

func (t submissions) CountPromptSubmitted(origin conversationv1.PromptOrigin) {
	t.note("Submissions.CountPromptSubmitted", "", origin)
}

type verdicts struct{ *Told }

func (t verdicts) ObserveVerdict(process classifier.Process, _ bool, _ time.Duration) {
	t.note("Verdicts.ObserveVerdict", "", process)
}

type stages struct{ *Told }

func (t stages) ObservePromptStage(stage promptstage.Stage, _ time.Duration) {
	t.note("Stages.ObservePromptStage", "", stage)
}

// finishes has no standing finish request.
type finishes struct{}

func (finishes) FinishDue(context.Context, ids.WorkspaceID) (bool, error) { return false, nil }

type leases struct{ *Told }

func (t leases) LeaseChanged(ws ids.WorkspaceID) { t.note("Leases.LeaseChanged", ws, nil) }

// merges has no turn that asked for a merge.
type merges struct{}

func (merges) TakeRequestingTurn(ids.WorkspaceID, ids.TurnID) bool { return false }

type retirements struct{ *Told }

func (t retirements) HeldPromptRetired(ws ids.WorkspaceID) {
	t.note("Retirements.HeldPromptRetired", ws, nil)
}

type gatePass struct{ *Told }

func (t gatePass) AwaitServedGate(_ context.Context, ws ids.WorkspaceID) (promptqueue.ServedGate, bool, error) {
	return servedGate{Told: t.Told, ws: ws}, true, nil
}

func (t gatePass) TellColdGatePassFailed(_ context.Context, _, ws ids.WorkspaceID, pass promptapi.GatePass) {
	t.note("GatePass.TellColdGatePassFailed", ws, pass.Err)
}

// servedGate is the gate of a workspace the path serves, whose every pass
// brings the session up.
type servedGate struct {
	*Told
	ws ids.WorkspaceID
}

func (g servedGate) Pass(context.Context) promptapi.GatePass {
	g.note("ServedGate.Pass", g.ws, nil)
	return promptapi.GatePass{End: promptapi.GatePassUp}
}

type drainRefusals struct{ *Told }

func (t drainRefusals) NoteRefusal(ws ids.WorkspaceID) { t.note("DrainRefusals.NoteRefusal", ws, nil) }

type answers struct{ *Told }

func (t answers) AnswerProse(ws ids.WorkspaceID, _ ids.TurnID, markdown string) {
	t.note("Answers.AnswerProse", ws, markdown)
}

func (t answers) PromptFolded(ws ids.WorkspaceID, turn, _ ids.TurnID) {
	t.note("Answers.PromptFolded", ws, turn)
}

func (t answers) TurnAnswered(ws ids.WorkspaceID, _ ids.TurnID, markdown string) {
	t.note("Answers.TurnAnswered", ws, markdown)
}

func (t answers) TurnEnded(ws ids.WorkspaceID, turn ids.TurnID) {
	t.note("Answers.TurnEnded", ws, turn)
}

// chessBoards draws an empty board.
type chessBoards struct{}

func (chessBoards) Board(chessboardrpc.Session, unconfigured.Gaps) *frontendv1.FeedChessBoard {
	return &frontendv1.FeedChessBoard{}
}

func (chessBoards) View(chessboardrpc.Session) *frontendv1.FeedChessBoard {
	return &frontendv1.FeedChessBoard{}
}

// slackChannels knows no channel.
type slackChannels struct{}

func (slackChannels) ChannelIDs() map[string]string { return nil }

type summaries struct{ *Told }

func (t summaries) OnContextReset(ws ids.WorkspaceID) { t.note("Summaries.OnContextReset", ws, nil) }
func (t summaries) OnVendorTitle(ws ids.WorkspaceID, title string) {
	t.note("Summaries.OnVendorTitle", ws, title)
}

type remoteControl struct{ *Told }

func (t remoteControl) OnRemoteControlBridged(ws ids.WorkspaceID, bridge string) {
	t.note("RemoteControl.OnRemoteControlBridged", ws, bridge)
}

type cacheKeeper struct{ *Told }

func (t cacheKeeper) OnCacheLapse(ws ids.WorkspaceID, lapse *conversationv1.SessionCacheLapse) {
	t.note("CacheKeeper.OnCacheLapse", ws, lapse)
}

func (t cacheKeeper) OnKeepaliveFailed(ws ids.WorkspaceID, failed *conversationv1.SessionKeepaliveFailed) {
	t.note("CacheKeeper.OnKeepaliveFailed", ws, failed)
}

func (t cacheKeeper) TurnClosed(ws ids.WorkspaceID) { t.note("CacheKeeper.TurnClosed", ws, nil) }
func (t cacheKeeper) ShimDeparted(ws ids.WorkspaceID) {
	t.note("CacheKeeper.ShimDeparted", ws, nil)
}
func (t cacheKeeper) SessionUp(ws ids.WorkspaceID) { t.note("CacheKeeper.SessionUp", ws, nil) }
func (t cacheKeeper) SessionFree(ws ids.WorkspaceID, workEnded bool) {
	t.note("CacheKeeper.SessionFree", ws, workEnded)
}

func (t cacheKeeper) ShimHoldChanged(ws ids.WorkspaceID) {
	t.note("CacheKeeper.ShimHoldChanged", ws, nil)
}

func (t cacheKeeper) SettingsVisitStarted(ws ids.WorkspaceID, at time.Time) {
	t.note("CacheKeeper.SettingsVisitStarted", ws, at)
}

type turnBanners struct{ *Told }

func (t turnBanners) OnTurnEnded(ws ids.WorkspaceID, turn ids.TurnID, _ promptstate.TurnClose) {
	t.note("TurnBanners.OnTurnEnded", ws, turn)
}

type commits struct{ *Told }

func (t commits) TurnClosed(ws ids.WorkspaceID) { t.note("Commits.TurnClosed", ws, nil) }

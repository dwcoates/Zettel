package turnpath

import (
	"context"
	"fmt"
	"strings"
	"time"

	"zettel/daemon/internal/state/accountstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/classifier"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/lockwatch"
	"zettel/daemon/internal/paint"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/promptstage"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/sessionwatcher"
	"zettel/daemon/internal/startslots"
	"zettel/daemon/internal/unconfigured"
	"zettel/daemon/internal/viewquiet"
	"zettel/daemon/internal/vocab"
	"zettel/daemon/internal/wsm"
	"zettel/logging/clock"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// Deps is everything the turn path reaches outside itself. Every field is
// REQUIRED unless its own comment says it is optional: New refuses a missing
// one by its name.
type Deps struct {
	// Context bounds the reads New makes of the state client.
	Context context.Context
	// Log is the daemon's logging surface.
	Log dlog.Surfaces
	// Clock is the one clock every part reads and waits on.
	Clock Clock
	// State is the state client as it stands before any view is built. The
	// parts built after the fault surfaces write through Status.State, which
	// observes it, and the prompt queue through Sessions.State.
	State wsm.DB
	// Instance is this daemon process's identity (feed.Deps.Instance).
	Instance ids.InstanceID
	// WorkspaceDir resolves a workspace's directory.
	WorkspaceDir func(ws ids.WorkspaceID) (string, error)
	// Stalls is the lock stall watchdog the view resolvers, the watchers and the
	// queue register their hot locks with.
	Stalls lockwatch.Registry

	// ---- what every view draws with ----

	// Colors is the loaded color vocabulary.
	Colors vocab.RenderColors
	// Painter highlights the feed's code.
	Painter paint.Painter
	// Quiet stops the views nobody can see.
	Quiet *viewquiet.Gate
	// StripSentinels removes the metaprompt sentinels from the text the feed
	// draws.
	StripSentinels func(string) string
	// ResolveImage turns an image reference into a src the feed can draw.
	ResolveImage feed.ImageResolver

	// ---- the footer's ----

	// TurnSpent is told every main turn's spend.
	TurnSpent func(ws ids.WorkspaceID, spent footer.TurnSpent)
	// KeepAccountUsage keeps an account root's usage durable.
	KeepAccountUsage func(accountstate.AccountUsage) error

	// ---- the roster's ----

	// RosterWrites makes the roster's durable writes off its callers.
	RosterWrites RosterWrites
	// VisibilityTelemetry counts the roster's visibility changes.
	VisibilityTelemetry sidebar.VisibilityTelemetry

	// ---- the faults' ----

	// LoudFaults is the standing set of loud faults every Emacs is told.
	LoudFaults *health.LoudFaults
	// Network is the network's state: it is told every fault, beside the views,
	// and says whether a failed classification was the network's.
	Network Network

	// ---- the feed's ----

	// SlashCommands is the sessions' slash-command catalogs, which the watchers
	// fill and the feed marks in a user prompt.
	SlashCommands SlashCommands
	// Configuration reports a feature the user has not configured.
	Configuration unconfigured.Monitor
	// ResponseLinks stores the web links a response names.
	ResponseLinks feed.ResponseLinkSink
	// Home is the user's home directory, which a skill link is spelled from.
	Home string

	// ---- the watchers' ----

	// Edges is told the turns' starts and ends and the asks (wsedges.Hub).
	Edges Edges
	// MergeAsks is the open asks as the merge queue reads them.
	MergeAsks sessionwatcher.MergeSink
	// Measurements folds the shims' own measurements into the metrics.
	Measurements sessionwatcher.MeasurementsSink

	// ---- the lifecycle sink's, each built after the turn path ----

	// Attention is the workspace verbs, false until they are built.
	Attention func() (Attention, bool)
	// Health is the health reporter, false until it is built.
	Health func() (health.Reporter, bool)
	// Shims is the rollout controller, false until it is built.
	Shims func() (ShimReplacer, bool)
	// WithheldStandDowns is the drain controller, false until it is built.
	WithheldStandDowns func() (WithheldRetrier, bool)
	// TurnEnded is told each turn's end after the queue closed it.
	TurnEnded func(ws ids.WorkspaceID)
	// FellFree is told each workspace that fell free.
	FellFree func(ws ids.WorkspaceID)
	// PublishHost republishes a workspace's host view.
	PublishHost func(ws ids.WorkspaceID)

	// ---- the prompt queue's (promptqueue.Deps says what each is) ----

	Judge         classifier.Judge
	Submissions   promptqueue.SubmissionTelemetry
	Verdicts      promptqueue.VerdictTelemetry
	Stages        promptstage.Recorder
	Finishes      promptqueue.StandingFinishes
	Leases        promptqueue.LeaseWatcher
	Merges        promptqueue.MergeRequests
	Retirements   promptqueue.Retirements
	GatePass      promptqueue.GatePasser
	DrainRefusals promptqueue.RefusalNoter
	RestartSlots  *startslots.Pool
	StandingDown  func() bool

	// ---- what is built out of the views, at its place in the order ----

	// FeedSources builds what the feed draws from, once the footer, the topbar
	// and the roster stand and every fault reaches them.
	FeedSources func(Status) (FeedSources, error)
	// Observers builds what follows the four views, once the feed stands.
	Observers func(Views) (Observers, error)
	// Sessions builds the sessions the watchers and the queue reach, once the
	// watchers' sinks stand.
	Sessions func(SessionWiring) (Sessions, error)
}

// Clock is the one clock of the turn path (clock.System in production).
type Clock interface {
	clock.Clock
	clock.Scheduler
	// WithTimeout bounds a part's local call by this clock (footer.Clock).
	WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// RosterWrites is the roster's durable write sinks.
type RosterWrites interface {
	ResultSink() sidebar.ResultSink
	ViewedSink() sidebar.ViewedSink
	StatusChangeSink() sidebar.StatusChangeSink
	VisibilitySink() sidebar.VisibilitySink
}

// Network is the network's state (netstate.Monitor).
type Network interface {
	health.FaultSink
	promptqueue.Network
}

// SlashCommands is the one table of the sessions' slash commands
// (commandcatalog.Catalogs).
type SlashCommands interface {
	sessionwatcher.CommandCatalogSink
	Catalog(ws ids.WorkspaceID) (*conversationv1.SessionCommandCatalog, bool)
}

// Edges is told the edges other workspaces' agents follow (wsedges.Hub).
type Edges interface {
	sessionwatcher.AsksSink
	promptqueue.TurnEdges
}

// FeedSources is what Deps.FeedSources built. Every field is REQUIRED unless
// its own comment says it is optional (feed.Deps says what each is).
type FeedSources struct {
	Answers       feed.AnswerSink
	AnswerSettled func(ws ids.WorkspaceID, markdown string, settledAtMs int64)
	Pacing        feed.RevealPacing
	ChessBoards   feed.ChessBoards
	SlackChannels feed.SlackChannelSource
	// SlackSubdomain is OPTIONAL: empty links no channel.
	SlackSubdomain string
}

// CacheKeeper is the backlogged workspaces' cache keeper (cachelapse.Keeper),
// as the watchers, the roster, the lifecycle sink and the queue tell it.
type CacheKeeper interface {
	sessionwatcher.CacheLapseSink
	promptqueue.CacheClocks
	sessionUpNotifiee
	// ShimHoldChanged is told a workspace's shim hold moved.
	ShimHoldChanged(ws ids.WorkspaceID)
	// SettingsVisitStarted is told a settings pick started a shim.
	SettingsVisitStarted(ws ids.WorkspaceID, at time.Time)
}

// Observers is what Deps.Observers built. Every field is REQUIRED.
type Observers struct {
	// Summaries keeps the workspaces' summaries, which a /clear drops.
	Summaries sessionwatcher.SummarySink
	// RemoteControl keeps the bridge session a shim announces.
	RemoteControl sessionwatcher.RemoteControlSink
	// CacheKeeper keeps the backlogged workspaces' caches warm.
	CacheKeeper CacheKeeper
	// Resumptions is told what became of each owed resumption
	// (promptqueue.Deps.Resumptions).
	Resumptions func(ws ids.WorkspaceID, report promptqueue.ResumeReport)
}

// Sessions is what Deps.Sessions built: the live sessions, as the feed and the
// queue reach them, and what the queue tells of a turn's end. Every field is
// REQUIRED (promptqueue.Deps says what the queue's own are).
type Sessions struct {
	// State is the state client the queue writes through.
	State wsm.DB
	// History reads a session's record for the feed.
	History History

	Client         promptqueue.ClientFunc
	Watcher        promptqueue.WatcherFunc
	Revive         promptqueue.ReviveFunc
	SessionStarted func(ws ids.WorkspaceID) bool
	SessionAbsent  func(ws ids.WorkspaceID) bool
	StandDowns     func(ws ids.WorkspaceID) uint64
	ColdGate       promptqueue.ColdGateFunc
	TurnBanners    promptqueue.TurnBanners
	Commits        promptqueue.CommitRecounter
}

// requirement is one field a caller must have set.
type requirement struct {
	name string
	set  bool
}

// refuseMissing refuses the unset ones of FIELDS, each named under OF.
func refuseMissing(of string, fields []requirement) error {
	var missing []string
	for _, f := range fields {
		if !f.set {
			missing = append(missing, of+"."+f.name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("turnpath: %s is required", strings.Join(missing, ", "))
}

func (d Deps) refuseMissing() error {
	return refuseMissing("Deps", []requirement{
		{"Context", d.Context != nil},
		{"Log", d.Log != nil},
		{"Clock", d.Clock != nil},
		{"State", d.State != nil},
		{"Instance", d.Instance != ""},
		{"WorkspaceDir", d.WorkspaceDir != nil},
		{"Stalls", d.Stalls != nil},
		{"Colors", len(d.Colors.Colors) > 0},
		{"Painter", d.Painter != nil},
		{"Quiet", d.Quiet != nil},
		{"StripSentinels", d.StripSentinels != nil},
		{"ResolveImage", d.ResolveImage != nil},
		{"TurnSpent", d.TurnSpent != nil},
		{"KeepAccountUsage", d.KeepAccountUsage != nil},
		{"RosterWrites", d.RosterWrites != nil},
		{"VisibilityTelemetry", d.VisibilityTelemetry != nil},
		{"LoudFaults", d.LoudFaults != nil},
		{"Network", d.Network != nil},
		{"SlashCommands", d.SlashCommands != nil},
		{"Configuration", d.Configuration != nil},
		{"ResponseLinks", d.ResponseLinks != nil},
		{"Home", d.Home != ""},
		{"Edges", d.Edges != nil},
		{"MergeAsks", d.MergeAsks != nil},
		{"Measurements", d.Measurements != nil},
		{"Attention", d.Attention != nil},
		{"Health", d.Health != nil},
		{"Shims", d.Shims != nil},
		{"WithheldStandDowns", d.WithheldStandDowns != nil},
		{"TurnEnded", d.TurnEnded != nil},
		{"FellFree", d.FellFree != nil},
		{"PublishHost", d.PublishHost != nil},
		{"Judge", d.Judge != nil},
		{"Submissions", d.Submissions != nil},
		{"Verdicts", d.Verdicts != nil},
		{"Stages", d.Stages != nil},
		{"Finishes", d.Finishes != nil},
		{"Leases", d.Leases != nil},
		{"Merges", d.Merges != nil},
		{"Retirements", d.Retirements != nil},
		{"GatePass", d.GatePass != nil},
		{"DrainRefusals", d.DrainRefusals != nil},
		{"RestartSlots", d.RestartSlots != nil},
		{"StandingDown", d.StandingDown != nil},
		{"FeedSources", d.FeedSources != nil},
		{"Observers", d.Observers != nil},
		{"Sessions", d.Sessions != nil},
	})
}

func (s FeedSources) refuseMissing() error {
	return refuseMissing("FeedSources", []requirement{
		{"Answers", s.Answers != nil},
		{"AnswerSettled", s.AnswerSettled != nil},
		{"Pacing", s.Pacing != nil},
		{"ChessBoards", s.ChessBoards != nil},
		{"SlackChannels", s.SlackChannels != nil},
	})
}

func (o Observers) refuseMissing() error {
	return refuseMissing("Observers", []requirement{
		{"Summaries", o.Summaries != nil},
		{"CacheKeeper", o.CacheKeeper != nil},
		{"RemoteControl", o.RemoteControl != nil},
		{"Resumptions", o.Resumptions != nil},
	})
}

func (s Sessions) refuseMissing() error {
	return refuseMissing("Sessions", []requirement{
		{"State", s.State != nil},
		{"History", s.History != nil},
		{"Client", s.Client != nil},
		{"Watcher", s.Watcher != nil},
		{"Revive", s.Revive != nil},
		{"SessionStarted", s.SessionStarted != nil},
		{"SessionAbsent", s.SessionAbsent != nil},
		{"StandDowns", s.StandDowns != nil},
		{"ColdGate", s.ColdGate != nil},
		{"TurnBanners", s.TurnBanners != nil},
		{"Commits", s.Commits != nil},
	})
}

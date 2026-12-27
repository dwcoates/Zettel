// Package turnpath composes the daemon's TURN PATH: the parts a turn passes
// through between a prompt's submission and the pages that draw it. They are
// the feed, footer, sidebar and topbar resolvers, the children tracker that
// draws into three of them, the prompt queue, the lifecycle sink that carries
// a session watcher's edges to the queue, and the sessionwatcher.Sinks every
// watcher writes.
//
// IT COMPOSES AND HOLDS NO POLICY. What a part does is the part's own
// package's; what this package owns is which part is told of which edge, and
// in what order the parts are built and bound. The daemon's composition root
// (cmd/zettel) builds the production daemon through New, and so does every
// test of the turn path (turnpathtest), so there is one wiring and no
// second one for a test to pass against. Nothing else may import the package
// (src/daemon/reposcans/daemonrules holds it to that).
//
// # The boundary
//
// Everything outside arrives through Deps. That is the state client, the
// session fleet (how a workspace's shim client and watcher are obtained), the
// clock, the logs, the cache keeper, the merge queue, the network, and every
// component a view or the queue tells of an edge. Nothing here improvises a
// stand-in: a missing required dependency is refused by its name.
//
// THE LIFECYCLE SINK IS INSIDE, although half of what it reaches is not,
// because it is the only way a watcher's turn end reaches the prompt queue.
// Left in the composition root, every test of a turn's end would need a second
// sink of its own. What it reaches outside (the health reporter, the rollout
// and drain controllers, the workspace verbs) arrives as functions that answer
// false until the component is built, as the composition root always had it.
//
// # Why Deps holds builders
//
// The graph interleaves the two sides of the boundary. The feed takes answers
// to a chat service that draws into the roster; the watchers' sinks hold a
// cache keeper that reads the topbar; the queue takes the session fleet, which
// is built from the sinks. So New runs in stages and calls a builder of Deps
// between them, handing it what stands so far:
//
//  1. The footer, the topbar and the roster, and the state client that shows
//     them every fault. FeedSources then builds what the feed draws from.
//  2. The feed and the children tracker. Observers then builds what follows
//     the views: the summaries and the cache keeper.
//  3. The lifecycle sink and the watchers' sinks. Sessions then builds the
//     session fleet.
//  4. The prompt queue.
//
// The alternative was a flat Deps with a late-bound forwarder for each of
// those edges, which would make every one of them an edge that can be reached
// before it is bound. A stage cannot run before what it is handed exists.
//
// THE FORWARDERS LEFT HERE are the edges that do point backwards between two
// parts (forward.go, fans.go): the footer's to the roster and the queue, the
// roster's to the children tracker and the cache keeper, the feed's to the
// fleet, and the fleet's to the queue. New binds each as soon as its target
// exists, and nothing raises one of those edges before New returns.
package turnpath

import (
	"context"
	"fmt"

	"zettel/daemon/internal/children"
	"zettel/daemon/internal/latestwrite"
	"zettel/daemon/internal/opentabs"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/resolve/topbar"
	"zettel/daemon/internal/sessionwatcher"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/wsm"
	"zettel/shared/ids"
)

// Status is the views that draw a workspace's status, with every fault
// reaching them.
type Status struct {
	Footer  footer.Resolver
	Topbar  topbar.Resolver
	Sidebar sidebar.Resolver
	// State is Deps.State with every fault it opens and closes shown on the
	// views. Every component built from here on takes it, so a fault opened
	// anywhere is drawn.
	State wsm.DB
	// BringingUp tells both status surfaces a session is starting, or is not.
	BringingUp func(ws ids.WorkspaceID, underWay bool)
	// Replacing tells both status surfaces a shim is being replaced, or is not.
	Replacing func(ws ids.WorkspaceID, underWay bool)
}

// Views is the four views and the children tracker.
type Views struct {
	Status
	Feed feed.Resolver
	// Children draws each workspace's children, and lists the workspaces it is
	// subscribed to.
	Children *children.Tracker
	// Summaries takes a workspace's summary to the topbar and to its parent.
	Summaries interface {
		SetSummary(ws ids.WorkspaceID, summary workspacestate.WorkspaceSummary)
	}
}

// SessionWiring is what a session's bring-up and its watcher are wired with.
type SessionWiring struct {
	Views
	// Sinks is what every session watcher writes.
	Sinks sessionwatcher.Sinks
	// SessionUp is told a session came up on a workspace.
	SessionUp func(ws ids.WorkspaceID)
	// ColdGateChanged is told a workspace's cold gate was raised or is gone.
	ColdGateChanged func(ws ids.WorkspaceID)
	// ShimLoading is told every step of a workspace's bring-up.
	ShimLoading func(ws ids.WorkspaceID, step opentabs.Step)
	// Deliveries holds a workspace's deliveries while a fork is made of it.
	Deliveries interface {
		Exclusively(ctx context.Context, ws ids.WorkspaceID, what string, perform func(context.Context) error) error
	}
}

// Path is the composed turn path.
type Path struct {
	SessionWiring
	// Queue is the prompt queue.
	Queue promptqueue.Service
}

// New composes the turn path. Its parts are built and bound in one fixed
// order, which the package comment gives; a builder of deps that fails ends it
// with that builder's own error.
func New(deps Deps) (*Path, error) {
	if err := deps.refuseMissing(); err != nil {
		return nil, err
	}
	log := deps.Log.Global()

	// ---- the views that draw a status ----

	// THE VENDOR SERVING AGAIN RELEASES THE PROMPTS a mid-session vendor block
	// held after reconnect (promptqueue/vendorblock.go). The footer is the one
	// accumulation that edge is read from, and the queue it tells is built
	// later, so the edge rides a forwarder bound once the queue exists.
	vendorServes := &vendorServesForwarder{log: log}
	// THE USAGE LINE IS THE ACCOUNT'S AND OUTLIVES THE DAEMON (owner ruling,
	// 2026-10-06): the last figures kept per account root are drawn from the
	// first view, and every change is kept again.
	usages, err := deps.State.AccountUsages(deps.Context)
	if err != nil {
		return nil, fmt.Errorf("zettel: read the kept account usage: %w", err)
	}
	// THE ROSTER PROJECTS THE FOOTER'S STATUS, so the footer tells it each
	// status edge. The roster is built after the footer (it takes the footer
	// as its status source), so the edge rides a forwarder bound once it is.
	statusChanged := &statusChangedForwarder{log: log}
	shimHolds := &shimHoldForwarder{log: log}
	// HISTORY IS SERVED BY THE FLEET, built after every view: the footer reads a
	// running turn back through it at attach, the feed on a reader's request.
	history := &historyForwarder{}
	footerOpts := []footer.Option{
		footer.WithTurnRecords(deps.State),
		footer.WithTurnHistory(history),
		footer.WithClock(deps.Clock),
		footer.WithQuiet(deps.Quiet),
		footer.WithStalls(deps.Stalls),
		footer.WithVendorServes(vendorServes.VendorServes),
		footer.WithStatusChanged(statusChanged.StatusChanged),
		footer.WithAccountUsages(usages),
		footer.WithAccountUsageSink(deps.KeepAccountUsage),
		footer.WithTurnSpent(deps.TurnSpent),
		footer.WithWorkspaceDir(deps.WorkspaceDir),
	}
	footerResolver, err := footer.New(deps.Colors, deps.Log, footerOpts...)
	if err != nil {
		return nil, fmt.Errorf("zettel: build the footer resolver: %w", err)
	}
	// THE TOPBAR IS BUILT BEFORE THE FEED, which raises onto its warning chip
	// every row it cannot place, and before the fault hook, which raises the
	// faults the topbar carries (a failed deploy) onto every strip.
	// THE CONTROLS OUTLIVE THE SHIM: the topbar keeps them in wsm (layout 89).
	topbarResolver, err := topbar.New(deps.Colors, deps.Log,
		topbar.WithClock(deps.Clock), topbar.WithSelectionStore(deps.State),
		topbar.WithQuiet(deps.Quiet), topbar.WithWorkspaceDir(deps.WorkspaceDir),
		topbar.WithStalls(deps.Stalls))
	if err != nil {
		return nil, fmt.Errorf("zettel: build the topbar resolver: %w", err)
	}
	// EVERY FAULT REACHES THE FOOTER (the owner's ruling of 2026-09-13). The
	// footer learns about faults from the ONE place faults are written —
	// the state client every raise site shares — rather than from plumbing
	// beside each raise, which is how three fault kinds came to have a footer
	// path and sixteen did not. Every collaborator built below takes the
	// decorated client, so a fault opened anywhere lands on the strip. The
	// loud faults (health.FaultLoudLine) reach every Emacs as the standing
	// loud faults on its WatchDaemon stream through the same hook (owner
	// request, 2026-09-28).
	// THE ROSTER IS BUILT BEFORE THE HOOK because it is one of the hook's
	// surfaces: the network fault reaches it through the same door as the
	// footer. It raises no fault itself, so it needs no decorated client.
	// THE CHILDREN TRACKER draws into the feed resolver built below, so the
	// roster reaches it late-bound (childrenForwarder).
	childrenRef := &childrenForwarder{}
	sidebarResolver, err := sidebar.New(deps.Colors, deps.Log, footerResolver,
		sidebar.WithClock(deps.Clock),
		sidebar.WithRegistrySink(childrenRef.SetRegistry),
		sidebar.WithMarkSink(childrenRef.SetMark),
		// THE ROSTER'S LAST TURN RESULT IS DURABLE: a daemon that did not see a
		// workspace's turn end draws its row as it stood, not `ready`. SO IS THE
		// INSTANT ITS STATUS LAST CHANGED: a restart still ranks the row by it.
		// SO IS EVERY WORKSPACE'S VISIBILITY: a boot and a deploy read it before
		// they allocate anything (workspacestate.Workspace.Visibility).
		sidebar.WithResultSink(deps.RosterWrites.ResultSink()),
		sidebar.WithViewedSink(deps.RosterWrites.ViewedSink()),
		sidebar.WithStatusChangeSink(deps.RosterWrites.StatusChangeSink()),
		// AND EVERY MERGE'S LABEL IN ITS QUEUE: its row's timer counts from it.
		sidebar.WithVisibilitySink(deps.RosterWrites.VisibilitySink()),
		// THE SHIM HOLD REACHES THE CACHE KEEPER, built after the roster, so
		// late-bound (shimHoldForwarder).
		sidebar.WithShimHoldSink(shimHolds.ShimHoldChanged),
		sidebar.WithVisibilityTelemetry(deps.VisibilityTelemetry),
		sidebar.WithQuiet(deps.Quiet),
		sidebar.WithStalls(deps.Stalls))
	if err != nil {
		return nil, fmt.Errorf("zettel: build the sidebar resolver: %w", err)
	}
	statusChanged.Bind(sidebarResolver)
	// POSTED: the topbar states a context fill under its own lock, which
	// must never wait on the roster's render (sidebar combine.go).
	topbarResolver.BindContextTokens(sidebarResolver.Posting().SetContextTokens)
	faultSurfaces := newFaultSurfaces(footerResolver, sidebarResolver, deps.LoudFaults)
	// THE NETWORK'S STATE HANGS OFF THE SAME DOOR: a shim's network fault
	// opening and closing is what says the network is down and restored
	// (netstate), beside the daemon's own evidence.
	faultsReported, err := observeFaults(deps.State, faultSinks{faultSurfaces, deps.Network}, deps.Log)
	if err != nil {
		return nil, fmt.Errorf("zettel: observe the faults: %w", err)
	}
	status := Status{
		Footer: footerResolver, Topbar: topbarResolver, Sidebar: sidebarResolver,
		// ONE BRING-UP, ONE CALL, BOTH SURFACES. The roster draws a bring-up as
		// its availability and the footer as the bring-up window of a route never
		// seen (ladder.AwaitingBringUp), which the roster then projects; telling
		// them from one closure keeps the two from standing on different facts.
		BringingUp: onBothStatusSurfaces(footerResolver.SetBringingUp, sidebarResolver.SetBringingUp),
		// A RELAUNCH'S REPLACEMENT IS ONE FACT ON BOTH SURFACES too: the footer
		// draws no fault for the stood-down link, and the roster, which projects
		// the footer, keeps the session live.
		Replacing: onBothStatusSurfaces(footerResolver.SetReplacing, sidebarResolver.SetReplacing),
		State:     faultsReported,
	}

	// ---- the feed ----

	sources, err := deps.FeedSources(status)
	if err != nil {
		return nil, err
	}
	if err := sources.refuseMissing(); err != nil {
		return nil, err
	}
	// THE FEED RESOLVER IS BUILT AFTER THE DECORATION, and that ordering is the
	// wiring. It raises the `final_answer_unresolved` fault when a turn concludes
	// with no green answer standing, and it must raise it into the SAME state
	// client every other site raises into — the decorated one — or the fault
	// would be recorded and reach no footer.
	state := status.State
	feedResolver, err := feed.New(feed.Deps{
		Log:       deps.Log,
		Instance:  deps.Instance,
		Quiet:     deps.Quiet,
		Now:       deps.Clock.Now,
		Scheduler: deps.Clock,
		Answers:   sources.Answers,
		// HISTORY IS READ ONLY ON A READER'S REQUEST, from the workspace's
		// shim, through the fleet built below (forward.go).
		History: history,
		// A CROSS-SESSION MESSAGE'S OTHER END is read through the same fleet,
		// and named by the workspace's own display name, which a purged
		// workspace's record keeps after it goes (wsm.DB.WorkspaceName).
		PeerDeliveries: history,
		VendorTasks:    history,
		WorkspaceName: func(id ids.WorkspaceID) (string, error) {
			return state.WorkspaceName(context.Background(), id)
		},
		Stalls:         deps.Stalls,
		WorkspaceDir:   deps.WorkspaceDir,
		Painter:        deps.Painter,
		StripSentinels: deps.StripSentinels,
		// An image reference is turned into a source on the daemon's own
		// image origin (`path`) or answered verbatim (`url`); an unset arm
		// is refused loudly rather than drawn as an empty src.
		ResolveImage: deps.ResolveImage,
		// A REPLAYED TURN WHOSE PAGE CARRIES NO TERMINAL is ended from its
		// durable close, the record the prompt queue's door wrote.
		TurnCloses:    state.TurnCloses,
		TurnAddresses: state.TurnAddresses,
		TurnSenders:   state.TurnSenders,
		// A TURN AN EARLIER DAEMON OPENED is drawn live from its record.
		OpenTurns: state.OpenTurns,
		// A MERGE'S BUBBLE is drawn again by a new daemon from this record.
		DurableRows:     state,
		DecodeStoredRow: wsm.DecodeDurableFeedRow,
		Faults:          state,
		// A ROLLED-BACK TURN STAYS ROLLED BACK across a restart.
		RolledBack: state,
		SignedIn:   state,
		// A CONNECTION FAILURE THE NETWORK ANSWERED stays answered too.
		Reconnected:    state,
		PullReferences: state,
		Configuration:  deps.Configuration,
		SlackChannels:  sources.SlackChannels,
		SlackSubdomain: sources.SlackSubdomain,
		// A WEB LINK A RESPONSE NAMES becomes a reference link of its workspace.
		ResponseLinks: deps.ResponseLinks,
		// THE FOOTER'S JUMP ROWS NAME THE ENTRY THE FEED DREW, on the feed that
		// draws it: a subagent of a subagent lands on its parent's sub-feed,
		// and only the feed knows that. Called off the feed's lock, before the
		// frame that placed the entry reaches the footer.
		EntryPlaced: footerResolver.OnEntryPlaced,
		Pacing:      sources.Pacing,
		ChessBoards: sources.ChessBoards,
		// A USER PROMPT'S KNOWN COMMANDS are the standing catalog's.
		Commands:      deps.SlashCommands.Catalog,
		Home:          deps.Home,
		AnswerSettled: sources.AnswerSettled,
	})
	if err != nil {
		return nil, fmt.Errorf("zettel: build the feed resolver: %w", err)
	}
	faultSurfaces.attachFeed(feedResolver)
	childrenRef.Bind(children.New(children.Deps{
		Feed: feedResolver, Footer: footerResolver, Topbar: topbarResolver,
		Now: deps.Clock.Now, Log: log,
	}))
	// THE SUBSCRIPTIONS PANEL LISTS THE WORKSPACES EACH WORKSPACE IS SUBSCRIBED
	// TO: the stored subscriptions are handed to the tracker once here, and
	// whoever takes or ends one later tells it (Views.Children).
	storedSubscriptions, err := state.WorkspaceSubscriptions(deps.Context)
	if err != nil {
		return nil, fmt.Errorf("zettel: read the stored workspace subscriptions: %w", err)
	}
	childrenRef.tracker().SetFollowings(storedSubscriptions)
	// A WORKSPACE'S SHARED COLUMNS reach its parent's footer row and its
	// roster row OFF THE TOPBAR'S LOCK: the topbar tells its sinks under that
	// lock, and the tracker calls back into the topbar (SetClosedChildren), so
	// the sink only submits and both take each workspace's latest columns on
	// the writer's own goroutine. The lock order cannot invert.
	columns := columnsFan{children: childrenRef.SetSharedColumns, title: sidebarResolver.SetTitle}
	sharedColumns := latestwrite.New(func(ws ids.WorkspaceID, c topbar.SharedColumns) error { columns.SetSharedColumns(ws, c); return nil },
		func(_, next topbar.SharedColumns) topbar.SharedColumns { return next })
	topbarResolver.BindSharedColumns(sharedColumns.Submit)
	views := Views{
		Status: status, Feed: feedResolver, Children: childrenRef.tracker(),
		Summaries: summaryFan{topbar: topbarResolver, children: childrenRef},
	}

	// ---- the watchers' sinks ----

	observers, err := deps.Observers(views)
	if err != nil {
		return nil, err
	}
	if err := observers.refuseMissing(); err != nil {
		return nil, err
	}
	shimHolds.Bind(observers.CacheKeeper)
	lifecycle := &lifecycleSink{
		attention: deps.Attention, publishHost: deps.PublishHost, health: deps.Health,
		shims: deps.Shims, sessions: state, standDowns: deps.WithheldStandDowns,
		caches: observers.CacheKeeper, turnEnded: deps.TurnEnded, fellFree: deps.FellFree,
		log: log,
	}
	deliveries := &deliveryForwarder{}
	wiring := SessionWiring{
		Views: views,
		Sinks: sessionwatcher.Sinks{
			Feed: feedResolver,
			// A TURN THE VENDOR REJECTED FOR THE CREDENTIAL opens the login
			// by itself (signInSensingFooter).
			Footer: signInSensingFooter{FooterSink: footerResolver, topbar: topbarResolver},
			Topbar: topbarResolver,
			// THE ROSTER IS TOLD THROUGH ITS POSTING VIEW: a watcher tells it
			// under a lock of its own, which must never wait on a render
			// (sidebar combine.go's lock order).
			Sidebar:       sidebarResolver.Posting(),
			Holds:         feedResolver,
			Lifecycle:     lifecycle,
			Summary:       observers.Summaries,
			Merge:         deps.MergeAsks,
			Commands:      deps.SlashCommands,
			CacheLapse:    observers.CacheKeeper,
			RemoteControl: observers.RemoteControl,
			Asks:          deps.Edges,
			Stalls:        deps.Stalls,
			Measurements:  deps.Measurements,
			Clock:         deps.Clock,
		},
		SessionUp:       lifecycle.SessionUp,
		ColdGateChanged: lifecycle.OnColdGateChanged,
		// EVERY BRING-UP'S STEPS reach the held section, whose prompts read
		// "after loading" while a shim loads, and the row's reviving shimmer.
		ShimLoading: func(ws ids.WorkspaceID, step opentabs.Step) {
			shimLoading(feedResolver, sidebarResolver, ws, step)
		},
		// A FORK IS MADE while its parent's deliveries are held, through the
		// queue built below (forward.go).
		Deliveries: deliveries,
	}

	// ---- the prompt queue ----

	sessions, err := deps.Sessions(wiring)
	if err != nil {
		return nil, err
	}
	if err := sessions.refuseMissing(); err != nil {
		return nil, err
	}
	history.Bind(sessions.History)
	queue, err := promptqueue.New(promptqueue.Deps{
		// A SETTINGS PICK'S SHIM IS A VISIT: the queue notes its start on the
		// workspace's row, and the cache keeper owns its stand-down until it ends
		// (cachelapse/standdown.go).
		SettingsStarted: observers.CacheKeeper.SettingsVisitStarted,
		Finishes:        deps.Finishes,
		Leases:          deps.Leases,
		Merges:          deps.Merges,
		Retirements:     deps.Retirements,
		Submissions:     deps.Submissions,
		Verdicts:        deps.Verdicts,
		Stages:          deps.Stages,
		RestartSlots:    deps.RestartSlots,
		TurnBanners:     sessions.TurnBanners,
		Commits:         sessions.Commits,
		CacheClocks:     observers.CacheKeeper,
		DB:              sessions.State,
		Judge:           deps.Judge,
		Network:         deps.Network,
		Feed:            feedResolver,
		Footer:          footerResolver,
		Sidebar:         sidebarResolver,
		Edges:           deps.Edges,
		Holds:           feedResolver,
		Client:          sessions.Client,
		Revive:          sessions.Revive,
		Watcher:         sessions.Watcher,
		SessionStarted:  sessions.SessionStarted,
		SessionAbsent:   sessions.SessionAbsent,
		StandingDown:    deps.StandingDown,
		StandDowns:      sessions.StandDowns,
		// A BOUNCE'S END IS AN EDGE for a stand-down it deferred (a sync
		// merge's park, a keep-alive cycle's): the workspace is free, so no
		// turn's end will come to retry it.
		BounceEnded: func(ws ids.WorkspaceID) { lifecycle.retryWithheld(ws, "bounce_ended") },
		// AND ONE DEFERRED BEHIND A REVIVAL ON THE REVIVAL'S END.
		RevivalEnded:  func(ws ids.WorkspaceID) { lifecycle.retryWithheld(ws, "revival_ended") },
		Resumptions:   observers.Resumptions,
		ColdGate:      sessions.ColdGate,
		GatePass:      deps.GatePass,
		DrainRefusals: deps.DrainRefusals,
		PublishHost:   deps.PublishHost,
		Now:           deps.Clock.Now,
		Log:           deps.Log,
		Stalls:        deps.Stalls,
	})
	if err != nil {
		return nil, fmt.Errorf("zettel: build the prompt queue: %w", err)
	}
	lifecycle.queue = queue
	vendorServes.Bind(queue)
	deliveries.Bind(queue)

	return &Path{SessionWiring: wiring, Queue: queue}, nil
}

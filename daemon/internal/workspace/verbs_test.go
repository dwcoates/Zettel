package workspace

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
)

func TestNewRefusesEveryMissingCollaborator(t *testing.T) {
	// Arrange: a verb that silently skipped a missing collaborator would answer
	// success for work it never did, so construction refuses instead.
	full := func() Deps {
		f := newFixture(t)
		return f.mutable(t).deps
	}
	tests := []struct {
		name  string
		strip func(*Deps)
	}{
		{name: "no instance id", strip: func(d *Deps) { d.Instance = "" }},
		{name: "no state client", strip: func(d *Deps) { d.DB = nil }},
		{name: "no roster flush", strip: func(d *Deps) { d.FlushRoster = nil }},
		{name: "no git client", strip: func(d *Deps) { d.Git = nil }},
		{name: "no create gate", strip: func(d *Deps) { d.Creates = nil }},
		{name: "no network state", strip: func(d *Deps) { d.Network = nil }},
		{name: "no held create reporters", strip: func(d *Deps) { d.CreateProgressFor = nil }},
		{name: "no daemon lifetime", strip: func(d *Deps) { d.Lifetime = nil }},
		{name: "no account resolver", strip: func(d *Deps) { d.Accounts = nil }},
		{name: "no GitHub owners", strip: func(d *Deps) { d.PullOwners = nil }},
		{name: "no Configuration Monitor", strip: func(d *Deps) { d.Configuration = nil }},
		{name: "no prompt queue", strip: func(d *Deps) { d.Queue = nil }},
		{name: "no turn-stop queue", strip: func(d *Deps) { d.TurnStops = nil }},
		{name: "no merge orchestrator", strip: func(d *Deps) { d.Merge = nil }},
		{name: "no rollout controller", strip: func(d *Deps) { d.Rollout = nil }},
		{name: "no feed resolver", strip: func(d *Deps) { d.Feed = nil }},
		{name: "no footer resolver", strip: func(d *Deps) { d.Footer = nil }},
		{name: "no topbar resolver", strip: func(d *Deps) { d.Topbar = nil }},
		{name: "no sidebar resolver", strip: func(d *Deps) { d.Sidebar = nil }},
		{name: "no host relay", strip: func(d *Deps) { d.Host = nil }},
		{name: "no session fleet", strip: func(d *Deps) { d.Sessions = nil }},
		{name: "no shim resolver", strip: func(d *Deps) { d.Shim = nil }},
		{name: "no freeness probe", strip: func(d *Deps) { d.Freeness = nil }},
		{name: "no ownership probe", strip: func(d *Deps) { d.Ownership = nil }},
		{name: "no summary restorer", strip: func(d *Deps) { d.Summaries = nil }},
		{name: "no served-card store", strip: func(d *Deps) { d.Cards = nil }},
		{name: "no prompts directory", strip: func(d *Deps) { d.PromptsDir = "" }},
		{name: "no home directory", strip: func(d *Deps) { d.HomeDir = "" }},
		{name: "a relative home directory", strip: func(d *Deps) { d.HomeDir = "home/me" }},
		{name: "no library directory", strip: func(d *Deps) { d.LibraryDir = "" }},
		{name: "no log surfaces", strip: func(d *Deps) { d.Log = nil }},
		{name: "no step recorder", strip: func(d *Deps) { d.Steps = nil }},
		{name: "no owed worktrees' maker", strip: func(d *Deps) { d.OwedWorktrees = nil }},
		{name: "no worktree maker", strip: func(d *Deps) { d.Worktrees = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			deps := full()
			tt.strip(&deps)
			// Act.
			_, err := New(deps)
			// Assert.
			if err == nil {
				t.Fatalf("New(%s) = nil error, want a refusal", tt.name)
			}
		})
	}
}

func TestEveryRosterPublishWakesTheOwedWorktreesMaker(t *testing.T) {
	// Arrange: a write that made a space made its lead, which owes its
	// worktree, and every write publishes the roster.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	before := f.owedWorktrees.woken

	// Act
	err := f.verbs.RepublishRoster(context.Background(), "test")

	// Assert
	if err != nil || f.owedWorktrees.woken != before+1 {
		t.Fatalf("RepublishRoster = %v, woken %d times; want one wake", err, f.owedWorktrees.woken-before)
	}
}

func TestRepublishRegistryCarriesEveryDurableHalf(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.db.tasks = []workspacestate.Task{{ID: "task-1", Title: "ship it"}}
	// A roster that cannot take the select's own answer has the select
	// install the whole registry, which is the read under test.
	f.sidebar.refuseSelection = true

	// Act.
	if err := f.verbs.Select(context.Background(), "w1", Switch{History: RecordSelection}); err != nil {
		t.Fatalf("Select: %v", err)
	}

	// Assert.
	registry := f.sidebar.registries[len(f.sidebar.registries)-1]
	switch {
	case len(registry.Workspaces) != 3:
		t.Fatalf("registry workspaces = %d, want w1 and its repository's lead and merge queue lead", len(registry.Workspaces))
	case len(registry.Repositories) != 1:
		t.Fatalf("registry repositories = %d, want one", len(registry.Repositories))
	case len(registry.Tasks) != 1:
		t.Fatalf("registry tasks = %d, want one", len(registry.Tasks))
	case registry.Current == nil || *registry.Current != "w1":
		t.Fatalf("registry current = %v, want w1", registry.Current)
	}
}

func TestRecordRunsTheVerbWhenTheWorkspaceSinkCannotBeResolved(t *testing.T) {
	// Arrange: a registered workspace whose directory cannot host a sink —
	// a scratch path, or a worktree that has been deleted.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.log.workspaceErr = errors.New("the symlink target is gone")

	// Act.
	err := f.verbs.Select(context.Background(), "w1", Switch{History: RecordSelection})

	// Assert: resolving a sink is total, so the verb answers on its own terms.
	if err != nil {
		t.Fatalf("Select() = %v, want the verb to run against the central sink", err)
	}
}

func TestRecordNamesTheWorkspaceOnCentrallyRoutedRecords(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := f.workspace("w1", t.TempDir())
	f.log.workspaceErr = errors.New("the symlink target is gone")

	// Act.
	if err := f.verbs.Select(context.Background(), "w1", Switch{History: RecordSelection}); err != nil {
		t.Fatalf("Select: %v", err)
	}

	// Assert: the record still says which workspace it is about.
	for _, rec := range f.log.logger.Records() {
		if rec.Context[dlog.KeyUnroutableWorkspace] == ws.Dir {
			return
		}
	}
	t.Fatalf("no record named the unroutable workspace %q", ws.Dir)
}

func TestPromptSubmissionCarriesTheCreationOrigin(t *testing.T) {
	// Arrange. Act.
	sub := promptSubmission("w1", "t1", SaidText("hello"))

	// Assert.
	if sub.WS != "w1" || sub.Turn != "t1" || sub.Target != nil {
		t.Fatalf("submission = %+v, want the workspace and turn with no bubble target", sub)
	}
}

// TestARepublishLevelsACancelledRosterReadAtInfo pins the level of a roster
// read abandoned by the daemon's own exit, at each of the reads a registry is
// made of. The serving context is cancelled under whatever is in flight, and a
// roster nobody is left to receive is no loss -- while every other refusal of
// the state client keeps its ERROR.
func TestARepublishLevelsACancelledRosterReadAtInfo(t *testing.T) {
	reads := []struct {
		name             string
		fail             func(db *fakeDB, err error)
		cancelled, broke string
	}{
		{
			name: "the arrangement", fail: func(db *fakeDB, err error) { db.listWorkspacesErr = err },
			cancelled: "the roster read ended when its context was cancelled",
			broke:     "could not read the workspaces, repositories and subsections for the roster",
		},
		{
			name: "the tasks", fail: func(db *fakeDB, err error) { db.tasksErr = err },
			cancelled: "the roster's tasks read ended when its context was cancelled",
			broke:     "could not list the tasks for the roster",
		},
		{
			name: "the selection", fail: func(db *fakeDB, err error) { db.currentErr = err },
			cancelled: "the roster's selection read ended when its context was cancelled",
			broke:     "could not read the current workspace for the roster",
		},
		{
			name: "the view state", fail: func(db *fakeDB, err error) { db.viewErr = err },
			cancelled: "the roster's view state read ended when its context was cancelled",
			broke:     "could not read the sidebar's view state for the roster",
		},
		{
			name: "the session records", fail: func(db *fakeDB, err error) { db.sessionErr = err },
			cancelled: "the roster's session records read ended when its context was cancelled",
			broke:     "could not read the session records for the roster",
		},
	}
	for _, read := range reads {
		for _, tt := range []struct {
			name           string
			err            error
			message, level string
		}{
			{name: "cancelled", err: context.Canceled, message: read.cancelled, level: "info"},
			{name: "refused", err: errFake, message: read.broke, level: "error"},
		} {
			t.Run(read.name+" "+tt.name, func(t *testing.T) {
				// Arrange.
				f := newFixture(t)
				f.workspace("w1", t.TempDir())
				read.fail(f.db, tt.err)

				// Act.
				err := f.verbs.RepublishRoster(context.Background(), "test")

				// Assert.
				if !errors.Is(err, tt.err) {
					t.Fatalf("RepublishRoster = %v, want it to wrap %v", err, tt.err)
				}
				if got := recordLevel(f, tt.message); got != tt.level {
					t.Fatalf("the read's record is %q, want %q", got, tt.level)
				}
				if len(f.sidebar.registries) != 0 {
					t.Fatalf("roster republications = %d, want none", len(f.sidebar.registries))
				}
			})
		}
	}
}

func TestRepublishRegistryLogsItsCompletionAtInfo(t *testing.T) {
	// Arrange: a verb whose only roster publish is republishRegistry's success.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())

	// Act.
	if err := f.verbs.SetPriority(context.Background(), "w1", nil); err != nil {
		t.Fatalf("SetPriority: %v", err)
	}

	// Assert: a roster republish is a production-visible mutation, so its
	// completion stands at info rather than debug.
	var level string
	for _, r := range f.log.logger.Records() {
		if r.Message == "republished the roster registry" {
			level = r.Level
		}
	}
	if level != "info" {
		t.Fatalf("the roster republish completion is %q, want info", level)
	}
}

func TestDeferredBriefIsDeferred(t *testing.T) {
	// Arrange, Act.
	got := deferredBrief("w1", "the brief", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_REVERT)

	// Assert.
	if got.Delivery != promptstate.DeliveryDeferred {
		t.Fatalf("delivery = %v, want deferred", got.Delivery)
	}
}

func TestDeferredBriefCarriesItsWorkspaceOriginAndText(t *testing.T) {
	// Arrange, Act.
	got := deferredBrief("w1", "the brief", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_REVERT)

	// Assert.
	if got.WS != "w1" || got.Origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_REVERT || submittedText(got.Said) != "the brief" {
		t.Fatalf("submission = %+v, want w1's MERGE_REVERT brief saying the brief", got)
	}
}

func TestDeferredBriefMintsAFreshTurnEachTime(t *testing.T) {
	// Arrange, Act.
	first := deferredBrief("w1", "a", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_REVERT)
	second := deferredBrief("w1", "a", conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_REVERT)

	// Assert.
	if first.Turn == "" || first.Turn == second.Turn {
		t.Fatalf("turns = %q, %q, want two distinct minted turns", first.Turn, second.Turn)
	}
}

func TestQueueBriefRecordsAndFailsWhatTheQueueDidNotTake(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f *fixture)
		message string
	}{
		{name: "the queue takes it"},
		{name: "the queue fails it", arrange: func(f *fixture) { f.queue.submitErr = errors.New("the queue is gone") },
			message: "the workspace's queue did not accept the brief"},
		{name: "the queue refuses it", arrange: func(f *fixture) { f.queue.submitRefusedArm = "workspace_closed" },
			message: "the workspace's queue refused the brief"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			if tt.arrange != nil {
				tt.arrange(f)
			}
			submission := deferredBrief("w1", "BRIEF", conversationv1.PromptOrigin_PROMPT_ORIGIN_SUBSECTION_PLACEMENT)
			const op = "daemon.workspace.test_brief"

			// Act
			disposition, err := f.mutable(t).queueBrief(context.Background(), f.log.logger, op, "the workspace's", "the brief", submission)

			// Assert
			if tt.message == "" {
				if err != nil || !disposition.Delivered || len(f.queue.submissions) != 1 {
					t.Fatalf("queueBrief = %+v, %v with %d submissions; want it delivered", disposition, err, len(f.queue.submissions))
				}
				return
			}
			if err == nil {
				t.Fatal("queueBrief succeeded for a brief the queue did not take")
			}
			record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: op, Message: tt.message})
			if !ok || record.Context["turn"] != string(submission.Turn) {
				t.Fatalf("record = %+v (found %v), want %q naming the brief's turn", record, ok, tt.message)
			}
		})
	}
}

func TestQueueDeferredBrief(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f *fixture)
		wantErr bool
	}{
		{name: "the queue takes it"},
		{name: "the queue fails it", arrange: func(f *fixture) { f.queue.submitErr = errors.New("the queue is gone") }, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			if tt.arrange != nil {
				tt.arrange(f)
			}

			// Act
			turn, _, err := f.mutable(t).queueDeferredBrief(context.Background(), f.log.logger, "daemon.workspace.test_brief", "w1", "BRIEF",
				conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_REVERT, "the workspace's", "the brief")

			// Assert: a brief the queue did not take is the error, recorded
			// under the turn answered; one it took is the deferred brief.
			if (err != nil) != tt.wantErr {
				t.Fatalf("queueDeferredBrief error = %v, want error %v", err, tt.wantErr)
			}
			if tt.wantErr {
				record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError,
					Operation: "daemon.workspace.test_brief", Message: "the workspace's queue did not accept the brief"})
				if !ok || record.Context["turn"] != string(turn) {
					t.Fatalf("record = %+v (found %v), want the failure naming turn %s", record, ok, turn)
				}
				return
			}
			if len(f.queue.submissions) != 1 {
				t.Fatalf("submissions = %d, want 1", len(f.queue.submissions))
			}
			got := f.queue.submissions[0]
			if got.WS != "w1" || got.Turn != turn || got.Delivery != promptstate.DeliveryDeferred ||
				got.Origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_REVERT || submittedText(got.Said) != "BRIEF" {
				t.Errorf("submission = %+v under turn %s, want w1's deferred merge-revert BRIEF under it", got, turn)
			}
		})
	}
}

// TestARegistryReadASelectOvertookIsReadAgainBeforeItIsInstalled pins
// installRegistry's guard: a select that lands while a republish reads the
// registry makes that read stale, so it is never installed; the registry is
// read again, and the roster takes the one carrying the select.
func TestARegistryReadASelectOvertookIsReadAgainBeforeItIsInstalled(t *testing.T) {
	// Arrange: the republish's first read lets a select land mid-read.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.workspace("w2", t.TempDir())
	v := f.verbs.(*verbs)
	reads := 0
	f.db.onReadArrangement = func() {
		reads++
		if reads != 1 {
			return
		}
		if err := v.Select(context.Background(), "w2", Switch{History: RecordSelection}); err != nil {
			t.Fatalf("Select: %v", err)
		}
	}

	// Act: a priority change republishes the whole registry.
	if err := v.SetPriority(context.Background(), "w1", nil); err != nil {
		t.Fatalf("SetPriority: %v", err)
	}

	// Assert.
	if reads != 2 {
		t.Fatalf("registry reads = %d, want 2: the overtaken read and the one installed", reads)
	}
	if len(f.sidebar.registries) != 1 {
		t.Fatalf("registries installed = %d, want exactly one", len(f.sidebar.registries))
	}
	if got := f.sidebar.registries[0].Current; got == nil || *got != "w2" {
		t.Fatalf("installed current = %v, want w2, the select that overtook the first read", got)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "debug", Operation: opSetPriority, Message: "a select landed while the registry was read, so the read may predate its selection; it is taken again"}); !ok {
		t.Fatalf("records = %v, want the overtaken read recorded", f.log.logger.Records())
	}
}

// TestARegistryInstallReturnsAFailedRead pins the install's error path: a
// read that fails installs nothing, is recorded by readRegistry, and is
// returned to the caller.
func TestARegistryInstallReturnsAFailedRead(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.db.readArrangementErr = errors.New("the database is gone")
	v := f.verbs.(*verbs)

	// Act.
	_, err := v.installRegistry(context.Background(), f.log.logger, "daemon.workspace.test", f.sidebar.SetRegistry)

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "the database is gone") {
		t.Fatalf("installRegistry = %v, want the read's failure", err)
	}
	if installed := f.sidebar.snapshotRegistries(); len(installed) != 0 {
		t.Fatalf("installed %d rosters, want none from a failed read", len(installed))
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.workspace.test", Message: "could not read the workspaces, repositories and subsections for the roster"}); !ok {
		t.Fatalf("records = %v, want the failed read at error", f.log.logger.Records())
	}
}

// TestARegistryReadThatCannotStartIsReturned: the store records why it could
// not (wsm.DB.InOneRead), so nothing is recorded a second time here.
func TestARegistryReadThatCannotStartIsReturned(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.db.inOneReadErr = errFake
	installed := false

	// Act.
	_, err := f.verbs.(*verbs).installRegistry(context.Background(), f.log.logger, "daemon.workspace.test", func(sidebarapi.Registry) { installed = true })

	// Assert.
	if !errors.Is(err, errFake) || installed {
		t.Fatalf("installRegistry = %v (installed: %v), want the read's failure and nothing installed", err, installed)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.workspace.test"}); ok {
		t.Fatalf("records = %v, want none from here", f.log.logger.Records())
	}
}

func TestRepublishRosterInstallsTheRegistryAndBindsNothing(t *testing.T) {
	// Arrange: a registered workspace whose footer binding is forgotten, so a
	// re-bind would show.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.footer.dirs = nil

	// Act
	err := f.verbs.RepublishRoster(context.Background(), "a branch was recounted")

	// Assert: one roster, carrying the workspace, and no resolver bound again.
	if err != nil {
		t.Fatalf("RepublishRoster: %v", err)
	}
	if len(f.sidebar.registries) != 1 || len(f.sidebar.registries[0].Workspaces) != 3 {
		t.Fatalf("roster republications = %+v, want one carrying w1 and its repository's lead and merge queue lead", f.sidebar.registries)
	}
	if len(f.footer.dirs) != 0 {
		t.Fatalf("footer bindings = %v, want none: a republish binds nothing", f.footer.dirs)
	}
}

func TestRepublishRosterAnswersAndLogsAFailedRead(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.db.readArrangementErr = errors.New("store gone")

	// Act
	err := f.verbs.RepublishRoster(context.Background(), "a session was parked")

	// Assert: the failure is answered, logged at ERROR under the cause, and
	// no roster is installed.
	if err == nil || !strings.Contains(err.Error(), "store gone") {
		t.Fatalf("RepublishRoster = %v, want the read's failure", err)
	}
	logged := false
	for _, r := range f.log.logger.Records() {
		if r.Level == dlog.LevelError && r.Operation == "daemon.workspace.republish_roster" && r.Context["changed"] == "a session was parked" {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("records = %v, want the failed read at ERROR under the cause", f.log.logger.Records())
	}
	if len(f.sidebar.registries) != 0 {
		t.Fatalf("roster republications = %d, want none", len(f.sidebar.registries))
	}
}

// TestARepublishNeverPutsTheRosterBackBehindALaterInstall pins the order of two
// installs that read side by side: the republish that began first, and read
// before a write, finishes last, and the roster keeps what the later one
// installed. The later one follows another daemon's write, which takes no turn
// among the republishes (rosterPublishes).
func TestARepublishNeverPutsTheRosterBackBehindALaterInstall(t *testing.T) {
	// Arrange: the republish has its answer in hand while a workspace is added
	// and the stored registry is followed.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	reads := 0
	f.db.afterReadArrangement = func() {
		reads++
		if reads != 1 {
			return
		}
		f.workspace("w2", t.TempDir())
		f.db.registryRevision++
		if _, err := f.verbs.FollowStoredRegistry(context.Background(), f.db.registryRevision); err != nil {
			t.Errorf("the later install: %v", err)
		}
	}

	// Act
	err := f.verbs.RepublishRoster(context.Background(), "w1 changed")

	// Assert
	if err != nil {
		t.Fatalf("RepublishRoster: %v", err)
	}
	if reads != 2 || len(f.sidebar.registries) != 1 {
		t.Fatalf("%d reads and %d registries installed, want both read and the later one's alone installed", reads, len(f.sidebar.registries))
	}
	if !slices.ContainsFunc(f.sidebar.registries[0].Workspaces, func(ws workspacestate.Workspace) bool { return ws.ID == "w2" }) {
		t.Fatalf("the roster holds %+v, want w2", f.sidebar.registries[0].Workspaces)
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: "debug", Operation: opRepublishRoster, Message: "the roster already holds a newer registry than the one read, so it keeps it"}); !ok {
		t.Fatalf("records = %v, want the dropped read recorded", f.log.logger.Records())
	}
}

// TestARepublishAskedDuringAnothersReadIsInstalledAfterIt pins the order of two
// republishes: the one asked while the first reads, for a write that read
// predates, reads after it, and its registry is the one the roster ends with.
func TestARepublishAskedDuringAnothersReadIsInstalledAfterIt(t *testing.T) {
	// Arrange: the first republish has its answer in hand while a workspace is
	// added and its republish is asked, which waits its turn.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	later := make(chan error, 1)
	reads := 0
	f.db.afterReadArrangement = func() {
		reads++
		if reads != 1 {
			return
		}
		f.workspace("w2", t.TempDir())
		f.db.registryRevision++
		waiting := waitSignal{Context: context.Background(), waited: make(chan struct{}, 4)}
		go func() { later <- f.verbs.RepublishRoster(waiting, "w2 was added") }()
		<-waiting.waited
	}

	// Act
	err := f.verbs.RepublishRoster(context.Background(), "w1 changed")
	laterErr := <-later

	// Assert
	if err != nil || laterErr != nil {
		t.Fatalf("RepublishRoster = %v, and the later one %v, want both published", err, laterErr)
	}
	installed := f.sidebar.snapshotRegistries()
	if reads != 2 || len(installed) != 2 {
		t.Fatalf("%d reads and %d registries installed, want each republish's own", reads, len(installed))
	}
	for i, want := range []bool{false, true} {
		if got := slices.ContainsFunc(installed[i].Workspaces, func(ws workspacestate.Workspace) bool { return ws.ID == "w2" }); got != want {
			t.Fatalf("registry %d holds w2 = %t, want %t: %+v", i, got, want, installed[i].Workspaces)
		}
	}
}

func TestInstallUnlessOvertaken(t *testing.T) {
	tests := []struct {
		name          string
		epoch         uint64
		wantInstalled bool
	}{
		{name: "a read no select overtook is installed", epoch: 0, wantInstalled: true},
		{name: "a read a select overtook is not", epoch: 7, wantInstalled: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			installed := false

			// Act
			got, _ := f.mutable(t).installUnlessOvertaken(f.log.logger, "daemon.workspace.test", tt.epoch, sidebarapi.Registry{}, func(sidebarapi.Registry) { installed = true })

			// Assert
			if got != tt.wantInstalled || installed != tt.wantInstalled {
				t.Fatalf("installUnlessOvertaken = %v (install ran %v), want %v", got, installed, tt.wantInstalled)
			}
		})
	}
}

func TestAnInstallThatPanicsLeavesTheSelectionLockFree(t *testing.T) {
	// Arrange
	f := newFixture(t)
	raised := func() (r any) {
		defer func() { r = recover() }()
		f.mutable(t).installUnlessOvertaken(f.log.logger, "daemon.workspace.test", 0, sidebarapi.Registry{}, func(sidebarapi.Registry) { panic("a roster invariant") })
		return nil
	}()

	// Act: a lock the panic held would block this forever.
	free := f.mutable(t).selection.TryLock()

	// Assert
	if raised != "a roster invariant" || !free {
		t.Fatalf("raised %v, lock free %v; want the panic raised and the lock free", raised, free)
	}
	f.mutable(t).selection.Unlock()
}

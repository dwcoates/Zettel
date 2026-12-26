package wsedges

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

const ws = ids.WorkspaceID("ws-1")

// recorder is an observer that records every edge as "<edge>:<workspace>".
type recorder struct{ got []string }

func (r *recorder) TurnStarted(ws ids.WorkspaceID) { r.got = append(r.got, "turn_started:"+string(ws)) }
func (r *recorder) TurnEnded(ws ids.WorkspaceID)   { r.got = append(r.got, "turn_ended:"+string(ws)) }
func (r *recorder) TurnEndedUnobserved(ws ids.WorkspaceID) {
	r.got = append(r.got, "turn_ended_unobserved:"+string(ws))
}
func (r *recorder) NeedsInput(ws ids.WorkspaceID) { r.got = append(r.got, "needs_input:"+string(ws)) }
func (r *recorder) Landed(ws ids.WorkspaceID)     { r.got = append(r.got, "landed:"+string(ws)) }
func (r *recorder) Finished(before workspacestate.Workspace, outcome workspacestate.FinishOutcome) {
	r.got = append(r.got, "finished:"+string(before.ID)+":"+outcome.String())
}
func (r *recorder) Evicted(ws ids.WorkspaceID, reason string) {
	r.got = append(r.got, "evicted:"+string(ws)+":"+reason)
}
func (r *recorder) ColdGated(ws ids.WorkspaceID) { r.got = append(r.got, "cold_gated:"+string(ws)) }
func (r *recorder) Retargeted(change workspacestate.ParentChange) {
	r.got = append(r.got, "retargeted:"+string(change.Workspace)+":"+parentName(change.Before)+"->"+parentName(change.After))
}

// parentName spells a target's parent for a recorded edge, "top" for none.
func parentName(target workspacestate.MergeTarget) string {
	if target.Parent == nil {
		return "top"
	}
	return string(*target.Parent)
}

func (r *recorder) PullRequestOwned(ws ids.WorkspaceID, pr linkstate.PullRequestKey) {
	r.got = append(r.got, "pull_request:"+string(ws)+":"+pr.String())
}

var pr = linkstate.PullRequestKey{Owner: "acme", Repo: "definitions", Number: 7}

// everyObserver is the program's full set of observers, each one R.
func everyObserver(r Observer) Observers {
	return Observers{DerivedNotices: r, FollowNotices: r, IntakeRetirements: r, StandingFinishes: r,
		Purger: r, BypassTurnEnds: r, TurnLatches: r, Gathers: r, ReadyWorktrees: r}
}

// hubOf is a hub telling R alone.
func hubOf(r Observer) *Hub { return &Hub{observers: []Observer{r}} }

// reporting is INNER as the client that tells R alone the edges its writes make.
func reporting(inner EdgeStore, r Observer, log dlog.Logger) *Reporter {
	return &Reporter{db: inner, hub: hubOf(r), log: log}
}

func TestNewConnectsEveryObserverToTheClientsWrites(t *testing.T) {
	// Arrange: every field its own observer.
	recorders := make([]*recorder, 9)
	for i := range recorders {
		recorders[i] = &recorder{}
	}
	inner := &closesDB{ws: workspacestate.Workspace{ID: ws}}
	_, db, err := New(inner, Observers{DerivedNotices: recorders[0], FollowNotices: recorders[1], IntakeRetirements: recorders[2],
		StandingFinishes: recorders[3], Purger: recorders[4], BypassTurnEnds: recorders[5], TurnLatches: recorders[6],
		Gathers: recorders[7], ReadyWorktrees: recorders[8]}, dlog.NewTestLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Act
	if err := db.MarkFinished(context.Background(), ws, workspacestate.Finish{Outcome: workspacestate.OutcomeDelivered}); err != nil {
		t.Fatalf("MarkFinished: %v", err)
	}

	// Assert
	for i, r := range recorders {
		if !slices.Equal(r.got, []string{"finished:ws-1:delivered"}) {
			t.Errorf("observer %d told %v, want the finish once", i, r.got)
		}
	}
}

func TestNewAnswersAHubTellingEveryObserver(t *testing.T) {
	// Arrange
	r := &recorder{}
	hub, _, err := New(&closesDB{}, everyObserver(r), dlog.NewTestLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Act
	hub.TurnEnded(ws)

	// Assert
	if len(r.got) != 9 {
		t.Fatalf("told %v, want the edge once through each of the 9 observers", r.got)
	}
}

func TestNewRefusesAMissingObserverByName(t *testing.T) {
	tests := []struct {
		name string
		drop func(o *Observers)
	}{
		{name: "derived notices", drop: func(o *Observers) { o.DerivedNotices = nil }},
		{name: "follow notices", drop: func(o *Observers) { o.FollowNotices = nil }},
		{name: "intake retirements", drop: func(o *Observers) { o.IntakeRetirements = nil }},
		{name: "standing finishes", drop: func(o *Observers) { o.StandingFinishes = nil }},
		{name: "purger", drop: func(o *Observers) { o.Purger = nil }},
		{name: "bypass turn ends", drop: func(o *Observers) { o.BypassTurnEnds = nil }},
		{name: "turn latches", drop: func(o *Observers) { o.TurnLatches = nil }},
		{name: "gathers", drop: func(o *Observers) { o.Gathers = nil }},
		{name: "ready worktrees", drop: func(o *Observers) { o.ReadyWorktrees = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			observers := everyObserver(&recorder{})
			tt.drop(&observers)

			// Act
			hub, db, err := New(&closesDB{}, observers, dlog.NewTestLogger())

			// Assert
			if want := "wsedges: no " + tt.name + " observer"; err == nil || err.Error() != want {
				t.Fatalf("New = %v, want %q", err, want)
			}
			if hub != nil || db != nil {
				t.Fatalf("New answered a hub %v and a client %v beside its refusal", hub, db)
			}
		})
	}
}

func TestTheHubTellsEveryObserverEveryEdge(t *testing.T) {
	tests := []struct {
		name string
		edge func(h *Hub)
		want string
	}{
		{name: "a turn starting", edge: func(h *Hub) { h.TurnStarted(ws) }, want: "turn_started:ws-1"},
		{name: "a turn ending", edge: func(h *Hub) { h.TurnEnded(ws) }, want: "turn_ended:ws-1"},
		{name: "a turn ending unobserved", edge: func(h *Hub) { h.TurnEndedUnobserved(ws) }, want: "turn_ended_unobserved:ws-1"},
		{name: "an ask opening", edge: func(h *Hub) { h.NeedsInput(ws) }, want: "needs_input:ws-1"},
		{name: "a landing", edge: func(h *Hub) { h.Landed(ws) }, want: "landed:ws-1"},
		{name: "a landed finish", edge: func(h *Hub) { h.Finished(workspacestate.Workspace{ID: ws}, workspacestate.OutcomeLanded) }, want: "finished:ws-1:landed"},
		{name: "a delivered finish", edge: func(h *Hub) { h.Finished(workspacestate.Workspace{ID: ws}, workspacestate.OutcomeDelivered) }, want: "finished:ws-1:delivered"},
		{name: "an abandoned finish", edge: func(h *Hub) { h.Finished(workspacestate.Workspace{ID: ws}, workspacestate.OutcomeAbandoned) }, want: "finished:ws-1:abandoned"},
		{name: "an eviction", edge: func(h *Hub) { h.Evicted(ws, "dequeued") }, want: "evicted:ws-1:dequeued"},
		{name: "a cold gate", edge: func(h *Hub) { h.ColdGated(ws) }, want: "cold_gated:ws-1"},
		{name: "a pull request taken as the workspace's own", edge: func(h *Hub) { h.PullRequestOwned(ws, pr) }, want: "pull_request:ws-1:acme/definitions#7"},
		{name: "a retarget", edge: func(h *Hub) { h.Retargeted(retarget) }, want: "retargeted:ws-1:parent-a->top"},
		{name: "a merge queue landing", edge: func(h *Hub) {
			h.QueueChanged(mergeapi.QueueChange{Kind: mergeapi.QueueChangeLanded, Subject: mergeapi.QueueMember{Workspace: ws}})
		}, want: "landed:ws-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			a, b := &recorder{}, &recorder{}
			h := &Hub{observers: []Observer{a, b}}

			// Act
			tt.edge(h)

			// Assert
			for _, r := range []*recorder{a, b} {
				if !slices.Equal(r.got, []string{tt.want}) {
					t.Errorf("observer told %v, want [%s]", r.got, tt.want)
				}
			}
		})
	}
}

func TestOnlyALandedOrUnlandedLeavingQueueChangeIsAnEdge(t *testing.T) {
	for _, kind := range []mergeapi.QueueChangeKind{mergeapi.QueueChangeEnqueued, mergeapi.QueueChangeRequeued, mergeapi.QueueChangeStarted, mergeapi.QueueChangeStepped,
		mergeapi.QueueChangeReordered, mergeapi.QueueChangePaused, mergeapi.QueueChangeResumed} {
		t.Run(kind.String(), func(t *testing.T) {
			// Arrange
			r := &recorder{}

			// Act
			hubOf(r).QueueChanged(mergeapi.QueueChange{Kind: kind, Subject: mergeapi.QueueMember{Workspace: ws}})

			// Assert
			if len(r.got) != 0 {
				t.Errorf("observer told %v, want nothing", r.got)
			}
		})
	}
}

func TestAMergeLeavingTheQueueUnlandedIsItsSubjectsEviction(t *testing.T) {
	tests := []struct {
		name   string
		change mergeapi.QueueChange
		want   string
	}{
		{name: "a failed merge that recorded its cause", change: mergeapi.QueueChange{Kind: mergeapi.QueueChangeFailed, Cause: "pick_failed"}, want: "evicted:ws-1:pick failed"},
		{name: "a failed merge that recorded none", change: mergeapi.QueueChange{Kind: mergeapi.QueueChangeFailed}, want: "evicted:ws-1:failed"},
		{name: "a merge taken off the queue", change: mergeapi.QueueChange{Kind: mergeapi.QueueChangeDequeued, Cause: "dequeued"}, want: "evicted:ws-1:dequeued"},
		{name: "a merge abandoned by a restart", change: mergeapi.QueueChange{Kind: mergeapi.QueueChangeDequeued, Cause: "restart_failed"}, want: "evicted:ws-1:restart failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := &recorder{}
			tt.change.Subject = mergeapi.QueueMember{Workspace: ws}

			// Act
			hubOf(r).QueueChanged(tt.change)

			// Assert
			if !slices.Equal(r.got, []string{tt.want}) {
				t.Errorf("observer told %v, want [%s]", r.got, tt.want)
			}
		})
	}
}

// closesDB is a registry whose MarkFinished is recorded and may fail.
type closesDB struct {
	EdgeStore
	ws       workspacestate.Workspace
	readErr  error
	closeErr error
	closed   int
}

func (d *closesDB) Workspace(context.Context, ids.WorkspaceID) (workspacestate.Workspace, error) {
	return d.ws, d.readErr
}

func (d *closesDB) MarkFinished(context.Context, ids.WorkspaceID, workspacestate.Finish) error {
	if d.closeErr != nil {
		return d.closeErr
	}
	d.closed++
	return nil
}

func TestTheReportingClientTellsTheFinishOfAnOpenWorkspace(t *testing.T) {
	tests := []struct {
		name    string
		ws      workspacestate.Workspace
		outcome workspacestate.FinishOutcome
		want    []string
	}{
		{name: "an open workspace finishing as delivered is told", ws: workspacestate.Workspace{ID: ws}, outcome: workspacestate.OutcomeDelivered, want: []string{"finished:ws-1:delivered"}},
		{name: "an abandoned finish is told as abandoned", ws: workspacestate.Workspace{ID: ws}, outcome: workspacestate.OutcomeAbandoned, want: []string{"finished:ws-1:abandoned"}},
		{name: "a landed finish is told as landed", ws: workspacestate.Workspace{ID: ws}, outcome: workspacestate.OutcomeLanded, want: []string{"finished:ws-1:landed"}},
		{name: "finishing a finished workspace again tells nothing", ws: workspacestate.Workspace{ID: ws, Finished: true}, outcome: workspacestate.OutcomeAbandoned},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := &recorder{}
			inner := &closesDB{ws: tt.ws}
			db := reporting(inner, r, dlog.NewTestLogger())

			// Act
			err := db.MarkFinished(context.Background(), ws, workspacestate.Finish{By: workspacestate.FinishByUser, Outcome: tt.outcome})

			// Assert
			if err != nil || inner.closed != 1 {
				t.Fatalf("MarkFinished = %v, inner closes = %d, want the close made", err, inner.closed)
			}
			if !slices.Equal(r.got, tt.want) {
				t.Errorf("told %v, want %v", r.got, tt.want)
			}
		})
	}
}

func TestTheReportingClientCloseFails(t *testing.T) {
	tests := []struct {
		name    string
		inner   *closesDB
		closes  int
		message string
	}{
		{name: "a workspace that cannot be read is not closed", inner: &closesDB{readErr: errors.New("disk gone")},
			message: "could not read a workspace before finishing it, so the finish is refused rather than left untold"},
		{name: "a close that fails is told to nobody", inner: &closesDB{ws: workspacestate.Workspace{ID: ws}, closeErr: errors.New("disk gone")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := &recorder{}
			log := dlog.NewTestLogger()
			db := reporting(tt.inner, r, log)

			// Act
			err := db.MarkFinished(context.Background(), ws, workspacestate.Finish{By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeAbandoned})

			// Assert
			if err == nil || tt.inner.closed != tt.closes || len(r.got) != 0 {
				t.Fatalf("MarkFinished = %v, closes %d, told %v; want a failure that closes and tells nothing", err, tt.inner.closed, r.got)
			}
			if tt.message != "" {
				if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: op, Message: tt.message}); !ok {
					t.Errorf("no error record: %+v", log.Records())
				}
			}
		})
	}
}

// linksDB is a registry whose SetWorkspaceLink is recorded and may fail.
type linksDB struct {
	EdgeStore
	err  error
	sets []linkstate.LinkSet
	// owner is the pull request's owner PullRequestOwnerOf answers, nil for
	// none, and ownerErr fails that read.
	owner    *linkstate.PullRequestOwner
	ownerErr error
}

func (d *linksDB) PullRequestOwnerOf(context.Context, linkstate.PullRequestKey) (linkstate.PullRequestOwner, bool, error) {
	if d.ownerErr != nil {
		return linkstate.PullRequestOwner{}, false, d.ownerErr
	}
	if d.owner == nil {
		return linkstate.PullRequestOwner{}, false, nil
	}
	return *d.owner, true, nil
}

func (d *linksDB) SetWorkspaceLink(_ context.Context, _ ids.WorkspaceID, set linkstate.LinkSet) ([]linkstate.WorkspaceLink, error) {
	if d.err != nil {
		return nil, d.err
	}
	d.sets = append(d.sets, set)
	return []linkstate.WorkspaceLink{{URL: set.URL, Label: set.Label}}, nil
}

func TestTheReportingClientTellsAPullRequestTakenAsTheWorkspacesOwn(t *testing.T) {
	const url = "https://github.com/acme/definitions/pull/7"
	owned := linkstate.LinkSet{URL: url, Label: "the definitions change", Owned: true, PullRequest: &pr}
	tests := []struct {
		name  string
		set   linkstate.LinkSet
		owner *linkstate.PullRequestOwner
		want  []string
	}{
		{name: "an owned pull request no one owned is told", set: owned, want: []string{"pull_request:ws-1:acme/definitions#7"}},
		{name: "an owned pull request a closed workspace owned is told", set: owned, owner: &linkstate.PullRequestOwner{Workspace: "ws-2", Closed: true},
			want: []string{"pull_request:ws-1:acme/definitions#7"}},
		{name: "an owned pull request the workspace already owns tells nothing", set: owned, owner: &linkstate.PullRequestOwner{Workspace: ws}},
		{name: "a referenced pull request tells nothing",
			set: linkstate.LinkSet{URL: url, Label: "the definitions change", PullRequest: &pr}},
		{name: "an owned link that is no pull request tells nothing",
			set: linkstate.LinkSet{URL: "https://example.com/doc", Label: "the design doc", Owned: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := &recorder{}
			inner := &linksDB{owner: tt.owner}
			db := reporting(inner, r, dlog.NewTestLogger())

			// Act
			links, err := db.SetWorkspaceLink(context.Background(), ws, tt.set)

			// Assert
			if err != nil || len(inner.sets) != 1 || len(links) != 1 || links[0].URL != tt.set.URL {
				t.Fatalf("SetWorkspaceLink = %v, %v; inner sets %d; want the link stored and answered", links, err, len(inner.sets))
			}
			if !slices.Equal(r.got, tt.want) {
				t.Errorf("told %v, want %v", r.got, tt.want)
			}
		})
	}
}

func TestTheReportingClientTellsNothingOfALinkThatFailsToStore(t *testing.T) {
	cause := errors.New("disk gone")
	tests := []struct {
		name  string
		inner *linksDB
	}{
		{name: "the store refuses the link", inner: &linksDB{err: cause}},
		{name: "the owner cannot be read", inner: &linksDB{ownerErr: cause}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := &recorder{}
			db := reporting(tt.inner, r, dlog.NewTestLogger())
			set := linkstate.LinkSet{URL: "https://github.com/acme/definitions/pull/7", Label: "the definitions change", Owned: true, PullRequest: &pr}

			// Act
			_, err := db.SetWorkspaceLink(context.Background(), ws, set)

			// Assert
			if !errors.Is(err, cause) || len(r.got) != 0 || len(tt.inner.sets) != 0 {
				t.Fatalf("SetWorkspaceLink = %v, told %v, stored %d; want the failure and nothing told or stored", err, r.got, len(tt.inner.sets))
			}
		})
	}
}

// parentA is the parent a retarget takes ws-1 away from.
var parentA = ids.WorkspaceID("parent-a")

// retarget moves ws-1 from under parent-a to the top level.
var retarget = workspacestate.ParentChange{Workspace: ws, Before: workspacestate.MergeTarget{Parent: &parentA}}

// parentsDB is a registry whose retargets answer CHANGE, STALE or ERR.
type parentsDB struct {
	EdgeStore
	change workspacestate.ParentChange
	stale  bool
	err    error
}

func (d *parentsDB) SetParent(context.Context, ids.WorkspaceID, workspacestate.Retarget) (workspacestate.ParentChange, error) {
	return d.change, d.err
}

func (d *parentsDB) RestoreParent(context.Context, workspacestate.ParentChange) (bool, error) {
	return d.stale, d.err
}

func TestTheReportingClientTellsEveryRetarget(t *testing.T) {
	tests := []struct {
		name  string
		inner *parentsDB
		act   func(db *Reporter) error
		want  []string
	}{
		{name: "a retarget is told as it changed",
			inner: &parentsDB{change: retarget},
			act: func(db *Reporter) error {
				_, err := db.SetParent(context.Background(), ws, workspacestate.Retarget{})
				return err
			},
			want: []string{"retargeted:ws-1:parent-a->top"}},
		{name: "a restore is told as the reverse of the retarget it undid",
			inner: &parentsDB{},
			act: func(db *Reporter) error {
				_, err := db.RestoreParent(context.Background(), retarget)
				return err
			},
			want: []string{"retargeted:ws-1:top->parent-a"}},
		{name: "a stale restore changed nothing and tells nothing",
			inner: &parentsDB{stale: true},
			act: func(db *Reporter) error {
				_, err := db.RestoreParent(context.Background(), retarget)
				return err
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := &recorder{}
			db := reporting(tt.inner, r, dlog.NewTestLogger())

			// Act
			err := tt.act(db)

			// Assert
			if err != nil || !slices.Equal(r.got, tt.want) {
				t.Fatalf("err = %v, told %v; want %v", err, r.got, tt.want)
			}
		})
	}
}

func TestTheReportingClientTellsNothingOfARetargetThatFailed(t *testing.T) {
	tests := []struct {
		name string
		act  func(db *Reporter) error
	}{
		{name: "a refused retarget", act: func(db *Reporter) error {
			_, err := db.SetParent(context.Background(), ws, workspacestate.Retarget{})
			return err
		}},
		{name: "a failed restore", act: func(db *Reporter) error {
			_, err := db.RestoreParent(context.Background(), retarget)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := &recorder{}
			cause := errors.New("disk gone")
			db := reporting(&parentsDB{err: cause}, r, dlog.NewTestLogger())

			// Act
			err := tt.act(db)

			// Assert
			if !errors.Is(err, cause) || len(r.got) != 0 {
				t.Fatalf("err = %v, told %v; want the failure and nothing told", err, r.got)
			}
		})
	}
}

func TestAStandingReadAsFinishedIsReadOnlyOnceItsFinishWasTold(t *testing.T) {
	// Arrange: a finish whose observer has a reader ask how the workspace stands
	// before the edge reaches it.
	inner := &closesDB{ws: workspacestate.Workspace{ID: ws}}
	var db *Reporter
	r := &askedMidFinish{read: make(chan bool)}
	db = reporting(inner, r, dlog.NewTestLogger())
	r.ask = func() {
		record, err := db.ToldStanding(context.Background(), ws)
		if err != nil || record.ID != ws {
			t.Errorf("ToldStanding = %+v, %v; want the workspace", record, err)
		}
		r.read <- r.told.Load()
	}

	// Act
	err := db.MarkFinished(context.Background(), ws, workspacestate.Finish{By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeDelivered})

	// Assert
	if told := <-r.read; err != nil || !told {
		t.Fatalf("MarkFinished = %v, the finish told before the read answered = %v; want told", err, told)
	}
}

// askedMidFinish is an observer that starts ask as a finish reaches it, then
// records the finish told.
type askedMidFinish struct {
	recorder
	ask  func()
	told atomic.Bool
	read chan bool
}

func (a *askedMidFinish) Finished(workspacestate.Workspace, workspacestate.FinishOutcome) {
	go a.ask()
	a.told.Store(true)
}

func TestAStandingThatCannotBeReadIsAnError(t *testing.T) {
	// Arrange
	db := reporting(&closesDB{readErr: errors.New("disk gone")}, &recorder{}, dlog.NewTestLogger())

	// Act
	_, err := db.ToldStanding(context.Background(), ws)

	// Assert
	if err == nil {
		t.Fatal("ToldStanding = nil, want the read's failure")
	}
}

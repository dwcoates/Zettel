//go:build integration

package integration

import (
	"database/sql"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/integration/harness"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// merge_record_test.go drives a batch of two merges through a conflict and a
// failing test on the running daemon, and at each step compares what the
// footer, the sidebar and the bubble head draw. The three are one record
// (internal/mergerecord); this holds them to it end to end.

// failsOnceThenHolds writes a test gate whose first run fails, whose second
// holds on a pipe until the test releases it, and whose later runs pass.
func failsOnceThenHolds(t *testing.T, repo *harness.Repo) (started, hold string) {
	t.Helper()
	gateDir := t.TempDir()
	failed := filepath.Join(gateDir, "failed")
	started = filepath.Join(gateDir, "held")
	hold = filepath.Join(gateDir, "hold")
	if err := syscall.Mkfifo(hold, 0o600); err != nil {
		t.Fatalf("making the gate's pipe: %v", err)
	}
	t.Cleanup(func() { releaseHold(t, hold) })
	body := "#!/bin/sh\n" +
		"if [ ! -f '" + failed + "' ]; then : > '" + failed + "'; echo 'daemon: FAILED in 1s'; exit 1; fi\n" +
		"if [ ! -f '" + started + "' ]; then : > '" + started + "'; cat '" + hold + "' > /dev/null; fi\n" +
		"echo 'daemon: passed in 1s'\nexit 0\n"
	repo.WriteTestAllScript(body)
	return started, hold
}

// mergeView is one workspace that shows the batch, and its footer.
type mergeView struct {
	f      *fixture
	footer *harness.Stream[*frontendv1.FooterView]
}

// mergeSurfacesOf is the three surfaces of one batch.
type mergeSurfacesOf struct {
	t        *testing.T
	d        *harness.Daemon
	members  []mergeView
	mediator mergeView
	roster   *harness.Stream[*frontendv1.RosterPush]
}

// agree waits until the footer of every workspace of the batch draws WORD,
// then until the mediator's row and every one of their bubble heads draw that
// very record.
func (s *mergeSurfacesOf) agree(word string) *frontendv1.MergeRecord {
	t := s.t
	t.Helper()
	var record *frontendv1.MergeRecord
	views := append([]mergeView{s.mediator}, s.members...)
	for _, m := range views {
		view := awaitFooter(t, m.f, m.footer, "the footer's merge word "+word, func(v *frontendv1.FooterView) bool {
			return v.GetStrip().GetStatus().GetMerge().GetWord().GetText() == word
		})
		drawn := view.GetStrip().GetStatus().GetMerge()
		if record != nil && !proto.Equal(drawn, record) {
			t.Errorf("at %q two footers draw different records: %v and %v", word, record, drawn)
		}
		record = drawn
	}
	awaitRoster(t, s.d, s.roster, "the mediator's row drawing the footer's record at "+word, func(r *frontendv1.RosterPush) bool {
		return proto.Equal(rosterRow(r, s.mediator.f.ws.GetId()).GetMerge(), record)
	})
	bubble := map[string]*frontendv1.FeedId{}
	for _, m := range views {
		m.f.awaitRowInFeed(nil, "the bubble head drawing the footer's record at "+word, func(row *frontendv1.FeedRow) bool {
			head := row.GetActivity().GetMerge().GetHead()
			if !proto.Equal(head.GetRecord(), record) {
				return false
			}
			// EVERY MERGE OF THE BATCH OPENS ITS MEDIATOR'S BUBBLE.
			bubble[m.f.ws.GetId()] = row.GetId()
			if shared := head.GetSharedBubble(); shared != nil {
				bubble[m.f.ws.GetId()] = shared.GetFeed()
			}
			return true
		})
	}
	for ws, feed := range bubble {
		if !proto.Equal(feed, bubble[s.mediator.f.ws.GetId()]) {
			t.Errorf("at %q workspace %s opens the bubble %v, want the mediator's %v", word, ws, feed, bubble[s.mediator.f.ws.GetId()])
		}
	}
	// THE TABS ARE THE RECORD'S, AND THE CURRENT ONE OPENS TO ITS DETAIL.
	tabs := record.GetTabs()
	steps := tabs[len(tabs)-1].GetSteps()
	current := steps[len(steps)-1]
	if current.GetWord().GetText() != word {
		t.Errorf("the record reads %q on its step %q, want one word", word, current.GetWord().GetText())
	}
	s.mediator.f.awaitRowInFeed(bubble[s.mediator.f.ws.GetId()], "the detail of the step "+word, func(row *frontendv1.FeedRow) bool {
		return row.GetMergeTab().GetStepId() == current.GetId()
	})
	// THE SIDEBAR SHOWS A BATCH'S STATUS ON ITS MEDIATOR ALONE.
	push := awaitRoster(t, s.d, s.d.WatchRoster(), "the roster as it stands", func(*frontendv1.RosterPush) bool { return true })
	for _, m := range s.members {
		if got := rosterRow(push, m.f.ws.GetId()).GetMerge(); got != nil {
			t.Errorf("a batch member's row at %q draws a merge status %v, want none", word, got)
		}
	}
	return record
}

// mergeQueueAct sends one merge queue request and fails on any refusal.
func mergeQueueAct(t *testing.T, d *harness.Daemon, req *zettelv1.UpdateMergeQueueRequest) {
	t.Helper()
	if req.Requester == nil {
		req.Requester = harness.User()
	}
	resp, err := d.Client().UpdateMergeQueue(d.Ctx(), connect.NewRequest(req))
	if err != nil {
		t.Fatalf("UpdateMergeQueue(%v) = error %v, want a success", req, err)
	}
	if resp.Msg.GetSuccess() == nil {
		t.Fatalf("UpdateMergeQueue(%v) = %v, want a success", req, resp.Msg)
	}
}

func TestABatchThroughAConflictAndAFailingTestIsDrawnAlikeEverywhere(t *testing.T) {
	t.Parallel()
	// Arrange: a batching queue with a lead, and two finished merges, the
	// second of which conflicts when it is rebased onto the first.
	repo := harness.NewRepo(t)
	started, hold := failsOnceThenHolds(t, repo)
	repo.DeploysAsZettel()
	repo.WriteDeployConfig(harness.ZettelDeploy + "deploy_checks:\n  remediations_before_escalation: 4\n")
	d := harness.StartDaemon(t, harness.Opts{DurableState: true, Timeout: harness.MergeChainTimeout})
	// The landed batch's deploy check reads the daemon's logs through its own
	// bin/logs.sh, which answers nothing here.
	logs := filepath.Join(filepath.Dir(d.PromptsDir), "bin", "logs.sh")
	if err := os.MkdirAll(filepath.Dir(logs), 0o755); err != nil {
		t.Fatalf("making the log reader's directory: %v", err)
	}
	if err := os.WriteFile(logs, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("writing the log reader: %v", err)
	}
	repoRef := mergeRepositoryRef(t, d, repo)
	a := mergeCreateChild(t, d, repoRef, "alpha", "do alpha", nil)
	b := mergeCreateChild(t, d, repoRef, "beta", "do beta", nil)
	roster := d.WatchRoster()
	// THE LEAD IS IN NO ROSTER UNTIL IT IS FIRST BRIEFED: its id is read from
	// the state the registration made it in.
	leadRef := &workspacev1.WorkspaceRef{}
	d.WithDB(func(db *sql.DB) {
		if err := db.QueryRow("SELECT id FROM workspaces WHERE leads = 'merge_queue'").Scan(&leadRef.Id); err != nil {
			t.Fatalf("reading the merge queue lead's id: %v", err)
		}
	})
	mergeQueueAct(t, d, &zettelv1.UpdateMergeQueueRequest{Action: &zettelv1.UpdateMergeQueueRequest_Pause{Pause: &zettelv1.UpdateMergeQueuePause{Repository: repoRef}}})
	mergeQueueAct(t, d, &zettelv1.UpdateMergeQueueRequest{Action: &zettelv1.UpdateMergeQueueRequest_Batching{Batching: &zettelv1.UpdateMergeQueueBatching{
		Repository: repoRef, Mode: &zettelv1.UpdateMergeQueueBatching_On{On: &zettelv1.UpdateMergeQueueBatchingOn{}}}}})
	repo.ConflictOnReplay("beta", "work.txt")
	for _, f := range []*fixture{a, b} {
		harness.CommitWork(t, f.ws.GetDir())
		if _, err := d.Client().FinishWorkspace(d.Ctx(), connect.NewRequest(harness.FinishRequest(f.ws))); err != nil {
			t.Fatalf("FinishWorkspace = error %v, want the merge enqueued", err)
		}
	}
	mergeQueueAct(t, d, &zettelv1.UpdateMergeQueueRequest{Action: &zettelv1.UpdateMergeQueueRequest_Resume{Resume: &zettelv1.UpdateMergeQueueResume{Repository: repoRef}}})

	// Act: the lead chooses both as one batch.
	leadShim := d.Shim(leadRef)
	leadShim.ExpectStartSession()
	leadShim.ExpectStartTurn()
	mergeQueueAct(t, d, &zettelv1.UpdateMergeQueueRequest{
		Requester: &zettelv1.WorkspaceRequester{Asker: &zettelv1.WorkspaceRequester_Workspace{Workspace: &zettelv1.WorkspaceRequesterWorkspace{Workspace: leadRef}}},
		Action: &zettelv1.UpdateMergeQueueRequest_Batch{Batch: &zettelv1.UpdateMergeQueueBatch{Word: &zettelv1.UpdateMergeQueueBatch_Choose{
			Choose: &zettelv1.UpdateMergeQueueBatchChoose{Merges: []string{"alpha", "beta"}, Name: "both", Why: "they are ready"}}}},
	})
	pushConcludedTurn(leadShim, mainAgent, "chose")

	surfaces := &mergeSurfacesOf{t: t, d: d, roster: roster,
		members: []mergeView{{f: a, footer: d.WatchFooter(a.ws)}, {f: b, footer: d.WatchFooter(b.ws)}}}

	// Act / Assert: beta's conflict is being resolved in its own workspace.
	b.shim.ExpectStartTurn()
	mediatorRef := batchMediator(t, d, a, b, leadRef)
	surfaces.mediator = mergeView{f: &fixture{d: d, ws: mediatorRef, t: t}, footer: d.WatchFooter(mediatorRef)}
	surfaces.agree("resolving conflicts")
	d.AwaitWorkspaceLogOperationCount(b.ws.GetDir(), harness.OpTurnOpened, 2)
	repo.ResolveRebase(b.ws.GetDir())
	pushConcludedTurn(b.shim, mainAgent, "resolved")

	// Act / Assert: the batch's test run fails, and its mediator fixes it on
	// the merge that failed.
	mediator := d.Shim(mediatorRef)
	mediator.ExpectStartSession()
	mediator.ExpectStartTurn()
	surfaces.agree("fixing tests")
	d.AwaitWorkspaceLogOperationCount(mediatorRef.GetDir(), harness.OpTurnOpened, 1)
	harness.CommitWork(t, b.ws.GetDir(), "fix.txt")
	pushConcludedTurn(mediator, mainAgent, "fixed")

	// Act / Assert: the fixed batch is tested again.
	d.AwaitFileExists(started)
	surfaces.agree("testing")
	releaseStartedRun(t, d, hold)

	// Assert: it lands and deploys, and both bubbles say so.
	for _, m := range surfaces.members {
		m.f.awaitRowInFeed(nil, "the bubble head drawing the merge merged", func(row *frontendv1.FeedRow) bool {
			return row.GetActivity().GetMerge().GetHead().GetRecord().GetMerged() != nil
		})
	}
}

// batchMediator reads the mediator the daemon made for the batch of A and B.
func batchMediator(t *testing.T, d *harness.Daemon, a, b *fixture, lead *workspacev1.WorkspaceRef) *workspacev1.WorkspaceRef {
	t.Helper()
	ref := &workspacev1.WorkspaceRef{}
	d.WithDB(func(db *sql.DB) {
		row := db.QueryRow("SELECT id, dir FROM workspaces WHERE leads = '' AND id NOT IN (?, ?, ?)", a.ws.GetId(), b.ws.GetId(), lead.GetId())
		if err := row.Scan(&ref.Id, &ref.Dir); err != nil {
			t.Fatalf("reading the batch's mediator: %v", err)
		}
	})
	return ref
}
